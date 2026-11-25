package vm

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/SvenAndBits/distributed-sbx/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/daemon/opencodecredentials"
	"github.com/SvenAndBits/distributed-sbx/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/protocol"
)

const (
	OpenCodeGuestRequestLimit = 64 << 10
	OpenCodeGuestAuthPlugin   = "@ex-machina/opencode-anthropic-auth@2.0.0-next.6"
)

// OpenCodeGuestRequest comes from the trusted node's OpenCodeSeedFor(grant),
// which copies AccessSentinel/RefreshSentinel registered with the runtime, never
// the host grant's real tokens. SentinelStore compares generated replacements
// against the real grant when minting. The guest bounds the values and does not
// judge their shape or authenticity.
type OpenCodeGuestRequest struct {
	Seeds     []OpenCodeSeed `json:"seeds"`
	Configure bool           `json:"configure"`
	// HubMCP registers the hub MCP server in the guest configuration when
	// Configure is set, and removes it when false.
	HubMCP bool `json:"hubMcp"`
}

// DecodeOpenCodeGuestRequest reads the trusted node's bounded payload before
// discovery or guest disk mutation. Unknown fields and trailing input are
// refused: the node and this helper are the same binary.
func DecodeOpenCodeGuestRequest(input io.Reader) (OpenCodeGuestRequest, error) {
	var request OpenCodeGuestRequest
	body, err := io.ReadAll(io.LimitReader(input, OpenCodeGuestRequestLimit+1))
	if err != nil || len(body) > OpenCodeGuestRequestLimit {
		return request, errors.New("OpenCode guest request exceeds 65536 bytes or could not be read")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return request, errors.New("invalid OpenCode guest request")
	}
	if decoder.Decode(new(json.RawMessage)) != io.EOF {
		return request, errors.New("OpenCode guest request must contain one JSON object")
	}
	if len(request.Seeds) > 16 {
		return request, errors.New("invalid OpenCode guest request fields")
	}
	seen := map[string]bool{}
	for _, seed := range request.Seeds {
		if err := validateOpenCodeSeed(seed); err != nil {
			return request, err
		}
		if seen[seed.Integration] {
			return request, errors.New("duplicate OpenCode guest integration")
		}
		seen[seed.Integration] = true
	}
	return request, nil
}

func validateOpenCodeSeed(seed OpenCodeSeed) error {
	// Caller validation: values the native store cannot hold. The trusted host
	// supplies registered fake values.
	id := regexp.MustCompile(`^cred_[0-9a-f]{12}[0-9A-Za-z]{14}$`)
	if !id.MatchString(seed.CredentialID) || !validOpenCodeGuestSentinel(seed.Access) || !validOpenCodeGuestSentinel(seed.Refresh) || seed.Expires > math.MaxInt64 {
		return errors.New("OpenCode guest seed requires a native identity and bounded sentinels")
	}
	methods := map[string][]string{"anthropic": {"claude-max"}, "openai": {"chatgpt-headless", "chatgpt-browser"}, "xai": {"device"}, "github-copilot": {"device"}}
	allowed := false
	for _, method := range methods[seed.Integration] {
		if seed.Method == method {
			allowed = true
		}
	}
	if !allowed {
		return errors.New("unsupported OpenCode guest integration or OAuth method")
	}
	// Native metadata is intentionally restricted to non-secret catalog fields.
	if seed.Metadata == nil {
		return errors.New("OpenCode guest metadata must be an object")
	}
	for key, raw := range seed.Metadata {
		switch key {
		case "scopes":
			values, ok := raw.([]any)
			if !ok { // In-process callers can supply the catalog's []string form.
				strings, stringsOK := raw.([]string)
				if !stringsOK {
					return errors.New("OpenCode scopes must be an array of strings")
				}
				values = make([]any, len(strings))
				for i, s := range strings {
					values[i] = s
				}
			}
			for _, value := range values {
				s, ok := value.(string)
				if !ok || len(s) > 128 {
					return errors.New("invalid OpenCode scope")
				}
			}
		case "accountID", "apiEndpoint":
			value, ok := raw.(string)
			if !ok || len(value) > 512 {
				return errors.New("invalid OpenCode native metadata")
			}
		default:
			return errors.New("unsupported OpenCode native metadata field")
		}
	}
	return nil
}

// validOpenCodeGuestSentinel bounds a sentinel by the size the host mint and
// runtime enforce. Its shape is the node's: opaque, or JWT-shaped for the
// providers that decode claims locally.
func validOpenCodeGuestSentinel(value string) bool {
	return value != "" && len(value) <= oauthgrant.MaxSentinelBytes
}

// PrepareOpenCodeGuestStore validates the guest store before seeding. OpenCode
// creates and migrates its own database (the guest initializer runs
// opencodeserver.Location.CreateStore first); a missing database is an error.
func PrepareOpenCodeGuestStore(ctx context.Context, database string) error {
	if !filepath.IsAbs(database) {
		return errors.New("OpenCode guest database must be absolute")
	}
	if err := safeGuestAncestors(filepath.Dir(database)); err != nil {
		return err
	}
	if err := (opencodeserver.Location{Database: database}).RequireStore(); err != nil {
		return fmt.Errorf("inspect OpenCode guest database: %w", err)
	}
	store, err := opencodecredentials.Open(ctx, database, opencodecredentials.ReadOnly)
	if err != nil {
		return fmt.Errorf("open OpenCode guest native database: %w", err)
	}
	if err := store.Close(); err != nil {
		return fmt.Errorf("close OpenCode guest database validation: %w", err)
	}
	uri := url.URL{Scheme: "file", Path: database, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return fmt.Errorf("open OpenCode guest integrity check: %w", err)
	}
	var integrity string
	checkErr := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity)
	var sessions int
	schemaErr := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='session_v2'").Scan(&sessions)
	if err := errors.Join(checkErr, schemaErr, db.Close()); err != nil {
		return fmt.Errorf("validate OpenCode guest native store integrity: %w", err)
	}
	// Disk integrity: only a healthy native database with the session table is usable.
	if integrity != "ok" || sessions != 1 {
		return fmt.Errorf("OpenCode guest native store failed integrity validation: quick_check=%q, session_v2 tables=%d", integrity, sessions)
	}
	return nil
}

// ApplyOpenCodeGuestRequest runs after discovery and store initialization. It
// keeps native accounts intact when grants disappear; only routing is removed.
func ApplyOpenCodeGuestRequest(ctx context.Context, database, configDir string, request OpenCodeGuestRequest) error {
	for _, seed := range request.Seeds {
		if err := validateOpenCodeSeed(seed); err != nil {
			return err
		}
		if err := SeedOpenCodeGuest(ctx, database, seed); err != nil {
			return fmt.Errorf("seed OpenCode guest native credential: %w", err)
		}
	}
	if !request.Configure {
		return nil
	}
	grants := make([]sandbox.OAuthGrant, 0, len(request.Seeds))
	var anthropic string
	for _, seed := range request.Seeds {
		grants = append(grants, sandbox.OAuthGrant{OAuth: sandbox.OAuthService{OpenCode: &sandbox.OpenCodeCredential{Integration: seed.Integration}}})
		if seed.Integration == "anthropic" {
			anthropic = seed.Access
		}
	}
	if err := configureOpenCodeGuestConfig(configDir, grants, anthropic != "", request.HubMCP); err != nil {
		return err
	}
	routing := filepath.Join(configDir, OpenCodeGuestPackageDirectory, "oauth-routing.json")
	if anthropic != "" {
		return atomicGuestJSON(routing, map[string]string{"anthropicGrant": anthropic})
	}
	if err := safeGuestAncestors(filepath.Dir(routing)); err != nil {
		return err
	}
	if err := os.Remove(routing); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove OpenCode guest OAuth routing: %w", err)
	}
	return nil
}

// safeGuestAncestors protects user targets from symlink-directed writes. Final
// files are replaced by rename, never opened for truncation through user links.
func safeGuestAncestors(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("OpenCode guest path must be absolute")
	}
	for current := filepath.Clean(dir); current != string(filepath.Separator); current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("OpenCode guest path has an unsafe ancestor")
		}
	}
	return nil
}

func atomicGuestJSON(target string, value any) (resultErr error) {
	if err := safeGuestAncestors(filepath.Dir(target)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return errors.New("create OpenCode guest configuration directory failed")
	}
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return errors.New("encode OpenCode guest configuration failed")
	}
	f, err := os.CreateTemp(filepath.Dir(target), ".distributed-*")
	if err != nil {
		return errors.New("stage OpenCode guest configuration failed")
	}
	defer func() {
		if err := os.Remove(f.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			resultErr = errors.Join(resultErr, errors.New("remove OpenCode guest configuration staging failed"))
		}
	}()
	_, writeErr := f.Write(append(body, '\n'))
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return errors.New("write OpenCode guest configuration failed")
	}
	if err := os.Rename(f.Name(), target); err != nil {
		return fmt.Errorf("publish OpenCode guest configuration failed: %w", err)
	}
	return nil
}

// OpenCodeWork reports whether a sandboxed topic has OpenCode work: the
// project declares opencode (none declared is the default image, which carries
// every harness), or a grant seeds native OpenCode credentials. A guest without OpenCode work
// skips OpenCode entirely, as a host without opencode does: no version check,
// no store, no plugin and no grant routing.
func OpenCodeWork(declared []string, grants []sandbox.OAuthGrant) bool {
	if len(declared) == 0 || slices.Contains(declared, string(protocol.HarnessOpenCode)) {
		return true
	}
	return slices.ContainsFunc(grants, func(grant sandbox.OAuthGrant) bool { return grant.OAuth.OpenCode != nil })
}
