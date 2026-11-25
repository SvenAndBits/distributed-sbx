// Package opencodecredentials accesses the existing OpenCode V2 credential table.
// It does not discover servers, initialize databases, or refresh credentials.
package opencodecredentials

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

// BusyTimeout bounds contention with the native runtime; callers must not replay
// a consumed refresh token after a failed write.
const BusyTimeout = 2 * time.Second

type Mode int

const (
	ReadOnly Mode = iota
	ReadWrite
)

var (
	ErrSchema   = errors.New("unsupported OpenCode credential schema")
	ErrShape    = errors.New("invalid OpenCode credential shape")
	ErrConflict = errors.New("OpenCode credential changed or was deleted")
	ErrNotFound = errors.New("OpenCode credential not found")
	ErrBusy     = errors.New("OpenCode credential database is busy")
)

type Store struct{ db *sql.DB }

// Value retains exact JSON for compare-and-swap and unknown account fields.
// Raw is secret data; explicitly extracting it is required for persistence.
type Value struct{ raw string }

func (v Value) String() string   { return "[redacted OpenCode credential value]" }
func (v Value) GoString() string { return v.String() }
func (v Value) Raw() string      { return v.raw }

type OAuth struct {
	MethodID string
	Access   string
	Refresh  string
	Expires  int64
	Metadata json.RawMessage
}

func (o OAuth) String() string   { return "[redacted OpenCode OAuth]" }
func (o OAuth) GoString() string { return o.String() }

// ParseValue validates the native tagged union without including input in errors.
func ParseValue(raw string) (Value, error) {
	var fields map[string]json.RawMessage
	// Caller validation: values must be objects, never null or arrays.
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return Value{}, ErrShape
	}
	stringField := func(name string) bool {
		var text string
		b, ok := fields[name]
		return ok && string(b) != "null" && json.Unmarshal(b, &text) == nil
	}
	var kind string
	if !stringField("type") || json.Unmarshal(fields["type"], &kind) != nil {
		return Value{}, ErrShape
	}
	switch kind {
	case "oauth":
		var expires int64
		if !stringField("methodID") || !stringField("access") || !stringField("refresh") ||
			len(fields["expires"]) == 0 || string(fields["expires"]) == "null" ||
			json.Unmarshal(fields["expires"], &expires) != nil || expires < 0 {
			return Value{}, ErrShape
		}
	case "key":
		if !stringField("key") {
			return Value{}, ErrShape
		}
		if configuration, ok := fields["configuration"]; ok && !validConfiguration(configuration) {
			return Value{}, ErrShape
		}
	case "external":
		if !stringField("methodID") {
			return Value{}, ErrShape
		}
	default:
		// Version handling: unknown native credential variants are refused.
		return Value{}, ErrShape
	}
	if metadata, ok := fields["metadata"]; ok {
		var object map[string]json.RawMessage
		if json.Unmarshal(metadata, &object) != nil || object == nil {
			return Value{}, ErrShape
		}
	}
	return Value{raw: raw}, nil
}

func validConfiguration(raw json.RawMessage) bool {
	var answers map[string]json.RawMessage
	if json.Unmarshal(raw, &answers) != nil || answers == nil {
		return false
	}
	for _, answer := range answers {
		if len(answer) == 0 || string(answer) == "null" {
			return false
		}
		switch answer[0] {
		case '{':
			return false
		case '[':
			var values []json.RawMessage
			if json.Unmarshal(answer, &values) != nil {
				return false
			}
			for _, value := range values {
				var text string
				if string(value) == "null" || json.Unmarshal(value, &text) != nil {
					return false
				}
			}
		}
	}
	return true
}

func (v Value) OAuth() (OAuth, error) {
	var result struct {
		Type     string          `json:"type"`
		MethodID string          `json:"methodID"`
		Access   string          `json:"access"`
		Refresh  string          `json:"refresh"`
		Expires  int64           `json:"expires"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if _, err := ParseValue(v.raw); err != nil {
		return OAuth{}, err
	}
	if err := json.Unmarshal([]byte(v.raw), &result); err != nil || result.Type != "oauth" {
		return OAuth{}, ErrShape
	}
	return OAuth{result.MethodID, result.Access, result.Refresh, result.Expires, result.Metadata}, nil
}

// WithTokens changes only OAuth token fields. Metadata, method and unknown fields
// are carried forward, rather than rebuilt from a provider-specific subset.
func (v Value) WithTokens(access, refresh string, expires int64) (Value, error) {
	if _, err := v.OAuth(); err != nil {
		return Value{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(v.raw), &fields); err != nil {
		return Value{}, ErrShape
	}
	fields["access"], _ = json.Marshal(access)
	fields["refresh"], _ = json.Marshal(refresh)
	fields["expires"], _ = json.Marshal(expires)
	b, err := json.Marshal(fields)
	if err != nil {
		return Value{}, ErrShape
	}
	return ParseValue(string(b))
}

// Credential is a snapshot. Value.Raw and TimeUpdated together form its CAS
// version; TimeCreated also fences row recreation with the same reserved ID.
type Credential struct {
	ID            string
	IntegrationID string
	Label         string
	Value         Value
	ConnectorID   sql.NullString
	MethodID      sql.NullString
	Active        sql.NullBool
	TimeCreated   int64
	TimeUpdated   int64
}

func (c Credential) String() string   { return "[redacted OpenCode credential]" }
func (c Credential) GoString() string { return c.String() }

// Open opens a local existing SQLite file. The caller must resolve the database
// owned by the connected server; a client environment override is not discovery.
// Read-only opens validate the schema; reads validate the selected credential.
// Writable opens and mutations validate every credential before any write.
func Open(ctx context.Context, path string, mode Mode) (*Store, error) {
	// Caller validation: URI inputs (including remote stores) are not local paths.
	if path == "" || strings.Contains(path, "://") || strings.HasPrefix(path, "file:") || (mode != ReadOnly && mode != ReadWrite) {
		return nil, errors.New("OpenCode credentials require a local database path and valid open mode")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, errors.New("resolve OpenCode database path failed")
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := url.Values{"mode": {"ro"}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", BusyTimeout.Milliseconds())}}
	if mode == ReadWrite {
		q.Set("mode", "rw")
		// Short write transactions take the writer reservation before reading;
		// concurrent CAS callers then compare against the committed version.
		q.Set("_txlock", "immediate")
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, databaseError("open", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	validate := validateSchema
	// Disk integrity: writers require a valid whole store; read-only consumers
	// validate only their selected rows so unrelated payloads cannot block reads.
	if mode == ReadWrite {
		validate = s.validate
	}
	if err := validate(ctx, db); err != nil {
		return nil, errors.Join(err, databaseError("close after validation", db.Close()))
	}
	return s, nil
}

func (s *Store) Close() error { return databaseError("close", s.db.Close()) }

const storageTypesValid = `typeof(id) = 'text' AND typeof(label) = 'text' AND typeof(value) = 'text'
	AND typeof(integration_id) IN ('null', 'text')
	AND typeof(connector_id) IN ('null', 'text') AND typeof(method_id) IN ('null', 'text')
	AND typeof(active) IN ('null', 'integer')
	AND typeof(time_created) = 'integer' AND typeof(time_updated) = 'integer'`

const columns = "id, integration_id, label, value, connector_id, method_id, active, time_created, time_updated, (" + storageTypesValid + ")"

type querier interface {
	QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

// Pinned upstream DDL, independent of PRAGMA table_info: column introspection
// omits collations, conflict policies, CHECK constraints and table options.
const credentialDefinition = `CREATE TABLE credential (
	id text PRIMARY KEY, integration_id text, label text NOT NULL, value text NOT NULL,
	connector_id text, method_id text, active integer,
	time_created integer NOT NULL, time_updated integer NOT NULL
)`

func validateDefinition(ctx context.Context, q querier) error {
	var definition string
	err := q.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name COLLATE BINARY = 'credential'").Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSchema
	}
	if err != nil {
		return databaseError("inspect table definition", err)
	}
	// Version handling/disk integrity: accept only the native definition, with
	// formatting/identifier-quoting differences, not altered SQL semantics.
	if !slices.Equal(definitionTokens(definition), definitionTokens(credentialDefinition)) {
		return ErrSchema
	}
	return nil
}

// This recognizes only the tokens in the pinned CREATE TABLE statement. It is
// deliberately not a SQL parser; extra clauses and unrecognized syntax fail.
func definitionTokens(definition string) []string {
	tokens := regexp.MustCompile("[A-Za-z_][A-Za-z_0-9]*|\"[A-Za-z_][A-Za-z_0-9]*\"|`[A-Za-z_][A-Za-z_0-9]*`|\\[[A-Za-z_][A-Za-z_0-9]*\\]|[(),;]")
	var result []string
	end := 0
	for _, match := range tokens.FindAllStringIndex(definition, -1) {
		// Version handling: do not discard unknown syntax between known tokens.
		if strings.TrimSpace(definition[end:match[0]]) != "" {
			return nil
		}
		token := definition[match[0]:match[1]]
		if strings.ContainsAny(token[:1], "\"`[") {
			token = token[1 : len(token)-1]
		}
		result = append(result, strings.ToLower(token))
		end = match[1]
	}
	if strings.TrimSpace(definition[end:]) != "" {
		return nil
	}
	if len(result) != 0 && result[len(result)-1] == ";" {
		result = result[:len(result)-1]
	}
	return result
}

func validateSchema(ctx context.Context, q querier) error {
	if err := validateDefinition(ctx, q); err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, "PRAGMA table_info(credential)")
	if err != nil {
		return databaseError("inspect schema", err)
	}
	type column struct {
		name, kind  string
		notNull, pk int
	}
	expected := []column{{"id", "TEXT", 0, 1}, {"integration_id", "TEXT", 0, 0}, {"label", "TEXT", 1, 0}, {"value", "TEXT", 1, 0}, {"connector_id", "TEXT", 0, 0}, {"method_id", "TEXT", 0, 0}, {"active", "INTEGER", 0, 0}, {"time_created", "INTEGER", 1, 0}, {"time_updated", "INTEGER", 1, 0}}
	i := 0
	for rows.Next() {
		var cid int
		var c column
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &c.name, &c.kind, &c.notNull, &defaultValue, &c.pk); err != nil {
			return errors.Join(ErrSchema, databaseError("close schema inspection", rows.Close()))
		}
		// Version handling: require the pinned table contract, not just column names.
		if i >= len(expected) || c != expected[i] || defaultValue.Valid {
			return errors.Join(ErrSchema, databaseError("close schema inspection", rows.Close()))
		}
		i++
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return databaseError("inspect schema", err)
	}
	if i != len(expected) {
		return ErrSchema
	}
	var triggers int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'credential'").Scan(&triggers); err != nil {
		return databaseError("inspect triggers", err)
	}
	// Disk integrity: unknown triggers could mutate other accounts or tables.
	if triggers != 0 {
		return ErrSchema
	}
	return nil
}

func (s *Store) validate(ctx context.Context, q querier) (returnErr error) {
	if err := validateSchema(ctx, q); err != nil {
		return err
	}
	rows, err := q.QueryContext(ctx, "SELECT "+columns+" FROM credential")
	if err != nil {
		return databaseError("validate rows", err)
	}
	defer func() { returnErr = errors.Join(returnErr, databaseError("close row validation", rows.Close())) }()
	for rows.Next() {
		if _, err := scan(rows); err != nil {
			return err
		}
	}
	return databaseError("validate rows", rows.Err())
}

type scanner interface{ Scan(...interface{}) error }

func scan(row scanner) (Credential, error) {
	var c Credential
	var integration sql.NullString
	var raw string
	var active sql.NullInt64
	var storageValid bool
	if err := row.Scan(&c.ID, &integration, &c.Label, &raw, &c.ConnectorID, &c.MethodID, &active, &c.TimeCreated, &c.TimeUpdated, &storageValid); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Credential{}, ErrNotFound
		}
		return Credential{}, databaseError("read row", err)
	}
	// Disk integrity: native legacy rows may be unbound, but flags and timestamps
	// must retain their native types and range.
	if !storageValid || c.ID == "" || (active.Valid && active.Int64 != 0 && active.Int64 != 1) || c.TimeCreated < 0 || c.TimeUpdated < 0 {
		return Credential{}, ErrShape
	}
	c.IntegrationID = integration.String
	c.Active = sql.NullBool{Bool: active.Int64 == 1, Valid: active.Valid}
	v, err := ParseValue(raw)
	if err != nil {
		return Credential{}, err
	}
	c.Value = v
	return c, nil
}

// Active matches native connection resolution, including NULL legacy flags.
func (s *Store) Active(ctx context.Context, integration string) (Credential, error) {
	if err := validateDefinition(ctx, s.db); err != nil {
		return Credential{}, err
	}
	return scan(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE integration_id COLLATE BINARY = ? ORDER BY active DESC, time_created DESC, id COLLATE BINARY DESC LIMIT 1", integration))
}

// Bound never reselects a different account after an active-account switch.
func (s *Store) Bound(ctx context.Context, id, integration string) (Credential, error) {
	if err := validateDefinition(ctx, s.db); err != nil {
		return Credential{}, err
	}
	return scan(s.db.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE id COLLATE BINARY = ? AND integration_id COLLATE BINARY = ?", id, integration))
}

// ReserveID follows native ascending(): six timestamp/counter bytes in hex and
// fourteen random base62 characters. Randomness permits independent processes.
func ReserveID() (string, error) {
	var random [14]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errors.New("generate OpenCode credential ID failed")
	}
	const chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	for i, b := range random {
		random[i] = chars[int(b)%len(chars)]
	}
	timestamp := uint64(time.Now().UnixMilli())*0x1000 + 1
	var prefix [6]byte
	for i := range prefix {
		prefix[i] = byte(timestamp >> (40 - 8*i))
	}
	return "cred_" + hex.EncodeToString(prefix[:]) + string(random[:]), nil
}

type CreateInput struct {
	ID            string
	IntegrationID string
	Label         *string // nil uses native "default"; empty labels are valid.
	Value         Value
	Activate      bool // false retains a current selection; first login is selected.
}

func (c CreateInput) String() string   { return "[redacted OpenCode credential creation]" }
func (c CreateInput) GoString() string { return c.String() }

func (s *Store) Create(ctx context.Context, input CreateInput) (_ Credential, returnErr error) {
	if err := validateInput(input); err != nil {
		return Credential{}, err
	}
	if input.ID == "" {
		id, err := ReserveID()
		if err != nil {
			return Credential{}, err
		}
		input.ID = id
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credential{}, databaseError("begin creation", err)
	}
	defer rollback(tx, &returnErr)
	if err := s.validate(ctx, tx); err != nil {
		return Credential{}, err
	}
	current, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE integration_id COLLATE BINARY = ? ORDER BY active DESC, time_created DESC, id COLLATE BINARY DESC LIMIT 1", input.IntegrationID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Credential{}, err
	}
	activate := input.Activate || errors.Is(err, ErrNotFound)
	now := time.Now().UnixMilli()
	if activate {
		if _, err := tx.ExecContext(ctx, "UPDATE credential SET active = 0, time_updated = ? WHERE integration_id COLLATE BINARY = ?", now, input.IntegrationID); err != nil {
			return Credential{}, databaseError("select new account", err)
		}
	} else if !current.Active.Bool {
		// Native creation pins an implicit legacy selection before inserting.
		if _, err := tx.ExecContext(ctx, "UPDATE credential SET active = 1, time_updated = ? WHERE id COLLATE BINARY = ?", now, current.ID); err != nil {
			return Credential{}, databaseError("retain selection", err)
		}
	}
	label := "default"
	if input.Label != nil {
		label = *input.Label
	}
	if _, err := tx.ExecContext(ctx, "INSERT OR ABORT INTO credential (id, integration_id, label, value, active, time_created, time_updated) VALUES (?, ?, ?, ?, ?, ?, ?)", input.ID, input.IntegrationID, label, input.Value.raw, activate, now, now); err != nil {
		return Credential{}, databaseError("create", err)
	}
	c, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE id COLLATE BINARY = ?", input.ID))
	if err != nil {
		return Credential{}, err
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, databaseError("commit creation", err)
	}
	return c, nil
}

func validateInput(input CreateInput) error {
	// Caller validation: a new account must be bound to an integration.
	if input.IntegrationID == "" {
		return ErrShape
	}
	_, err := ParseValue(input.Value.raw)
	return err
}

// CompareAndSwapValue updates only value/time_updated on the bound snapshot.
// Labels, active flags and connector/method columns are never rewritten.
func (s *Store) CompareAndSwapValue(ctx context.Context, before Credential, value Value) (_ Credential, returnErr error) {
	if _, err := ParseValue(value.raw); err != nil {
		return Credential{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credential{}, databaseError("begin update", err)
	}
	defer rollback(tx, &returnErr)
	if err := s.validate(ctx, tx); err != nil {
		return Credential{}, err
	}
	now := max(time.Now().UnixMilli(), before.TimeUpdated+1)
	result, err := tx.ExecContext(ctx, "UPDATE credential SET value = ?, time_updated = ? WHERE id COLLATE BINARY = ? AND integration_id COLLATE BINARY = ? AND value COLLATE BINARY = ? AND time_updated = ? AND time_created = ?", value.raw, now, before.ID, before.IntegrationID, before.Value.raw, before.TimeUpdated, before.TimeCreated)
	if err != nil {
		return Credential{}, databaseError("compare and swap", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Credential{}, databaseError("count updated rows", err)
	}
	// Caller validation: stale refresh results must not overwrite newer tokens.
	if count != 1 {
		return Credential{}, ErrConflict
	}
	c, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE id COLLATE BINARY = ?", before.ID))
	if err != nil {
		return Credential{}, err
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, databaseError("commit update", err)
	}
	return c, nil
}

// SeedGuest inserts or replaces the stable sentinel row and selects it only in
// its integration. Use only in an already runtime-initialized guest database.
// The caller supplies sentinel values, never host tokens. Existing labels and
// creation timestamps survive reseeding; other account values are untouched.
func (s *Store) SeedGuest(ctx context.Context, input CreateInput) (_ Credential, returnErr error) {
	if err := validateInput(input); err != nil {
		return Credential{}, err
	}
	// Caller validation: guest bindings require a stable, explicitly reserved ID.
	if input.ID == "" {
		return Credential{}, ErrShape
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Credential{}, databaseError("begin guest seed", err)
	}
	defer rollback(tx, &returnErr)
	if err := s.validate(ctx, tx); err != nil {
		return Credential{}, err
	}
	current, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE id COLLATE BINARY = ?", input.ID))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Credential{}, err
	}
	// Disk integrity: an ID from another integration must not be adopted.
	if err == nil && current.IntegrationID != input.IntegrationID {
		return Credential{}, ErrConflict
	}
	now := max(time.Now().UnixMilli(), current.TimeUpdated+1)
	if _, err := tx.ExecContext(ctx, "UPDATE credential SET active = 0, time_updated = ? WHERE integration_id COLLATE BINARY = ? AND id COLLATE BINARY != ? AND (active IS NULL OR active != 0)", now, input.IntegrationID, input.ID); err != nil {
		return Credential{}, databaseError("select guest account", err)
	}
	if errors.Is(err, ErrNotFound) {
		label := "default"
		if input.Label != nil {
			label = *input.Label
		}
		_, err = tx.ExecContext(ctx, "INSERT OR ABORT INTO credential (id, integration_id, label, value, active, time_created, time_updated) VALUES (?, ?, ?, ?, 1, ?, ?)", input.ID, input.IntegrationID, label, input.Value.raw, now, now)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE credential SET value = ?, active = 1, time_updated = ? WHERE id COLLATE BINARY = ? AND integration_id COLLATE BINARY = ?", input.Value.raw, now, input.ID, input.IntegrationID)
	}
	if err != nil {
		return Credential{}, databaseError("seed guest", err)
	}
	c, err := scan(tx.QueryRowContext(ctx, "SELECT "+columns+" FROM credential WHERE id COLLATE BINARY = ?", input.ID))
	if err != nil {
		return Credential{}, err
	}
	if err := tx.Commit(); err != nil {
		return Credential{}, databaseError("commit guest seed", err)
	}
	return c, nil
}

func rollback(tx *sql.Tx, returnErr *error) {
	err := tx.Rollback()
	// Transaction cleanup: a committed/rolled-back transaction needs no rollback.
	if errors.Is(err, sql.ErrTxDone) {
		return
	}
	*returnErr = errors.Join(*returnErr, databaseError("rollback", err))
}

// SQLite error text can contain a failing value (constraints/triggers). Report
// numeric diagnostic codes only, never driver text or credential input.
func databaseError(operation string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("OpenCode credentials %s: %w", operation, err)
	}
	var sqliteError *sqlite.Error
	if errors.As(err, &sqliteError) {
		if sqliteError.Code()&0xff == sqlitecodes.SQLITE_BUSY || sqliteError.Code()&0xff == sqlitecodes.SQLITE_LOCKED {
			return fmt.Errorf("OpenCode credentials %s: %w (timeout %s)", operation, ErrBusy, BusyTimeout)
		}
		if sqliteError.Code() == sqlitecodes.SQLITE_CONSTRAINT_PRIMARYKEY || sqliteError.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE {
			return fmt.Errorf("OpenCode credentials %s: %w", operation, ErrConflict)
		}
		return fmt.Errorf("OpenCode credentials %s failed (SQLite code %d)", operation, sqliteError.Code())
	}
	return fmt.Errorf("OpenCode credentials %s failed", operation)
}
