package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// Whole-file preview caps are measured in bytes.
const (
	DefaultPreviewCap int64 = 32 << 20
	MinPreviewCap     int64 = 1 << 20
	MaxPreviewCap     int64 = 512 << 20
)

var (
	ErrInvalidLaunchSettings  = errors.New("invalid launch settings")
	ErrInvalidSandboxLogLevel = errors.New("invalid sandbox log level")
	ErrInvalidPreviewCap      = errors.New("invalid preview cap")
)

// PreviewCap returns the whole-file preview limit in bytes for host and sandbox
// files. No row represents the default cap.
func (s *Store) PreviewCap(ctx context.Context) (int64, error) {
	var cap int64
	err := s.readers.QueryRowContext(ctx, "SELECT cap FROM preview_settings WHERE id = 1").Scan(&cap)
	// An absent override selects the documented default, including after clear.
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultPreviewCap, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read preview cap: %w", err)
	}
	return cap, nil
}

// SetPreviewCap stores the whole-file preview limit in bytes.
func (s *Store) SetPreviewCap(ctx context.Context, cap int64) error {
	// Caller validation: only caps in the operator-configurable range are valid.
	if cap < MinPreviewCap || cap > MaxPreviewCap {
		return ErrInvalidPreviewCap
	}
	if _, err := s.exec(ctx, "SetPreviewCap", `
		INSERT INTO preview_settings (id, cap) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET cap = excluded.cap`, cap); err != nil {
		return fmt.Errorf("set preview cap: %w", err)
	}
	return nil
}

// ClearPreviewCap restores the default by removing the stored override.
func (s *Store) ClearPreviewCap(ctx context.Context) error {
	if _, err := s.exec(ctx, "ClearPreviewCap", "DELETE FROM preview_settings WHERE id = 1"); err != nil {
		return fmt.Errorf("clear preview cap: %w", err)
	}
	return nil
}

// SandboxLogLevel is the hub's effective sandbox diagnostic level. No row is
// the durable representation of off.
func (s *Store) SandboxLogLevel(ctx context.Context) (protocol.SandboxLogLevel, error) {
	var level protocol.SandboxLogLevel
	err := s.readers.QueryRowContext(ctx, "SELECT level FROM sandbox_logging WHERE id = 1").Scan(&level)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return protocol.SandboxLogOff, nil
	case err != nil:
		return "", fmt.Errorf("read sandbox log level: %w", err)
	case !level.Valid() || level == protocol.SandboxLogOff:
		return "", fmt.Errorf("%w: %q is stored", ErrInvalidSandboxLogLevel, level)
	default:
		return level, nil
	}
}

// SetSandboxLogLevel enables sandbox diagnostics at one runtime-supported
// level. Off is represented only by ClearSandboxLogLevel.
func (s *Store) SetSandboxLogLevel(ctx context.Context, level protocol.SandboxLogLevel) error {
	if !level.Valid() || level == protocol.SandboxLogOff {
		return fmt.Errorf("%w: %q", ErrInvalidSandboxLogLevel, level)
	}
	if _, err := s.exec(ctx, "SetSandboxLogLevel", `
		INSERT INTO sandbox_logging (id, level) VALUES (1, ?)
		ON CONFLICT (id) DO UPDATE SET level = excluded.level`, level); err != nil {
		return fmt.Errorf("set sandbox log level: %w", err)
	}
	return nil
}

// ClearSandboxLogLevel turns sandbox diagnostics off without storing an off
// sentinel row.
func (s *Store) ClearSandboxLogLevel(ctx context.Context) error {
	if _, err := s.exec(ctx, "ClearSandboxLogLevel", "DELETE FROM sandbox_logging WHERE id = 1"); err != nil {
		return fmt.Errorf("clear sandbox log level: %w", err)
	}
	return nil
}

// SandboxInstrumentation reports whether nodes sample their sandboxes. No row
// is the durable representation of off.
func (s *Store) SandboxInstrumentation(ctx context.Context) (bool, error) {
	var on bool
	if err := s.readers.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM sandbox_instrumentation WHERE id = 1)").Scan(&on); err != nil {
		return false, fmt.Errorf("read sandbox instrumentation: %w", err)
	}
	return on, nil
}

// SetSandboxInstrumentation turns sandbox instrumentation on or off.
func (s *Store) SetSandboxInstrumentation(ctx context.Context, on bool) error {
	statement := "DELETE FROM sandbox_instrumentation WHERE id = 1"
	if on {
		statement = "INSERT INTO sandbox_instrumentation (id) VALUES (1) ON CONFLICT (id) DO NOTHING"
	}
	if _, err := s.exec(ctx, "SetSandboxInstrumentation", statement); err != nil {
		return fmt.Errorf("set sandbox instrumentation: %w", err)
	}
	return nil
}

func (s *Store) RelayRewriteHost(ctx context.Context) (bool, error) {
	var enabled bool
	if err := s.readers.QueryRowContext(ctx, "SELECT rewrite_host FROM relay_settings WHERE id = 1").Scan(&enabled); err != nil {
		return false, fmt.Errorf("read relay Host rewrite default: %w", err)
	}
	return enabled, nil
}

func (s *Store) SetRelayRewriteHost(ctx context.Context, enabled bool) error {
	if _, err := s.exec(ctx, "SetRelayRewriteHost", "UPDATE relay_settings SET rewrite_host = ? WHERE id = 1", enabled); err != nil {
		return fmt.Errorf("set relay Host rewrite default: %w", err)
	}
	return nil
}

// LaunchSettings is the hub's terminal launch configuration.
type LaunchSettings struct {
	Shells protocol.ShellList `json:"shells"`
}

func (s *Store) Settings(ctx context.Context) (LaunchSettings, error) {
	shells, err := shellList(ctx, s.readers)
	if err != nil {
		return LaunchSettings{}, err
	}
	return LaunchSettings{Shells: shells}, nil
}

// ShellList is the hub's terminal shell list: the stored one, or a fresh
// hub's default when nothing has been saved.
func (s *Store) ShellList(ctx context.Context) (protocol.ShellList, error) {
	return shellList(ctx, s.readers)
}

// SetShellList replaces the whole list. The list is validated as one value:
// every kind once, sh last and enabled, the custom entry's paths absolute.
func (s *Store) SetShellList(ctx context.Context, list protocol.ShellList) error {
	if err := validateShellList(list); err != nil {
		return err
	}
	return s.write(ctx, "SetShellList", func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM launch_shells"); err != nil {
			return fmt.Errorf("set shell list: %w", err)
		}
		for position, entry := range list.Entries {
			paths, err := json.Marshal(orEmpty(entry.Paths))
			if err != nil {
				return fmt.Errorf("encode shell paths: %w", err)
			}
			args, err := json.Marshal(orEmpty(entry.Args))
			if err != nil {
				return fmt.Errorf("encode shell arguments: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `
			INSERT INTO launch_shells (position, kind, enabled, paths, args) VALUES (?, ?, ?, ?, ?)`,
				position, entry.Kind, entry.Enabled, string(paths), string(args)); err != nil {
				return fmt.Errorf("set shell list: %w", err)
			}
		}
		return nil
	})
}

func orEmpty(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func shellList(ctx context.Context, q settingsQueryer) (protocol.ShellList, error) {
	rows, err := q.QueryContext(ctx, "SELECT kind, enabled, paths, args FROM launch_shells ORDER BY position")
	if err != nil {
		return protocol.ShellList{}, fmt.Errorf("read shell list: %w", err)
	}
	var list protocol.ShellList
	for rows.Next() {
		var entry protocol.ShellEntry
		var paths, args string
		if err := rows.Scan(&entry.Kind, &entry.Enabled, &paths, &args); err != nil {
			_ = rows.Close()
			return protocol.ShellList{}, fmt.Errorf("scan shell list: %w", err)
		}
		if err := json.Unmarshal([]byte(paths), &entry.Paths); err != nil {
			_ = rows.Close()
			return protocol.ShellList{}, fmt.Errorf("decode shell paths: %w", err)
		}
		if err := json.Unmarshal([]byte(args), &entry.Args); err != nil {
			_ = rows.Close()
			return protocol.ShellList{}, fmt.Errorf("decode shell arguments: %w", err)
		}
		// Empty is nil on the way out, so a stored list compares equal to the
		// value that was saved and the wire carries no empty arrays.
		if len(entry.Paths) == 0 {
			entry.Paths = nil
		}
		if len(entry.Args) == 0 {
			entry.Args = nil
		}
		list.Entries = append(list.Entries, entry)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return protocol.ShellList{}, fmt.Errorf("read shell list: %w", err)
	}
	if len(list.Entries) == 0 {
		return protocol.DefaultShellList(), nil
	}
	return list, nil
}

type settingsQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const maxShellPaths = 32

// validateShellList checks the list as one value. The kinds are the fixed set,
// each once, so the list is always complete; sh is last and enabled because it
// is the floor; only the custom entry carries paths and arguments, and each
// path is absolute so it means the same thing on every machine that tries it.
func validateShellList(list protocol.ShellList) error {
	kinds := protocol.ShellKinds()
	if len(list.Entries) != len(kinds) {
		return fmt.Errorf("%w: the shell list names every kind once", ErrInvalidLaunchSettings)
	}
	seen := map[protocol.ShellKind]bool{}
	for i, entry := range list.Entries {
		if !slices.Contains(kinds, entry.Kind) || seen[entry.Kind] {
			return fmt.Errorf("%w: unknown or repeated shell %q", ErrInvalidLaunchSettings, entry.Kind)
		}
		seen[entry.Kind] = true
		switch entry.Kind {
		case protocol.ShellSh:
			if i != len(list.Entries)-1 || !entry.Enabled {
				return fmt.Errorf("%w: sh is last and always on", ErrInvalidLaunchSettings)
			}
			fallthrough
		case protocol.ShellBash, protocol.ShellZsh, protocol.ShellFish, protocol.ShellNu:
			if len(entry.Paths) != 0 || len(entry.Args) != 0 {
				return fmt.Errorf("%w: %s takes no paths or arguments", ErrInvalidLaunchSettings, entry.Kind)
			}
		case protocol.ShellCustom:
			if len(entry.Paths) > maxShellPaths {
				return fmt.Errorf("%w: at most %d custom shell paths are allowed", ErrInvalidLaunchSettings, maxShellPaths)
			}
			for _, path := range entry.Paths {
				if !strings.HasPrefix(path, "/") || strings.IndexByte(path, 0) >= 0 {
					return fmt.Errorf("%w: a custom shell path is absolute: %q", ErrInvalidLaunchSettings, path)
				}
			}
			if err := validateArgs(entry.Args); err != nil {
				return err
			}
		}
	}
	return nil
}

// maxShellArgs bounds a custom shell's argument list.
const maxShellArgs = 128

func validateArgs(args []string) error {
	if len(args) > maxShellArgs {
		return fmt.Errorf("%w: at most %d arguments are allowed", ErrInvalidLaunchSettings, maxShellArgs)
	}
	for _, arg := range args {
		if strings.IndexByte(arg, 0) >= 0 {
			return fmt.Errorf("%w: an argument contains a zero byte", ErrInvalidLaunchSettings)
		}
	}
	return nil
}

// Sandbox settings keep write-only secrets encrypted while exposing only the
// metadata an operator needs to recognize what is configured. Secret-returning
// methods are reserved for the internal hub-to-node delivery path.

// RegistryCredentialStatus is the non-secret state Settings shows for one
// registry host's pull identity.
type RegistryCredentialStatus struct {
	Host     string `json:"host"`
	Username string `json:"username"`
}

// SetRegistryCredential atomically replaces one exact host's username and
// token after the caller has validated authenticated access to that host.
func (s *Store) SetRegistryCredential(
	ctx context.Context, host, username, token string,
) (RegistryCredentialStatus, error) {
	sealed, err := s.encryptSecret(token)
	if err != nil {
		return RegistryCredentialStatus{}, fmt.Errorf("seal the %s registry token: %w", host, err)
	}

	status := RegistryCredentialStatus{Host: host, Username: username}
	if _, err := s.exec(ctx, "SetRegistryCredential",
		`INSERT INTO registry_credentials (host, username, token) VALUES (?, ?, ?)
		 ON CONFLICT (host) DO UPDATE SET
		   username = excluded.username, token = excluded.token`,
		host, username, sealed,
	); err != nil {
		return RegistryCredentialStatus{}, fmt.Errorf("keep the %s registry credential: %w", host, err)
	}

	return status, nil
}

// RegistryCredentialStatuses lists every stored credential's host and
// username, never a token, ordered by host.
func (s *Store) RegistryCredentialStatuses(ctx context.Context) ([]RegistryCredentialStatus, error) {
	rows, err := s.readers.QueryContext(
		ctx, "SELECT host, username FROM registry_credentials ORDER BY host",
	)
	if err != nil {
		return nil, fmt.Errorf("read the registry credentials: %w", err)
	}
	defer func() { _ = rows.Close() }()

	statuses := []RegistryCredentialStatus{}
	for rows.Next() {
		var status RegistryCredentialStatus
		if err := rows.Scan(&status.Host, &status.Username); err != nil {
			return nil, fmt.Errorf("read the registry credentials: %w", err)
		}
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the registry credentials: %w", err)
	}

	return statuses, nil
}

// ClearRegistryCredential removes one host's pair. Removing nothing is
// success: the operator's ask was "this host has no credential", and it has
// none.
func (s *Store) ClearRegistryCredential(ctx context.Context, host string) error {
	if _, err := s.exec(ctx, "ClearRegistryCredential", "DELETE FROM registry_credentials WHERE host = ?", host); err != nil {
		return fmt.Errorf("forget the %s registry credential: %w", host, err)
	}

	return nil
}

// RegistryCredential returns one exact host's username and token, for the one
// caller that has to hold the values rather than the status: the hub
// delivering them to the topic's owning node for a pull from that host and no
// other. This read is internal — no operator HTTP route reaches it,
// and every operator-facing read goes through RegistryCredentialStatuses,
// which never selects a token. No suffix or subdomain matches: the host is
// the key, byte for byte — except for Docker Hub's several names, which are
// one registry everywhere else and so are one key here too. A pair an operator
// stored under one of the other names before they collapsed still answers, and
// the canonical row wins if both exist.
func (s *Store) RegistryCredential(ctx context.Context, host string) (string, string, bool, error) {
	names := vault.RegistryHostNames(host)
	args := make([]any, 0, len(names)+1)
	for _, name := range names {
		args = append(args, name)
	}
	args = append(args, names[0])
	var username, stored string
	err := s.readers.QueryRowContext(
		ctx,
		"SELECT username, token FROM registry_credentials WHERE host IN ("+
			strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")+
			") ORDER BY host = ? DESC LIMIT 1", args...,
	).Scan(&username, &stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", "", false, nil
	case err != nil:
		return "", "", false, fmt.Errorf("read the %s registry credential: %w", host, err)
	}

	token, present, err := s.decryptSecret(stored)
	if err != nil {
		return "", "", false, fmt.Errorf("open the %s registry credential: %w", host, err)
	}

	return username, token, present, nil
}

// Which sort of personal access token a per-repository credential is, as
// validating it on save worked out. Stored on the row and reported to the hub.
const (
	ProjectTokenClassic     = "classic"
	ProjectTokenFineGrained = "fine-grained"
)

// ProjectCredentialMeta is everything the hub keeps about a per-repository token
// except the token: who it belongs to, what it can do, and the last four
// characters that let the operator recognise which one is stored. It is the
// answer every read gives, because the token itself never leaves this package.
type ProjectCredentialMeta struct {
	ProjectID int64  `json:"projectId"`
	Repo      string `json:"repo"`
	Login     string `json:"login"`
	// Last4 is the last four characters of the token, so the operator can tell
	// which one is stored without the whole of it coming back.
	Last4 string `json:"last4"`
	// Kind is which sort of personal access token this is: ProjectTokenClassic,
	// ProjectTokenFineGrained, or empty for a token saved before the hub
	// recorded its kind. Empty is not a third sort of token — it is the absence
	// of an answer, and the database is what guards it: the column arrived with
	// an empty default over rows nobody can re-probe, because the token itself
	// never comes back out. Such a row stays empty until the token is replaced.
	Kind string `json:"kind"`
	// Read, Write and PR are what validating the token worked out it could do
	// against this repository.
	Read  bool `json:"read"`
	Write bool `json:"write"`
	PR    bool `json:"pr"`
	// Expiry is when GitHub says the token stops working, or empty when GitHub
	// did not say — a classic token with no expiry, or a GitHub that did not
	// expose one.
	Expiry string `json:"expiry"`
	// Valid is whether GitHub accepted the token when it was saved.
	Valid     bool   `json:"valid"`
	UpdatedAt string `json:"updatedAt"`
}

// SetProjectCredential keeps a per-repository token and what validating it
// found, replacing whatever was there for that repository. The token is written
// once and never read back; the meta is what every later read returns.
func (s *Store) SetProjectCredential(
	ctx context.Context, token string, meta ProjectCredentialMeta,
) (ProjectCredentialMeta, error) {
	meta.UpdatedAt = s.stamp()
	p, err := s.Project(ctx, meta.ProjectID)
	if err != nil {
		return ProjectCredentialMeta{}, err
	}
	meta.Repo = p.Namespace

	sealed, err := s.encryptSecret(token)
	if err != nil {
		return ProjectCredentialMeta{}, fmt.Errorf("seal the token for %s: %w", meta.Repo, err)
	}

	if err := s.inProject(ctx, "SetProjectCredential", meta.ProjectID, func(tx *sql.Tx, project int64) error {
		_, err := tx.ExecContext(
			ctx,
			`INSERT INTO project_credentials
			   (project_id, token, login, last4, kind, can_read, can_write, can_pr, expiry, valid, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT (project_id) DO UPDATE SET
			   token = excluded.token, login = excluded.login, last4 = excluded.last4,
			   kind = excluded.kind,
			   can_read = excluded.can_read, can_write = excluded.can_write, can_pr = excluded.can_pr,
			   expiry = excluded.expiry, valid = excluded.valid, updated_at = excluded.updated_at`,
			project, sealed, meta.Login, meta.Last4, meta.Kind,
			meta.Read, meta.Write, meta.PR, meta.Expiry, meta.Valid, meta.UpdatedAt,
		)
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
		return nil
	}); err != nil {
		return ProjectCredentialMeta{}, fmt.Errorf("keep the token for %s: %w", meta.Repo, err)
	}

	return meta, nil
}

// ProjectCredential is what the hub knows about a repository's token, and
// whether there is one. Never the token.
func (s *Store) ProjectCredential(
	ctx context.Context, repo int64,
) (ProjectCredentialMeta, bool, error) {
	var meta ProjectCredentialMeta
	err := s.readers.QueryRowContext(
		ctx,
		`SELECT p.id, p.namespace, c.login, c.last4, c.kind, c.can_read, c.can_write, c.can_pr, c.expiry, c.valid, c.updated_at
		 FROM project_credentials c JOIN projects p ON p.id = c.project_id WHERE p.id = ?`,
		repo,
	).Scan(
		&meta.ProjectID, &meta.Repo, &meta.Login, &meta.Last4, &meta.Kind,
		&meta.Read, &meta.Write, &meta.PR, &meta.Expiry, &meta.Valid, &meta.UpdatedAt,
	)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ProjectCredentialMeta{}, false, nil
	case err != nil:
		return ProjectCredentialMeta{}, false, fmt.Errorf("read the token for %d: %w", repo, err)
	}

	return meta, true, nil
}

// ProjectCredentialToken returns the stored token for repository metadata reads
// and for delivery to the node that clones the repo inside a sandbox. The design names this as a
// deliberate exception — the hub holds and transports the per-repo PAT — and it
// is why the token column exists.
//
// This read is internal: no operator HTTP route reaches it,
// and every operator-facing read goes through ProjectCredential, which never
// selects the token. A token GitHub rejected when it was saved (valid = 0) is
// reported as absent — a stored-but-invalid credential is no credential to
// clone with, and the node fails preparation the same way it does for a missing
// one.
func (s *Store) ProjectCredentialToken(
	ctx context.Context, repo int64,
) (string, bool, error) {
	var stored string
	err := s.readers.QueryRowContext(
		ctx,
		"SELECT c.token FROM project_credentials c WHERE c.project_id = ? AND c.valid = 1",
		repo,
	).Scan(&stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read the clone token for %d: %w", repo, err)
	}

	token, present, err := s.decryptSecret(stored)
	if err != nil {
		return "", false, fmt.Errorf("open the clone token for %d: %w", repo, err)
	}

	return token, present, nil
}

// ClearProjectCredential forgets a repository's token. A repository that had
// none is not an error.
func (s *Store) ClearProjectCredential(ctx context.Context, repo int64) error {
	if _, err := s.exec(ctx, "ClearProjectCredential", "DELETE FROM project_credentials WHERE project_id = ?", repo); err != nil {
		return fmt.Errorf("forget the token for %d: %w", repo, err)
	}

	return nil
}
