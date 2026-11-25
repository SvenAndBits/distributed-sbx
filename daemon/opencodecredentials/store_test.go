package opencodecredentials

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const originalValue = `{"type":"oauth","methodID":"claude-max","access":"test-access-secret","refresh":"test-refresh-secret","expires":1000,"metadata":{"account":"test-account-secret","nested":{"keep":true}},"future":"retain"}`

func fixture(t *testing.T) (string, *sql.DB, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	ddl, err := os.ReadFile("testdata/credential.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec(t, db, string(ddl))
	exec(t, db, "PRAGMA journal_mode=WAL")
	exec(t, db, "CREATE TABLE unrelated (value TEXT); INSERT INTO unrelated VALUES ('retained')")
	s, err := Open(context.Background(), path, ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return path, db, s
}

func exec(t *testing.T, db *sql.DB, query string, args ...interface{}) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func insert(t *testing.T, db *sql.DB, id, integration string, active interface{}, created int64) {
	t.Helper()
	exec(t, db, "INSERT INTO credential VALUES (?, ?, 'label', ?, 'legacy-connector', 'legacy-method', ?, ?, ?)", id, integration, originalValue, active, created, created)
}

func value(t *testing.T, raw string) Value {
	t.Helper()
	v, err := ParseValue(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func bound(t *testing.T, s *Store, id, integration string) Credential {
	t.Helper()
	c, err := s.Bound(context.Background(), id, integration)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNativeOrderingAndBoundSelection(t *testing.T) {
	_, db, s := fixture(t)
	insert(t, db, "null-newer", "anthropic", nil, 100)
	insert(t, db, "zero", "anthropic", 0, 1)
	insert(t, db, "active-a", "anthropic", 1, 2)
	insert(t, db, "active-z", "anthropic", 1, 2)
	insert(t, db, "other", "openai", 1, 999)
	assertActive := func(want string) {
		t.Helper()
		c, err := s.Active(context.Background(), "anthropic")
		if err != nil || c.ID != want {
			t.Fatalf("active ID = %q, error = %v; want %q", c.ID, err, want)
		}
	}
	assertActive("active-z")
	exec(t, db, "UPDATE credential SET active = NULL WHERE integration_id = 'anthropic'")
	assertActive("null-newer")
	exec(t, db, "UPDATE credential SET active = 1 WHERE id = 'active-a'")
	assertActive("active-a")
	if got := bound(t, s, "null-newer", "anthropic"); got.ID != "null-newer" || got.Active.Valid {
		t.Fatal("bound read redirected or lost null flag")
	}
	if _, err := s.Bound(context.Background(), "other", "anthropic"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong integration: %v", err)
	}
	if _, err := s.Active(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestCASMutationMaskAndReplacementSelection(t *testing.T) {
	_, db, s := fixture(t)
	insert(t, db, "bound", "anthropic", 0, 5)
	insert(t, db, "selected", "anthropic", 1, 6)
	insert(t, db, "other", "openai", 1, 7)
	before := bound(t, s, "bound", "anthropic")
	unrelated := bound(t, s, "other", "openai")
	selected := bound(t, s, "selected", "anthropic")
	replacement, err := before.Value.WithTokens("rotated-access", "rotated-refresh", 2000)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.CompareAndSwapValue(context.Background(), before, replacement)
	if err != nil {
		t.Fatal(err)
	}
	if after.TimeUpdated <= before.TimeUpdated || after.Value.raw != replacement.raw {
		t.Fatal("token update or timestamp missing")
	}
	mask := after
	mask.Value, mask.TimeUpdated = before.Value, before.TimeUpdated
	if !reflect.DeepEqual(mask, before) {
		t.Fatal("CAS modified fields outside value/time_updated")
	}
	if !reflect.DeepEqual(selected, bound(t, s, "selected", "anthropic")) || !reflect.DeepEqual(unrelated, bound(t, s, "other", "openai")) {
		t.Fatal("CAS changed another row")
	}
	oauth, err := after.Value.OAuth()
	if err != nil || oauth.MethodID != "claude-max" || oauth.Expires != 2000 || !strings.Contains(string(oauth.Metadata), "test-account-secret") || !strings.Contains(after.Value.raw, `"future":"retain"`) {
		t.Fatal("OAuth metadata or native method lost")
	}
	if _, err := s.CompareAndSwapValue(context.Background(), before, replacement); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale snapshot: %v", err)
	}
	exec(t, db, "DELETE FROM credential WHERE id = 'bound'")
	if _, err := s.CompareAndSwapValue(context.Background(), after, replacement); !errors.Is(err, ErrConflict) {
		t.Fatalf("deleted row: %v", err)
	}
	insert(t, db, "bound", "anthropic", 0, 50)
	if _, err := s.CompareAndSwapValue(context.Background(), after, replacement); !errors.Is(err, ErrConflict) {
		t.Fatalf("recreated row: %v", err)
	}
	var kept string
	if err := db.QueryRowContext(context.Background(), "SELECT value FROM unrelated").Scan(&kept); err != nil || kept != "retained" {
		t.Fatal("unrelated table changed")
	}
}

func TestConcurrentCASHasOneWinner(t *testing.T) {
	path, db, s := fixture(t)
	insert(t, db, "bound", "anthropic", 1, 5)
	second, err := Open(context.Background(), path, ReadWrite)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	before := bound(t, s, "bound", "anthropic")
	ready := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for _, store := range []*Store{s, second} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-ready
			_, err := store.CompareAndSwapValue(context.Background(), before, before.Value)
			results <- err
		}()
	}
	close(ready)
	workers.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			winners++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners %d conflicts %d", winners, conflicts)
	}
}

func TestCASFencesRawValueAndNativeVersion(t *testing.T) {
	for _, mutation := range []string{
		"value = value || ' '",
		"time_updated = time_updated + 1",
		"time_created = time_created + 1",
		"integration_id = 'openai'",
	} {
		t.Run(mutation, func(t *testing.T) {
			_, db, s := fixture(t)
			insert(t, db, "bound", "anthropic", 1, 1)
			before := bound(t, s, "bound", "anthropic")
			exec(t, db, "UPDATE credential SET "+mutation+" WHERE id = 'bound'")
			changed := dump(t, db)
			if _, err := s.CompareAndSwapValue(context.Background(), before, before.Value); !errors.Is(err, ErrConflict) {
				t.Fatalf("native mutation conflict: %v", err)
			}
			if dump(t, db) != changed {
				t.Fatal("conflict overwrote native change")
			}
		})
	}
}

func TestCredentialErrorsExcludeSecrets(t *testing.T) {
	_, _, s := fixture(t)
	input := CreateInput{ID: "test-secret-id", IntegrationID: "test-secret-integration", Value: value(t, originalValue)}
	if _, err := s.Create(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	_, err := s.Create(context.Background(), input)
	if !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "account") {
		t.Fatalf("creation diagnostic was not redacted: %v", err)
	}
}

func TestNativeCreationAndReservation(t *testing.T) {
	_, db, s := fixture(t)
	ctx := context.Background()
	id, err := ReserveID()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^cred_[0-9a-f]{12}[0-9A-Za-z]{14}$`).MatchString(id) {
		t.Fatal("non-native ID")
	}
	first, err := s.Create(ctx, CreateInput{ID: id, IntegrationID: "anthropic", Value: value(t, originalValue)})
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != id || first.Label != "default" || !first.Active.Bool || first.ConnectorID.Valid || first.MethodID.Valid || first.TimeCreated != first.TimeUpdated {
		t.Fatal("first-login conventions differ")
	}
	if _, err := s.Create(ctx, CreateInput{ID: id, IntegrationID: "anthropic", Value: first.Value, Activate: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate reservation: %v", err)
	}
	if !reflect.DeepEqual(first, bound(t, s, id, "anthropic")) {
		t.Fatal("failed create changed selection")
	}
	insert(t, db, "other", "openai", 1, 9)
	other := bound(t, s, "other", "openai")
	second, err := s.Create(ctx, CreateInput{IntegrationID: "anthropic", Value: first.Value})
	if err != nil || second.Active.Bool {
		t.Fatalf("inactive create: %v", err)
	}
	active, err := s.Active(ctx, "anthropic")
	if err != nil || active.ID != id {
		t.Fatal("inactive create redirected selected account")
	}
	third, err := s.Create(ctx, CreateInput{IntegrationID: "anthropic", Value: first.Value, Activate: true})
	if err != nil || !third.Active.Bool {
		t.Fatalf("active create: %v", err)
	}
	if !reflect.DeepEqual(other, bound(t, s, "other", "openai")) {
		t.Fatal("creation modified another integration")
	}
	if bound(t, s, id, "anthropic").Active.Bool {
		t.Fatal("old selected row still active")
	}
}

func TestCreationPinsLegacySelection(t *testing.T) {
	_, db, s := fixture(t)
	insert(t, db, "legacy", "anthropic", nil, 1)
	_, err := s.Create(context.Background(), CreateInput{IntegrationID: "anthropic", Value: value(t, originalValue)})
	if err != nil {
		t.Fatal(err)
	}
	active, err := s.Active(context.Background(), "anthropic")
	if err != nil || active.ID != "legacy" || !active.Active.Bool {
		t.Fatal("native legacy selection was not pinned")
	}
}

func TestGuestSeedReselectsStableRow(t *testing.T) {
	_, db, s := fixture(t)
	insert(t, db, "other", "openai", 1, 8)
	other := bound(t, s, "other", "openai")
	input := CreateInput{ID: "guest-bound", IntegrationID: "anthropic", Value: value(t, `{"type":"oauth","methodID":"claude-max","access":"sentinel-access","refresh":"sentinel-refresh","expires":9999,"metadata":{"account":"guest"}}`)}
	first, err := s.SeedGuest(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	insert(t, db, "guest-login", "anthropic", 1, 10)
	login := bound(t, s, "guest-login", "anthropic")
	exec(t, db, "UPDATE credential SET active = 0, label = 'keep-label' WHERE id = 'guest-bound'")
	before := bound(t, s, "guest-bound", "anthropic")
	second, err := s.SeedGuest(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.TimeCreated != first.TimeCreated || second.Label != "keep-label" || !second.Active.Bool || second.TimeUpdated <= before.TimeUpdated {
		t.Fatal("guest identity or selection lost")
	}
	loginAfter := bound(t, s, "guest-login", "anthropic")
	if loginAfter.Active.Bool || !loginAfter.Active.Valid || loginAfter.TimeUpdated <= login.TimeUpdated {
		t.Fatal("competing guest account not deselected")
	}
	loginAfter.Active, loginAfter.TimeUpdated = login.Active, login.TimeUpdated
	if !reflect.DeepEqual(loginAfter, login) || !reflect.DeepEqual(other, bound(t, s, "other", "openai")) {
		t.Fatal("guest seed changed unrelated values")
	}
	var count int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM credential WHERE id = 'guest-bound'").Scan(&count); err != nil || count != 1 {
		t.Fatal("guest seed duplicated row")
	}
	input.IntegrationID = "openai"
	if _, err := s.SeedGuest(context.Background(), input); !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-integration seed: %v", err)
	}
}

func TestMissingSchemaAndCorruptionRefuseWrites(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	for _, mode := range []Mode{ReadOnly, ReadWrite} {
		if s, err := Open(context.Background(), missing, mode); err == nil {
			if err := s.Close(); err != nil {
				t.Error(err)
			}
			t.Fatal("missing DB opened")
		}
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing DB created")
	}
	for _, mutation := range []string{
		"DROP TABLE credential",
		"ALTER TABLE credential ADD extra TEXT",
		"CREATE TRIGGER unsafe AFTER UPDATE ON credential BEGIN DELETE FROM unrelated; END",
		"INSERT INTO credential VALUES ('bad', 'anthropic', 'label', 'secret-invalid-json', NULL, NULL, 1, 1, 1)",
		"INSERT INTO credential VALUES ('bad', 'anthropic', 'label', '{\"type\":\"oauth\"}', NULL, NULL, 1, 1, 1)",
		"INSERT INTO credential VALUES ('bad', 'anthropic', 'label', '{\"type\":\"external\",\"methodID\":\"azure-cli\"}', NULL, NULL, 7, 1, 1)",
		"INSERT INTO credential VALUES ('bad', 'anthropic', 'label', '{\"type\":\"key\",\"key\":\"test\"}', NULL, NULL, 1, 'invalid', 1)",
	} {
		t.Run(mutation, func(t *testing.T) {
			path, db, s := fixture(t)
			exec(t, db, mutation)
			before := dump(t, db)
			if opened, err := Open(context.Background(), path, ReadWrite); err == nil {
				if err := opened.Close(); err != nil {
					t.Error(err)
				}
				t.Fatal("unsupported database opened")
			}
			if _, err := s.Create(context.Background(), CreateInput{IntegrationID: "anthropic", Value: value(t, originalValue)}); err == nil {
				t.Fatal("unsupported database written")
			}
			if after := dump(t, db); after != before {
				t.Fatal("refusal changed database contents")
			}
		})
	}
	corrupt := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(corrupt, []byte("not a SQLite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(context.Background(), corrupt, ReadWrite); err == nil {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("corrupt DB opened")
	}
	bytes, err := os.ReadFile(corrupt)
	if err != nil || string(bytes) != "not a SQLite database" {
		t.Fatal("corrupt DB changed")
	}
}

func TestReadOnlyStillRejectsInvalidSchema(t *testing.T) {
	for _, mutation := range []string{
		"DROP TABLE credential",
		"ALTER TABLE credential ADD extra TEXT",
		"CREATE TRIGGER unsafe AFTER UPDATE ON credential BEGIN DELETE FROM unrelated; END",
	} {
		t.Run(mutation, func(t *testing.T) {
			path, db, _ := fixture(t)
			exec(t, db, mutation)
			before := dump(t, db)
			if opened, err := Open(t.Context(), path, ReadOnly); err == nil {
				if err := opened.Close(); err != nil {
					t.Error(err)
				}
				t.Fatal("read-only open accepted unsupported schema")
			}
			if dump(t, db) != before {
				t.Fatal("read-only open changed the store")
			}
		})
	}
}

func TestReadOnlyIsolatesMalformedCredentialsAndWritesValidateWholeStore(t *testing.T) {
	for _, mutation := range []struct{ name, sql string }{
		{"invalid-json", `UPDATE credential SET value = 'secret-invalid-json' WHERE id = 'bad'`},
		{"invalid-oauth", `UPDATE credential SET value = '{"type":"oauth"}' WHERE id = 'bad'`},
		{"invalid-active", `UPDATE credential SET active = 7 WHERE id = 'bad'`},
		{"invalid-timestamp", `UPDATE credential SET time_created = 'invalid' WHERE id = 'bad'`},
		{"invalid-storage-type", `UPDATE credential SET label = x'736563726574' WHERE id = 'bad'`},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			path, db, writable := fixture(t)
			insert(t, db, "good", "openai", 1, 1)
			insert(t, db, "fallback", "anthropic", 0, 1)
			insert(t, db, "bad", "anthropic", 1, 2)
			snapshot := bound(t, writable, "good", "openai")
			exec(t, db, mutation.sql)
			before := dump(t, db)
			readonly, err := Open(t.Context(), path, ReadOnly)
			if err != nil {
				t.Fatalf("read-only open with unrelated malformed credential: %v", err)
			}
			t.Cleanup(func() {
				if err := readonly.Close(); err != nil {
					t.Error(err)
				}
			})
			for _, read := range []struct {
				name string
				run  func(string, string) (Credential, error)
			}{
				{"active", func(_, integration string) (Credential, error) { return readonly.Active(t.Context(), integration) }},
				{"bound", func(id, integration string) (Credential, error) { return readonly.Bound(t.Context(), id, integration) }},
			} {
				if got, err := read.run("good", "openai"); err != nil || !reflect.DeepEqual(got, snapshot) {
					t.Fatalf("%s unrelated credential: %v", read.name, err)
				}
				if _, err := read.run("bad", "anthropic"); err == nil {
					t.Fatalf("%s selected malformed credential: %v", read.name, err)
				}
			}
			if opened, err := Open(t.Context(), path, ReadWrite); err == nil {
				if opened != nil {
					if err := opened.Close(); err != nil {
						t.Error(err)
					}
				}
				t.Fatalf("writable open with malformed credential: %v", err)
			}
			input := CreateInput{ID: "new", IntegrationID: "openai", Value: snapshot.Value, Activate: true}
			for _, write := range []struct {
				name string
				run  func() (Credential, error)
			}{
				{"create", func() (Credential, error) { return writable.Create(t.Context(), input) }},
				{"CAS", func() (Credential, error) { return writable.CompareAndSwapValue(t.Context(), snapshot, snapshot.Value) }},
				{"seed", func() (Credential, error) { return writable.SeedGuest(t.Context(), input) }},
			} {
				if _, err := write.run(); err == nil {
					t.Fatalf("%s with unrelated malformed credential: %v", write.name, err)
				}
			}
			if dump(t, db) != before {
				t.Fatal("credential reads or refused writes changed the store")
			}
		})
	}
}

func TestTablePoliciesRefuseAllOperationsWithoutWrites(t *testing.T) {
	for _, replacement := range []struct{ from, to string }{
		{"`id` text PRIMARY KEY", "`id` text PRIMARY KEY ON CONFLICT REPLACE"},
		{"`id` text PRIMARY KEY", "`id` text PRIMARY KEY ON CONFLICT IGNORE"},
		{"`id` text PRIMARY KEY", "`id` text COLLATE NOCASE PRIMARY KEY"},
		{"`id` text PRIMARY KEY", "`id` text COLLATE RTRIM PRIMARY KEY"},
		{"`integration_id` text", "`integration_id` text COLLATE NOCASE"},
		{"`value` text NOT NULL", "`value` text COLLATE NOCASE NOT NULL"},
		{"`value` text NOT NULL", "`value` text NOT NULL ON CONFLICT REPLACE"},
		{"`value` text NOT NULL", "`value` text NOT NULL CHECK (length(value) > 0)"},
	} {
		t.Run(replacement.to, func(t *testing.T) {
			path, db, s := fixture(t)
			insert(t, db, "bound", "anthropic", 1, 1)
			insert(t, db, "other", "openai", 1, 2)
			snapshot := bound(t, s, "bound", "anthropic")
			var beforeInfo, afterInfo string
			const infoQuery = `SELECT group_concat(name || ':' || type || ':' || "notnull" || ':' || pk, ',') FROM pragma_table_info('credential')`
			if err := db.QueryRowContext(context.Background(), infoQuery).Scan(&beforeInfo); err != nil {
				t.Fatal(err)
			}
			ddl, err := os.ReadFile("testdata/credential.sql")
			if err != nil {
				t.Fatal(err)
			}
			exec(t, db, "ALTER TABLE credential RENAME TO previous_credential")
			exec(t, db, strings.Replace(string(ddl), replacement.from, replacement.to, 1))
			exec(t, db, "INSERT INTO credential SELECT * FROM previous_credential; DROP TABLE previous_credential")
			if err := db.QueryRowContext(context.Background(), infoQuery).Scan(&afterInfo); err != nil {
				t.Fatal(err)
			}
			if beforeInfo != afterInfo {
				t.Fatal("regression schema must retain the same table_info shape")
			}
			before := dump(t, db)
			for _, mode := range []Mode{ReadOnly, ReadWrite} {
				opened, err := Open(context.Background(), path, mode)
				if err == nil {
					if err := opened.Close(); err != nil {
						t.Error(err)
					}
					t.Fatal("unsupported table definition opened")
				}
				if !errors.Is(err, ErrSchema) {
					t.Fatalf("unsupported table definition: %v", err)
				}
			}
			input := CreateInput{ID: "bound", IntegrationID: "anthropic", Value: snapshot.Value, Activate: true}
			for _, operation := range []struct {
				name string
				run  func() (Credential, error)
			}{
				{"create", func() (Credential, error) { return s.Create(context.Background(), input) }},
				{"CAS", func() (Credential, error) {
					return s.CompareAndSwapValue(context.Background(), snapshot, snapshot.Value)
				}},
				{"seed", func() (Credential, error) { return s.SeedGuest(context.Background(), input) }},
				{"bound", func() (Credential, error) { return s.Bound(context.Background(), "BOUND", "ANTHROPIC") }},
				{"active", func() (Credential, error) { return s.Active(context.Background(), "ANTHROPIC") }},
			} {
				if _, err := operation.run(); !errors.Is(err, ErrSchema) {
					t.Fatalf("%s unsupported table definition: %v", operation.name, err)
				}
				if dump(t, db) != before {
					t.Fatalf("%s changed rows or schema", operation.name)
				}
			}
		})
	}
}

func TestNativeDefinitionFormattingAndBinaryIdentity(t *testing.T) {
	for _, quote := range []string{"", "`", "\"", "["} {
		t.Run("quote="+quote, func(t *testing.T) {
			path, db, s := fixture(t)
			exec(t, db, "DROP TABLE credential")
			definition := credentialDefinition
			closeQuote := quote
			if quote == "[" {
				closeQuote = "]"
			}
			for _, name := range []string{"credential", "id", "integration_id", "label", "value", "connector_id", "method_id", "active", "time_created", "time_updated"} {
				definition = regexp.MustCompile(`\b`+name+`\b`).ReplaceAllString(definition, quote+name+closeQuote)
			}
			definition = strings.ReplaceAll(definition, " ", "\n\t") + ";"
			exec(t, db, definition)
			insert(t, db, "Mixed-ID", "Mixed-Integration", 1, 1)
			opened, err := Open(context.Background(), path, ReadOnly)
			if err != nil {
				t.Fatal(err)
			}
			if err := opened.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Bound(context.Background(), "Mixed-ID", "Mixed-Integration"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Bound(context.Background(), "mixed-id", "Mixed-Integration"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("ID case changed binding: %v", err)
			}
			if _, err := s.Bound(context.Background(), "Mixed-ID", "mixed-integration"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("integration case changed binding: %v", err)
			}
			if _, err := s.Active(context.Background(), "mixed-integration"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("integration case changed selection: %v", err)
			}
			snapshot := bound(t, s, "Mixed-ID", "Mixed-Integration")
			exec(t, db, "UPDATE credential SET value = ? WHERE id = ?", strings.Replace(originalValue, "test-access-secret", "TEST-ACCESS-SECRET", 1), snapshot.ID)
			before := dump(t, db)
			if _, err := s.CompareAndSwapValue(context.Background(), snapshot, snapshot.Value); !errors.Is(err, ErrConflict) {
				t.Fatalf("value case did not conflict: %v", err)
			}
			if dump(t, db) != before {
				t.Fatal("case-only stale CAS wrote rows")
			}
		})
	}
}

func dump(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	rows, err := db.QueryContext(context.Background(), "SELECT type, name, sql FROM sqlite_master ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	credentialExists := false
	for rows.Next() {
		var kind, name string
		var definition sql.NullString
		if err := rows.Scan(&kind, &name, &definition); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s|%s|%s\n", kind, name, definition.String)
		credentialExists = credentialExists || name == "credential"
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	if credentialExists {
		rows, err = db.QueryContext(context.Background(), "SELECT quote(id), quote(integration_id), quote(label), quote(value), quote(connector_id), quote(method_id), quote(active), quote(time_created), quote(time_updated) FROM credential ORDER BY id COLLATE BINARY")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, integration, label, value, connector, method, active, created, updated string
			if err := rows.Scan(&id, &integration, &label, &value, &connector, &method, &active, &created, &updated); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s|%s|%s|%s|%s|%s|%s|%s|%s\n", id, integration, label, value, connector, method, active, created, updated)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	var unrelated string
	if err := db.QueryRowContext(context.Background(), "SELECT value FROM unrelated").Scan(&unrelated); err != nil {
		t.Fatal(err)
	}
	b.WriteString(unrelated)
	return b.String()
}

func TestReadOnlyAndBusyTimeout(t *testing.T) {
	path, db, s := fixture(t)
	insert(t, db, "bound", "anthropic", 1, 1)
	ro, err := Open(context.Background(), path, ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := ro.Close(); err != nil {
			t.Error(err)
		}
	})
	before := bound(t, ro, "bound", "anthropic")
	if _, err := ro.CompareAndSwapValue(context.Background(), before, before.Value); err == nil {
		t.Fatal("read-only update succeeded")
	}
	if !reflect.DeepEqual(before, bound(t, s, "bound", "anthropic")) {
		t.Fatal("read-only attempt modified row")
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = s.CompareAndSwapValue(context.Background(), before, before.Value)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("writer contention: %v", err)
	}
	const schedulingAllowance = time.Second
	if elapsed > BusyTimeout+schedulingAllowance {
		t.Fatalf("busy timeout exceeded: %s", elapsed)
	}
	if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}

func TestReadsRejectCorruptStorageAfterOpen(t *testing.T) {
	_, db, s := fixture(t)
	insert(t, db, "bound", "anthropic", 1, 1)
	exec(t, db, "UPDATE credential SET label = x'736563726574' WHERE id = 'bound'")
	if _, err := s.Bound(context.Background(), "bound", "anthropic"); !errors.Is(err, ErrShape) {
		t.Fatalf("bound corrupt storage: %v", err)
	}
	if _, err := s.Active(context.Background(), "anthropic"); !errors.Is(err, ErrShape) {
		t.Fatalf("active corrupt storage: %v", err)
	}
}

func TestValueShapesAndRedaction(t *testing.T) {
	for _, raw := range []string{originalValue, `{"type":"key","key":"test-secret","configuration":{"str":"s","bool":true,"number":1.5,"array":["x"]}}`, `{"type":"external","methodID":"azure-cli"}`} {
		v := value(t, raw)
		for _, format := range []string{"%v", "%+v", "%#v"} {
			for _, object := range []interface{}{v, Credential{Value: v}, CreateInput{Value: v}, OAuth{Access: "test-secret", Metadata: []byte("test-secret")}} {
				if got := fmt.Sprintf(format, object); strings.Contains(got, "secret") || strings.Contains(got, "account") {
					t.Fatalf("format %s leaked secrets", format)
				}
			}
		}
	}
	for _, raw := range []string{`null`, `[]`, `{"type":"future"}`, `{"type":"key","key":null}`, `{"type":"key","key":"s","configuration":{"x":{}}}`, `{"type":"key","key":"s","configuration":{"x":[null]}}`, `{"type":"external","methodID":"x","metadata":null}`, `{"type":"oauth","methodID":"m","access":"s","refresh":"r","expires":-1}`, `{"type":"oauth","methodID":"m","access":"s","refresh":"r","expires":1.5}`} {
		if _, err := ParseValue(raw); !errors.Is(err, ErrShape) {
			t.Fatalf("invalid value accepted: %v", err)
		}
	}
}
