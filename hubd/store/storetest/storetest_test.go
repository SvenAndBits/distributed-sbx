package storetest_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

func TestOpenGivesEachTestItsOwnDatabase(t *testing.T) {
	t.Parallel()
	first := storetest.Open(t)
	second := storetest.Open(t)
	if err := first.SetOperatorPassword(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	if got, err := first.OperatorPasswordHash(t.Context()); err != nil || got != "first" {
		t.Fatalf("first password = %q, err %v; want %q", got, err, "first")
	}
	if got, err := second.OperatorPasswordHash(t.Context()); err != nil || got != "" {
		t.Fatalf("second password = %q, err %v; want none", got, err)
	}
}

func TestDatabaseOpensTheSameRowsAgain(t *testing.T) {
	t.Parallel()
	d := storetest.New(t)
	first := d.Open(t)
	if err := first.SetOperatorPassword(t.Context(), "kept"); err != nil {
		t.Fatal(err)
	}
	// Closed before the cleanup closes it again, as a test that restarts a hub
	// does.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := d.Open(t).OperatorPasswordHash(t.Context()); err != nil || got != "kept" {
		t.Fatalf("reopened password = %q, err %v; want %q", got, err, "kept")
	}
}

func TestOpenContextOpensACreatedDatabase(t *testing.T) {
	t.Parallel()
	d, err := storetest.Create(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program, err := d.OpenContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := program.SetOperatorPassword(t.Context(), "program"); err != nil {
		t.Fatal(err)
	}
	if err := program.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := d.Open(t).OperatorPasswordHash(t.Context()); err != nil || got != "program" {
		t.Fatalf("password after OpenContext = %q, err %v; want %q", got, err, "program")
	}
}

func TestOpenOptions(t *testing.T) {
	t.Parallel()
	t.Run("clock", func(t *testing.T) {
		t.Parallel()
		fixed := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
		s := storetest.Open(t, storetest.WithClock(func() time.Time { return fixed }))
		issued, err := s.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
		if err != nil {
			t.Fatal(err)
		}
		if want := store.Stamp(fixed.Add(store.DefaultTokenLifetime)); issued.ExpiresAt != want {
			t.Fatalf("token expires at %s, want %s", issued.ExpiresAt, want)
		}
	})
	t.Run("without a cipher", func(t *testing.T) {
		t.Parallel()
		_, err := storetest.Open(t).SaveGithub(t.Context(), 0, store.GithubPAT, "token", "octocat", "")
		if !errors.Is(err, store.ErrSecretsUnavailable) {
			t.Fatalf("save without a cipher: %v, want %v", err, store.ErrSecretsUnavailable)
		}
	})
	t.Run("cipher", func(t *testing.T) {
		t.Parallel()
		cipher, err := crypt.NewCipher(make([]byte, crypt.DEKSize))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := storetest.Open(t, storetest.WithCipher(cipher)).SaveGithub(t.Context(), 0, store.GithubPAT, "token", "octocat", ""); err != nil {
			t.Fatalf("save with a cipher: %v", err)
		}
	})
}

func TestRawReachesTheStoresRows(t *testing.T) {
	t.Parallel()
	d := storetest.New(t)
	s := d.Open(t)
	if _, err := s.CreateEnrollmentToken(t.Context(), store.TokenGrant{}); err != nil {
		t.Fatal(err)
	}
	raw := d.Raw(t)
	var tokens int
	if err := raw.QueryRowContext(t.Context(), "SELECT count(*) FROM enrollment_tokens").Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("raw connection sees %d enrollment tokens, want 1", tokens)
	}
	if _, err := raw.ExecContext(t.Context(), "DELETE FROM enrollment_tokens"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEnrollmentToken(t.Context(), store.TokenGrant{}); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRowContext(t.Context(), "SELECT count(*) FROM enrollment_tokens").Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("after the raw delete the store left %d enrollment tokens, want 1", tokens)
	}
	var foreignKeys int
	if err := raw.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 {
		t.Fatalf("raw connection foreign_keys = %d, want 1", foreignKeys)
	}
	var busyTimeout int
	if err := raw.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("raw connection busy_timeout = %d ms, want 5000 so a write beside a running store waits for its lock", busyTimeout)
	}
}

func TestRawReadOnlyRefusesWrites(t *testing.T) {
	t.Parallel()
	d := storetest.New(t)
	if _, err := d.Open(t).CreateEnrollmentToken(t.Context(), store.TokenGrant{}); err != nil {
		t.Fatal(err)
	}
	reader := d.RawReadOnly(t)
	var tokens int
	if err := reader.QueryRowContext(t.Context(), "SELECT count(*) FROM enrollment_tokens").Scan(&tokens); err != nil || tokens != 1 {
		t.Fatalf("read-only connection sees %d enrollment tokens, err %v; want 1", tokens, err)
	}
	if _, err := reader.ExecContext(t.Context(), "DELETE FROM enrollment_tokens"); err == nil {
		t.Fatal("read-only connection deleted rows")
	}
	if err := reader.QueryRowContext(t.Context(), "SELECT count(*) FROM enrollment_tokens").Scan(&tokens); err != nil || tokens != 1 {
		t.Fatalf("after the refused delete %d enrollment tokens remain, err %v; want 1", tokens, err)
	}
}

func TestHubdStartsOnTheDatabase(t *testing.T) {
	t.Parallel()
	hubd := buildHubd(t)
	d := storetest.New(t)
	args, env := d.Hubd()
	dataDir := d.DataDir()
	if !slices.Equal(args[len(args)-2:], []string{"--data-dir", dataDir}) {
		t.Fatalf("hubd args %q do not end in --data-dir %s, the directory holding the database", args, dataDir)
	}
	setPassword(t, hubd, args, env)
	got, err := d.Open(t).OperatorPasswordHash(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got == "" {
		t.Fatal("hubd password did not set a password on the database")
	}
}

func TestHubDatabaseCommandPrintsWhatStartsHubd(t *testing.T) {
	t.Parallel()
	hubd := buildHubd(t)
	dir := t.TempDir()
	command := exec.CommandContext(t.Context(), "go", "run", "github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest/hubdatabase", dir)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	printed, err := command.Output()
	if err != nil {
		t.Fatalf("hubdatabase: %v\n%s", err, stderr.String())
	}
	var out struct {
		Args []string          `json:"args"`
		Env  map[string]string `json:"env"`
	}
	decoder := json.NewDecoder(bytes.NewReader(printed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&out); err != nil {
		t.Fatalf("decode %q: %v", printed, err)
	}
	if len(out.Args) == 0 || out.Env == nil {
		t.Fatalf("output %q lacks args or env", printed)
	}
	env := make([]string, 0, len(out.Env))
	for name, value := range out.Env {
		env = append(env, name+"="+value)
	}
	// `password` refuses a database that does not exist, so success means the
	// printed arguments name the database the command created.
	setPassword(t, hubd, out.Args, env)

	// A second run on the same directory must not replace the database.
	database := out.Args[slices.Index(out.Args, "--db")+1]
	before, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	again := exec.CommandContext(t.Context(), "go", "run", "github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest/hubdatabase", dir)
	output, err := again.CombinedOutput()
	if err == nil {
		t.Fatalf("a second run on the same directory succeeded: %s", output)
	}
	if !strings.Contains(string(output), "create database copy") || !strings.Contains(string(output), "file exists") {
		t.Fatalf("a second run failed with %q, want a refusal to replace the existing database", output)
	}
	if after, err := os.ReadFile(database); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("a second run changed the database file (read error %v)", err)
	}
}

// buildHubd compiles distributed-hubd from this checkout into a directory of
// t's own.
func buildHubd(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "distributed-hubd")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "github.com/SvenAndBits/distributed-sbx/v2/hubd/cmd/distributed-hubd")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build distributed-hubd: %v\n%s", err, output)
	}
	return binary
}

// setPassword runs `distributed-hubd password` with args and env and the
// password on standard input. The process gets a private HOME and none of the
// inherited DISTRIBUTED_ settings, so only args and env name a database.
func setPassword(t *testing.T, hubd string, args, env []string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), hubd, append([]string{"password"}, args...)...)
	command.Env = []string{"HOME=" + t.TempDir()}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "DISTRIBUTED_") && !strings.HasPrefix(entry, "HOME=") {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, env...)
	command.Stdin = strings.NewReader("a test password\n")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("distributed-hubd password %v: %v\n%s", args, err, output)
	}
}
