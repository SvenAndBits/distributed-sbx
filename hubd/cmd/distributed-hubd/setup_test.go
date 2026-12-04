package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// execute runs one command of the tree on its own, the way the root would run
// it — which is how a verb whose machine is a fake is exercised, since the root
// hands its verbs this machine.
func execute(ctx context.Context, cmd *cobra.Command, args []string, out io.Writer) error {
	cmd.SetArgs(args)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true

	return cmd.ExecuteContext(ctx)
}

// machine is the filesystem and the unit `setup` is run against, with systemctl
// recorded rather than run: enabling a unit on the machine running the suite is
// not a test, it is a change.
type machine struct {
	host setup.Host

	// scope is the unit this machine's operator turned on. The system one, which
	// is the ordinary way to run a hub.
	scope setup.Scope

	mu  sync.Mutex
	ran [][]string
}

func newMachine(t *testing.T) *machine {
	t.Helper()

	// Cleared, because databaseFor and the daemon's flags both read these: a
	// developer with one exported gets different behaviour from CI, and the
	// failure lands in whichever test happens to read it.
	for _, name := range []string{
		"DISTRIBUTED_DB", "DISTRIBUTED_ORIGINS", "DISTRIBUTED_PUBLIC_URL", "DISTRIBUTED_ADDR",
	} {
		t.Setenv(name, "")
	}

	root := t.TempDir()
	unitDir := filepath.Join(root, "usr", "lib", "systemd", "system")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatalf("make %s: %v", unitDir, err)
	}
	unit := filepath.Join(unitDir, "distributed-hubd.service")
	if err := os.WriteFile(unit, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatalf("install a unit: %v", err)
	}

	m := &machine{scope: setup.System}
	m.host = setup.Host{
		Root: root,
		Home: root,
		GOOS: "linux",
		Run: func(_ context.Context, name string, args ...string) (string, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.ran = append(m.ran, append([]string{name}, args...))

			return m.answer(args), nil
		},
	}

	return m
}

// answer is what this machine's systemctl says. Only the two questions matter:
// `is-enabled` and `is-active` are how a command works out which of the two
// daemons is the one doing the work. Everything else is recorded and says
// nothing.
func (m *machine) answer(args []string) string {
	asked := setup.System
	if len(args) > 0 && args[0] == "--user" {
		asked, args = setup.User, args[1:]
	}
	if len(args) == 0 {
		return ""
	}

	if args[0] != "is-enabled" && args[0] != "is-active" {
		return ""
	}
	if asked != m.scope {
		return "disabled"
	}
	if args[0] == "is-active" {
		return "active"
	}

	return "enabled"
}

// changes is the commands that would have altered this machine, as opposed to
// the questions asked to work out what to do. Asserting on "nothing ran" stopped
// being possible once choosing a scope meant asking systemctl.
func (m *machine) changes() [][]string {
	var changed [][]string
	for _, ran := range m.commands() {
		if len(ran) > 0 && !asking(ran) {
			changed = append(changed, ran)
		}
	}

	return changed
}

func asking(command []string) bool {
	for _, word := range command {
		if word == "is-enabled" || word == "is-active" {
			return true
		}
	}

	return false
}

func (m *machine) commands() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return append([][]string(nil), m.ran...)
}

func (m *machine) env(t *testing.T) map[string]string {
	t.Helper()

	path, err := m.host.EnvPath(setup.Hub, setup.System)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}

	return values
}

func TestHubSetupWritesTheConfigurationAndTurnsTheUnitOn(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	err := runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ORIGINS":    appOrigin,
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
	}, m.host, &out)
	if err != nil {
		t.Fatalf("runSetupHub: %v\n%s", err, out.String())
	}

	env := m.env(t)
	if env["DISTRIBUTED_ORIGINS"] != appOrigin {
		t.Errorf("DISTRIBUTED_ORIGINS = %q, want %q", env["DISTRIBUTED_ORIGINS"], appOrigin)
	}
	if env["DISTRIBUTED_PUBLIC_URL"] != "https://hub.example" {
		t.Errorf("DISTRIBUTED_PUBLIC_URL = %q", env["DISTRIBUTED_PUBLIC_URL"])
	}

	if changed := m.changes(); len(changed) != 1 ||
		strings.Join(changed[0], " ") != "systemctl enable --now distributed-hubd" {
		t.Errorf("did %v, want one enable of the system unit", changed)
	}
}

const recordedSettingsLine = "The public URL, relay host and scheme, and origins are recorded on the hub's first start"

// sealingTPM stands in for the TPM2 a Linux setup seals the hub's key to; this
// test is about what setup prints, and macOS never asks the sealer.
type sealingTPM struct{}

func (sealingTPM) HasTPM2(context.Context) (bool, error) { return true, nil }

func (sealingTPM) Seal(_ context.Context, dek []byte) ([]byte, error) { return dek, nil }

// A new hub records its public URL, relay host and scheme, and origins on its
// first start, so setup says so before it writes them; a re-run against an
// existing database does not.
func TestHubSetupSaysThatTheRecordedSettingsCannotChangeOnlyForANewDatabase(t *testing.T) {
	m := newMachine(t)
	m.host.Sealer = sealingTPM{}
	database := filepath.Join(t.TempDir(), "hub.db")
	settings := map[string]string{
		"DISTRIBUTED_DB":         database,
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
	}

	var first bytes.Buffer
	if err := runSetupHub(t.Context(), "", settings, m.host, &first); err != nil {
		t.Fatalf("runSetupHub on a new database: %v\n%s", err, first.String())
	}
	if !strings.Contains(first.String(), recordedSettingsLine) {
		t.Errorf("new database: setup said %q, want it to contain %q", first.String(), recordedSettingsLine)
	}

	if err := os.WriteFile(database, nil, 0o600); err != nil {
		t.Fatalf("create the database: %v", err)
	}
	var again bytes.Buffer
	if err := runSetupHub(t.Context(), "", settings, m.host, &again); err != nil {
		t.Fatalf("runSetupHub on an existing database: %v\n%s", err, again.String())
	}
	if strings.Contains(again.String(), recordedSettingsLine) {
		t.Errorf("existing database: setup said %q, want no %q", again.String(), recordedSettingsLine)
	}
}

// A hub only this machine reaches needs neither origins nor a public URL — the
// desktop app's origin is built in — so setup does not ask for them.
func TestHubSetupDoesNotAskForAddressesALocalHubDoesNotNeed(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	if err := runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ADDR": "127.0.0.1:3000",
	}, m.host, &out); err != nil {
		t.Fatalf("runSetupHub: %v", err)
	}

	said := out.String()
	for _, flag := range []string{"--origins", "--public-url"} {
		if strings.Contains(said, flag) {
			t.Errorf("said %q, which asks for %s", said, flag)
		}
	}
}

// An origin that a browser will never send is a hub that comes up looking
// healthy and answers nobody. The daemon already refuses to start with one; this
// is that failure moved to where somebody is watching.
//
// Against the command with a fake machine, deliberately: the root builds this
// verb with `setup.Host{}`, which is this computer, and a test whose only
// protection from writing /etc/distributed/hubd.env and running `systemctl` is
// the check it is testing would start editing the developer's computer the
// moment the check moved.
func TestHubSetupRefusesAnOriginThatIsNotOne(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	err := execute(t.Context(), newSetupCommand(m.host, &out),
		[]string{"--origins", "https://app.example/nested"}, &out)
	if err == nil {
		t.Fatal("setup accepted an origin with a path on it")
	}
	if !strings.Contains(err.Error(), "origins") {
		t.Errorf("error = %v, want it to name the flag", err)
	}

	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing", changed)
	}
	if len(m.env(t)) != 0 {
		t.Errorf("wrote %v, want nothing", m.env(t))
	}
}

// A relative --db written into the env file would only be refused later, by the
// unit's first serve, where nobody is looking.
func TestHubSetupRefusesARelativeDatabase(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	err := execute(t.Context(), newSetupCommand(m.host, &out), []string{"--db", "hub.db"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--db") {
		t.Fatalf("setup = %v, want a refusal that names the flag", err)
	}

	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing", changed)
	}
	if len(m.env(t)) != 0 {
		t.Errorf("wrote %v, want nothing", m.env(t))
	}
}

// A relative DISTRIBUTED_DATA_DIR already in the hub's environment file is
// refused before setup writes the file, bootstraps encryption or starts the
// unit, as a relative --data-dir is.
func TestHubSetupRefusesARelativeDataDirectoryInTheEnvironmentFile(t *testing.T) {
	m := newMachine(t)
	path, err := m.host.EnvPath(setup.Hub, setup.System)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("DISTRIBUTED_DATA_DIR=relative/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = runSetupHub(t.Context(), "", map[string]string{
		"DISTRIBUTED_ORIGINS":    appOrigin,
		"DISTRIBUTED_PUBLIC_URL": "https://hub.example",
		"DISTRIBUTED_DB":         filepath.Join(t.TempDir(), "hub.sqlite"),
	}, m.host, &out)
	want := `the data directory "relative/data" is relative: --data-dir (or DISTRIBUTED_DATA_DIR) must be an absolute path`
	if err == nil || err.Error() != want {
		t.Fatalf("setup = %v, want %q", err, want)
	}
	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing", changed)
	}
	if got := m.env(t); len(got) != 1 || got["DISTRIBUTED_DATA_DIR"] != "relative/data" {
		t.Errorf("environment file holds %v, want it unchanged", got)
	}
}

// Losing the password printed on the first start used to mean
// `distributed-hubd reset`, which destroys the fleet. It sets a new one now, and
// the running daemon takes it without a restart because it reads the stored hash
// afresh on every login.
func TestThePasswordCanBeSetAgainstARunningHub(t *testing.T) {
	db := hubdArgs(t, storetest.New(t))
	h := start(t, db)

	if _, status := h.logIn(h.password); status != http.StatusOK {
		t.Fatalf("the printed password does not work: %d", status)
	}

	var out bytes.Buffer
	replacement := "abcd-ef01-2345-6789-abcd-ef01"
	pw := newPasswordCommand(setup.Host{}, &out, &out, strings.NewReader(replacement+"\n"))
	if err := execute(t.Context(), pw, db, &out); err != nil {
		t.Fatalf("password: %v\n%s", err, out.String())
	}

	if token, status := h.logIn(replacement); status != http.StatusOK || token == "" {
		t.Errorf("logging in with the new password = %d", status)
	}
	if _, status := h.logIn(h.password); status != http.StatusUnauthorized {
		t.Errorf("the old password still works: %d", status)
	}
}

// It is read from stdin, never from an argument: everything on a machine can
// read another process's argv, and this is the secret that opens the fleet.
func TestThePasswordIsNotAnArgument(t *testing.T) {
	db := hubdArgs(t, storetest.New(t))

	var out bytes.Buffer
	pw := newPasswordCommand(setup.Host{}, &out, &out, strings.NewReader("hunter2\n"))
	err := execute(t.Context(), pw, append(db, "hunter2"), &out)
	if err == nil {
		t.Fatal("password took the secret off the command line")
	}
	if !strings.Contains(err.Error(), "unexpected arguments") {
		t.Errorf("error = %v, want it to refuse the argument", err)
	}
}

func TestAnEmptyPasswordChangesNothing(t *testing.T) {
	// A real database, because a database that is not there is refused before
	// the password is even asked for — and what this is about is the password.
	db := hubdArgs(t, storetest.New(t))

	var out bytes.Buffer
	pw := newPasswordCommand(setup.Host{}, &out, &out, strings.NewReader("\n"))
	err := execute(t.Context(), pw, db, &out)
	if err == nil {
		t.Fatal("password accepted nothing at all")
	}
	if !strings.Contains(err.Error(), "no password") {
		t.Errorf("error = %v, want it to say nothing was given", err)
	}
}

// A hub whose configuration names no database, and no --db either. There is
// deliberately no built-in default to fall back on — see databaseFor — so this
// has to stop rather than invent a path.
func TestADatabaseNothingNamesIsRefused(t *testing.T) {
	m := newMachine(t)

	var out bytes.Buffer
	err := setPassword(t.Context(), hubPaths{}, "", m.host, &out, &out, strings.NewReader("hunter2\n"))
	if !errors.Is(err, errNoDatabase) {
		// Specifically that one: "no database at %s" also mentions --db, and would
		// have let this pass with scope selection broken.
		t.Fatalf("password = %v, want errNoDatabase", err)
	}
}

// Every verb that opens the store refuses a relative database path, not only
// serve: a relative one would open a database wherever the command was run
// from.
func TestARelativeDatabaseIsRefusedBeforeTheStoreIsOpened(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")
	start(t, []string{"--db", db}).shutDown()
	t.Chdir(dir)

	var out bytes.Buffer
	err := setPassword(t.Context(), hubPaths{db: "hub.db"}, "", setup.Host{}, &out, &out, strings.NewReader("hunter2\n"))
	if err == nil || !strings.Contains(err.Error(), "--db") {
		t.Fatalf("password = %v, want a refusal that names the flag", err)
	}

	out.Reset()
	if err := run(t.Context(), []string{"reset", "--db", "hub.db"}, &out, io.Discard); err == nil ||
		!strings.Contains(err.Error(), "--db") {
		t.Fatalf("reset = %v, want a refusal that names the flag", err)
	}
	if _, statErr := os.Stat(db); statErr != nil {
		t.Errorf("the refused reset deleted the real database anyway: %v", statErr)
	}
}

// `sudo distributed-hubd password` does not load /etc/distributed/hubd.env, so a
// built-in default would name root's home. SQLite would create the file, the
// migrations would run, a password would be set on an empty database, and this
// would print success while the hub the operator is locked out of kept the
// password they had lost.
//
// Two halves: the configured database is found, and one that is not there is
// refused rather than created.
func TestThePasswordGoesToTheDatabaseTheHubIsConfiguredWith(t *testing.T) {
	m := newMachine(t)

	db := filepath.Join(t.TempDir(), "configured.db")
	envPath, err := m.host.EnvPath(setup.Hub, setup.System)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{"DISTRIBUTED_DB": db}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	// Not there yet: this command changes a hub's password, it does not make
	// hubs, and a path that does not exist is a wrong path rather than a new one.
	var out bytes.Buffer
	err = setPassword(t.Context(), hubPaths{}, "", m.host, &out, &out, strings.NewReader("hunter2\n"))
	if err == nil {
		t.Fatal("password created a database that was not there")
	}
	if _, statErr := os.Stat(db); statErr == nil {
		t.Fatalf("a database was created at %s anyway", db)
	}

	// Now there is a hub. The same command finds it through the configuration,
	// with no --db and no DISTRIBUTED_DB.
	h := start(t, []string{"--db", db})
	h.shutDown()

	out.Reset()
	replacement := "abcd-ef01-2345-6789-abcd-ef01"
	if err := setPassword(t.Context(), hubPaths{}, "", m.host,
		&out, &out, strings.NewReader(replacement+"\n")); err != nil {
		t.Fatalf("setPassword: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), db) {
		t.Errorf("said %q, want it to name the database it changed", out.String())
	}

	again := start(t, []string{"--db", db})
	if _, status := again.logIn(replacement); status != http.StatusOK {
		t.Errorf("logging in with the new password = %d", status)
	}
}
