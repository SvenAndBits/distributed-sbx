package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// `enroll` is tested against a real hub — the actual store, the actual login,
// the actual token endpoint and the actual /enroll socket, on a real listener on
// 127.0.0.1 — because every interesting thing about this command happens between
// two programs. A fake hub here would only prove that this command talks to the
// fake.

const hubPassword = "1234-5678-9abc-def0-1234-5678"

// Share the production-cost fixture hash across hubs, as the API suites do.
// Login still verifies with the real KDF; repeated setup need not rehash the
// same password while other real-dependency suites compete for CPU and memory.
var enrollmentPasswordHash = sync.OnceValues(func() (string, error) {
	return auth.HashPassword(hubPassword)
})

// realHub is a hub daemon's worth of hub, on loopback.
type realHub struct {
	base  string
	store *store.Store
}

func newRealHub(t *testing.T, publicURL string) *realHub {
	t.Helper()

	db := storetest.Open(t)

	hashed, err := enrollmentPasswordHash()
	if err != nil {
		t.Fatalf("hash the password: %v", err)
	}
	if err := db.SetOperatorPassword(t.Context(), hashed); err != nil {
		t.Fatalf("set the password: %v", err)
	}

	way, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatalf("build the way in: %v", err)
	}

	registry := nodes.NewRegistry()
	t.Cleanup(registry.CloseAll)

	hub := &api.API{Store: db, Nodes: registry, Auth: way, PublicURL: publicURL, Version: "test"}
	t.Cleanup(hub.Stop)

	root := http.NewServeMux()
	root.Handle(nodes.Path, &nodes.Enroller{Store: db, Registry: registry})
	root.Handle("/", hub.Handler())

	server := httptest.NewServer(root)
	t.Cleanup(server.Close)

	return &realHub{base: server.URL, store: db}
}

// issue mints an enrollment token the way the Nodes screen does.
func (h *realHub) issue(t *testing.T) string {
	t.Helper()

	issued, err := h.store.CreateEnrollmentToken(t.Context(), store.TokenGrant{Uses: 1})
	if err != nil {
		t.Fatalf("issue an enrollment token: %v", err)
	}

	return issued.Token
}

func (h *realHub) enrollURL() string {
	return "ws://" + strings.TrimPrefix(h.base, "http://") + nodes.Path
}

func (h *realHub) nodeCount(t *testing.T) int {
	t.Helper()

	records, err := h.store.ListNodes(t.Context())
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}

	return len(records)
}

// machine is the filesystem and the unit this command is being run against.
type machine struct {
	host          setup.Host
	credentialDir string

	// scope is the unit this machine's operator turned on. The user one, which
	// is what the packages recommend on a machine somebody logs into — and what
	// this machine's fake systemctl answers `is-enabled` for.
	scope setup.Scope

	mu  sync.Mutex
	ran [][]string
}

func newTestMachine(t *testing.T) *machine {
	t.Helper()

	// Cleared, all of them. Every flag in this binary falls back to a
	// DISTRIBUTED_* variable, so a developer who has one exported gets different
	// behaviour from CI — and the failure would be in whichever test happens to
	// read it, not here.
	for _, name := range []string{
		"DISTRIBUTED_HUB", "DISTRIBUTED_ENROLL_TOKEN", "DISTRIBUTED_CREDENTIALS",
		"DISTRIBUTED_PROJECT_DIR", "DISTRIBUTED_ADDR", "DISTRIBUTED_NAME", setup.DataDirEnv,
	} {
		t.Setenv(name, "")
	}

	root := t.TempDir()
	home := filepath.Join(root, "home", "you")
	unitDir := filepath.Join(home, ".config", "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatalf("make a home: %v", err)
	}
	unit := filepath.Join(unitDir, "distributed-node.service")
	if err := os.WriteFile(unit, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatalf("install a unit: %v", err)
	}

	m := &machine{credentialDir: filepath.Join(root, "identity"), scope: setup.User}
	m.host = setup.Host{
		Root: root,
		Home: home,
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
	// The scope `both` is a machine running each of the two daemons, which is the
	// one case scope selection refuses to guess at.
	if m.scope != "both" && asked != m.scope {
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

func (m *machine) credentials(t *testing.T) hublink.Credentials {
	t.Helper()

	return m.credentialsIn(t, m.credentialDir)
}

func (m *machine) credentialPath() string {
	return filepath.Join(m.credentialDir, "credentials.json")
}

// defaultCredentials is where a command given no explicit credential path puts
// this machine's identity.
func (m *machine) defaultCredentials(t *testing.T) hublink.Credentials {
	t.Helper()

	return m.credentialsIn(t, filepath.Join(m.host.Home, ".distributed"))
}

func (m *machine) credentialsIn(t *testing.T, dir string) hublink.Credentials {
	t.Helper()

	saved, err := hublink.LoadCredentials(filepath.Join(dir, "credentials.json"))
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}

	return saved
}

func (m *machine) env(t *testing.T) map[string]string {
	t.Helper()

	path, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	values, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatalf("ReadEnv: %v", err)
	}

	return values
}

func TestEnrollingWithATokenWritesTheCredentialAndTheHub(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	result, err := enroll(t.Context(), enrollOptions{
		hub:         hub.enrollURL(),
		token:       hub.issue(t),
		credentials: m.credentialPath(),
		projectDir:  "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	saved := m.credentials(t)
	if saved.Credential == "" || saved.NodeID == "" {
		t.Errorf("credentials = %+v, want an identity", saved)
	}
	if saved.Hub != hub.enrollURL() {
		t.Errorf("credentials hub = %q, want %q", saved.Hub, hub.enrollURL())
	}
	if result.NodeID != saved.NodeID || result.Hub != saved.Hub || result.Credentials != m.credentialPath() {
		t.Errorf("enroll result = %+v, credentials = %+v", result, saved)
	}
	if result.Service != setup.User || !result.Restarted || result.Configuration == "" {
		t.Errorf("enroll result = %+v", result)
	}

	env := m.env(t)
	if env["DISTRIBUTED_HUB"] != hub.enrollURL() {
		t.Errorf("DISTRIBUTED_HUB = %q, want the hub", env["DISTRIBUTED_HUB"])
	}
	if env["DISTRIBUTED_PROJECT_DIR"] != "/srv/work" {
		t.Errorf("DISTRIBUTED_PROJECT_DIR = %q, want /srv/work", env["DISTRIBUTED_PROJECT_DIR"])
	}
	// The credential is deliberately not configuration: it is inheritable in an
	// environment.
	for name, value := range env {
		if value == saved.Credential {
			t.Errorf("%s holds the credential", name)
		}
	}

	if changed := m.changes(); len(changed) != 1 ||
		strings.Join(changed[0], " ") != "systemctl --user restart distributed-node" {
		t.Errorf("did %v, want one restart of the user unit", changed)
	}
}

// The failure that made this command necessary, with both halves asserted: the
// daemon binds its API port before anything else, deliberately, so pasting a
// start command onto a machine that already has a node on it dies with `address
// already in use` before enrolling anything. `enroll` is the same machine, the
// same port and the same token, and it works.
func TestTheDaemonCannotEnrolOnAHeldPortAndEnrollCan(t *testing.T) {
	var lc net.ListenConfig
	held, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer held.Close() //nolint:errcheck // the test is over by then

	hub := newRealHub(t, "")
	m := newTestMachine(t)
	token := hub.issue(t)

	// What the Nodes screen used to hand out, on this machine.
	var daemon bytes.Buffer
	err = runWith(t.Context(), []string{
		"serve",
		"--addr", held.Addr().String(),
		"--hub", hub.enrollURL(),
		"--enroll-token", token,
		"--credentials", m.credentialPath(),
		"--project-dir", t.TempDir(),
	}, &daemon, &daemon, strings.NewReader(""))
	if err == nil {
		t.Fatal("the daemon started on a port that was already held")
	}
	if !strings.Contains(err.Error(), "listen") {
		t.Errorf("daemon error = %v, want it to be about the port", err)
	}
	if m.credentials(t).Credential != "" {
		t.Fatal("the daemon enrolled after all, so this test proves nothing")
	}
	if hub.nodeCount(t) != 0 {
		t.Fatal("the hub gained a node from a daemon that never started")
	}

	// The same machine, the same port held, the same token.
	var out bytes.Buffer
	err = runEnroll(t.Context(), enrollOptions{
		hub:         hub.enrollURL(),
		token:       token,
		credentials: m.credentialPath(),
		projectDir:  "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}
	if m.credentials(t).Credential == "" {
		t.Error("nothing was enrolled")
	}
}

// Enrolling a machine twice leaves one node. The first row is the one carrying
// the operator's topics, and a node with topics is never reaped — so a second
// one is work stranded on an id that will never reconnect.
func TestEnrollingTwiceLeavesOneNode(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	for range 2 {
		var out bytes.Buffer
		err := runEnroll(t.Context(), enrollOptions{
			hub:         hub.enrollURL(),
			token:       hub.issue(t),
			credentials: m.credentialPath(),
			projectDir:  "/srv/work",
		}, m.host, nil, &out, &out, strings.NewReader(""))
		if err != nil {
			t.Fatalf("runEnroll: %v\n%s", err, out.String())
		}
	}

	if got := hub.nodeCount(t); got != 1 {
		t.Errorf("the hub has %d nodes, want 1", got)
	}
}

// The single-machine install, with no browser in it: the hub is found on
// loopback, the operator types its password, and the node issues its own token.
func TestEnrollingFindsAHubOnThisMachineAndAsksForThePassword(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{hub.base}, &out, &out, strings.NewReader(hubPassword+"\n"))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	if m.credentials(t).Credential == "" {
		t.Fatalf("nothing was enrolled:\n%s", out.String())
	}
	if got := hub.nodeCount(t); got != 1 {
		t.Errorf("the hub has %d nodes, want 1", got)
	}
	if !strings.Contains(out.String(), "found distributed-hubd") {
		t.Errorf("said %q, want it to name what answered", out.String())
	}

	// The month-long operator session it opened to do that is not left on a
	// node's disk, and never touches the environment file either.
	for name, value := range m.env(t) {
		if strings.Contains(strings.ToLower(name), "session") || value == hubPassword {
			t.Errorf("%s=%s was written to the environment", name, value)
		}
	}
}

// A wrong password fails as a wrong password, with the hub's own sentence, and
// changes nothing on the machine.
func TestAWrongPasswordEnrollsNothing(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{hub.base}, &out, &out, strings.NewReader("not-the-password\n"))
	if err == nil {
		t.Fatal("runEnroll accepted a wrong password")
	}
	if !strings.Contains(err.Error(), "that is not the password") {
		t.Errorf("error = %v, want the hub's own sentence", err)
	}
	if m.credentials(t).Credential != "" {
		t.Error("a credential was written anyway")
	}
	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing that changes the machine", changed)
	}
}

// --no-restart is for an operator who would rather pick the moment, because a
// restart ends the terminals running on the machine.
func TestNoRestartWritesTheConfigurationAndLeavesTheDaemonAlone(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{
		hub:         hub.enrollURL(),
		token:       hub.issue(t),
		credentials: m.credentialPath(),
		noRestart:   true,
		projectDir:  "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	if m.env(t)["DISTRIBUTED_HUB"] == "" {
		t.Error("the configuration was not written")
	}
	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing that changes the machine", changed)
	}
	if !strings.Contains(out.String(), "systemctl --user restart distributed-node") {
		t.Errorf("said %q, want the line to run later", out.String())
	}
}

// A machine that already knows this hub, run again with nothing new: there is
// nothing to hand over, so no socket is opened. Opening one would take the live
// tunnel's place in the hub's registry for no gain.
func TestReRunningWithNothingNewOnlyWritesTheConfiguration(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	if err := hublink.SaveCredentials(
		m.credentialPath(),
		hublink.Credentials{Hub: hub.enrollURL(), NodeID: "nod_known", Credential: "ndc_known"},
	); err != nil {
		t.Fatalf("save credentials: %v", err)
	}

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, nil, &out, &out, strings.NewReader(""))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	if got := hub.nodeCount(t); got != 0 {
		t.Errorf("the hub has %d nodes, want none — nothing should have been presented", got)
	}
	if saved := m.credentials(t); saved.Credential != "ndc_known" {
		t.Errorf("credentials = %+v, want the ones this machine already held", saved)
	}
	if got := m.env(t)["DISTRIBUTED_HUB"]; got != hub.enrollURL() {
		t.Errorf("DISTRIBUTED_HUB = %q, want the remembered hub written down", got)
	}
}

// The hub does not ask where a node keeps its checkouts — it is told at
// enrollment and has never seen that machine's filesystem — so a machine that
// has not been told is refused here rather than arriving in the fleet looking
// like every other node and turning out to be unworkable.
//
// Refused before the hub is reached, so nothing is enrolled and nothing is
// written: the alternative is a node record the operator now has to forget.
func TestEnrollingRefusesAMachineWithNoProjectDirectory(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{
		hub:         hub.enrollURL(),
		token:       hub.issue(t),
		credentials: m.credentialPath(),
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if err == nil {
		t.Fatal("runEnroll enrolled a machine with nowhere to keep its projects")
	}
	if !strings.Contains(err.Error(), "DISTRIBUTED_PROJECT_DIR") {
		t.Errorf("error = %v, want it to name the setting", err)
	}

	if hub.nodeCount(t) != 0 {
		t.Error("the hub gained a node anyway")
	}
	if m.credentials(t).Credential != "" {
		t.Error("a credential was written anyway")
	}
}

// A machine already told once does not have to be told again on the command
// line: the daemon's own environment file is an answer, and it is the answer
// the hub is given.
func TestEnrollingTakesTheProjectDirectoryTheMachineAlreadyHas(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	envPath, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:         hub.enrollURL(),
		token:       hub.issue(t),
		credentials: m.credentialPath(),
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	records, listErr := hub.store.ListNodes(t.Context())
	if listErr != nil {
		t.Fatalf("ListNodes: %v", listErr)
	}
	if len(records) != 1 || records[0].ProjectDir != "/srv/work" {
		t.Errorf("nodes = %+v, want one holding the configured project directory", records)
	}
}

func TestAHubThatIsNotHereAndNotNamedIsRefusedClearly(t *testing.T) {
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{"http://127.0.0.1:1"}, &out, &out, strings.NewReader(""))
	if err == nil {
		t.Fatal("runEnroll found a hub that is not there")
	}
	if !strings.Contains(err.Error(), "--hub") {
		t.Errorf("error = %v, want it to name the flag", err)
	}
}

func TestTheAddressesAreTurnedIntoEachOther(t *testing.T) {
	for _, c := range []struct{ enroll, base string }{
		{"ws://127.0.0.1:3000/enroll", "http://127.0.0.1:3000"},
		{"wss://localhost:3000/enroll", "https://localhost:3000"},
		{"ws://[::1]:3000/enroll", "http://[::1]:3000"},
		// Not loopback: the only thing this address is used for is sending a
		// password typed at this terminal, and that goes nowhere else.
		{"wss://hub.example/enroll", ""},
		{"http://127.0.0.1:3000", ""},
		{"nonsense", ""},
	} {
		if got := httpBase(c.enroll); got != c.base {
			t.Errorf("httpBase(%q) = %q, want %q", c.enroll, got, c.base)
		}
	}

	for _, c := range []struct{ base, enroll string }{
		{"http://127.0.0.1:3000", "ws://127.0.0.1:3000/enroll"},
		{"https://hub.example", "wss://hub.example/enroll"},
		{"https://hub.example/", "wss://hub.example/enroll"},
		{"ws://127.0.0.1:3000", ""},
	} {
		if got := enrollURL(c.base); got != c.enroll {
			t.Errorf("enrollURL(%q) = %q, want %q", c.base, got, c.enroll)
		}
	}
}

// The credential has to land where the daemon being configured will look for it,
// and the two daemons look in different places: the system unit runs as its own
// user out of /var/lib/distributed, and the operator running `sudo
// distributed-node enroll` has a home of their own that daemon cannot even see
// through ProtectHome.
//
// Writing it to the wrong one is the worst shape of failure this command has: a
// perfectly good credential, a confident "enrolled", and a node that never
// connects.
func TestTheCredentialLandsWhereTheSystemDaemonReadsIt(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)
	m.scope = setup.System

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{
		hub:        hub.enrollURL(),
		token:      hub.issue(t),
		projectDir: "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	// /var/lib/distributed is the home the postinstall script gives that user,
	// and .distributed/credentials.json is the daemon's default inside it.
	want := filepath.Join(m.host.Root, "var", "lib", "distributed", ".distributed",
		"credentials.json")
	saved, err := hublink.LoadCredentials(want)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if saved.Credential == "" {
		t.Errorf("nothing at %s; it said:\n%s", want, out.String())
	}

	// And not in the operator's own home, which is where it would have gone if
	// the scope had not been consulted.
	stray := filepath.Join(m.host.Home, ".distributed", "credentials.json")
	if _, err := os.Stat(stray); err == nil {
		t.Errorf("a credential was also written to %s, where nothing reads it", stray)
	}
}

// The daemon's configured credential path wins over the default.
func TestAConfiguredCredentialPathIsWhereTheCredentialGoes(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	elsewhere := filepath.Join(t.TempDir(), "somewhere", "node-credential.json")
	envPath, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{
		"DISTRIBUTED_CREDENTIALS": elsewhere,
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:        hub.enrollURL(),
		token:      hub.issue(t),
		projectDir: "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	saved, err := hublink.LoadCredentials(elsewhere)
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}
	if saved.Credential == "" {
		t.Errorf("nothing at the configured credential path; it said:\n%s", out.String())
	}
}

// The .deb installs both unit files and enables neither, so a machine where the
// operator has turned one on must not be refused as ambiguous — this is the line
// the hub's Nodes screen prints, on the ordinary Debian install.
func TestEnrollingOnAMachineWithBothUnitFilesInstalled(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	// The system file as well, which the .deb also ships. Only the user unit is
	// on — see newTestMachine.
	dir := filepath.Join(m.host.Root, "usr", "lib", "systemd", "system")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "distributed-node.service"),
		[]byte("[Unit]\n"), 0o644); err != nil {
		t.Fatalf("install the system unit: %v", err)
	}

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:        hub.enrollURL(),
		token:      hub.issue(t),
		projectDir: "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	if m.defaultCredentials(t).Credential == "" {
		t.Error("nothing was enrolled")
	}
	if changed := m.changes(); len(changed) != 1 ||
		strings.Join(changed[0], " ") != "systemctl --user restart distributed-node" {
		t.Errorf("did %v, want one restart of the unit that is on", changed)
	}
}

// The constant this command uses to find the system daemon's state has to agree
// with the script that creates that user, and nothing but a test can hold two
// files to one path.
func TestTheSystemDaemonsHomeAgreesWithThePackage(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "..",
		"packaging", "scripts", "node-postinstall.sh"))
	if err != nil {
		t.Fatalf("read the postinstall script: %v", err)
	}

	if !strings.Contains(string(script), "--home-dir "+systemDaemonHome) {
		t.Errorf("the package does not give the daemon %s as its home:\n%s",
			systemDaemonHome, script)
	}
}

// Landing the credential in the right directory is half of it. The other half is
// that the daemon can read it: the system unit runs as `User=distributed`, and a
// file written by root at 0600 is one that user cannot open — so the command
// would say "enrolled", restart the unit, and the node would come up unclaimed
// after a run that looked perfect.
//
// The chown itself only happens as root and this suite does not run as root, so
// what is asserted here is the decision: who a file has to belong to, and whether
// this process can do anything about it. Real directories with real owners,
// because the whole question is what the filesystem says.
func TestWhoTheCredentialHasToBelongTo(t *testing.T) {
	// A directory owned by somebody else, seen by root — the case this exists for
	// and the one running the suite cannot reach. A temporary directory stands in
	// for the daemon's home; what matters is that its owner is not the caller.
	daemons := t.TempDir()

	asRoot, err := ownerOf(daemons, 0)
	if err != nil {
		t.Fatalf("ownerOf(%s, root): %v", daemons, err)
	}
	if asRoot == nil {
		t.Fatal("root found nobody to hand a directory belonging to somebody else to")
	}
	if asRoot.UID != os.Geteuid() {
		t.Errorf("would hand to %d, want the directory's own owner %d", asRoot.UID, os.Geteuid())
	}

	// The same directory seen by its owner: nothing to do.
	ours, err := ownerOf(daemons, os.Geteuid())
	if err != nil {
		t.Fatalf("ownerOf(%s, its owner): %v", daemons, err)
	}
	if ours != nil {
		t.Errorf("a directory the caller owns was marked for handing over: %+v", ours)
	}

	// Somebody else's, seen by somebody who is not root: nothing can be done, and
	// the permission error on the first read is the right thing to meet.
	powerless, err := ownerOf(daemons, os.Geteuid()+1)
	if err != nil {
		t.Fatalf("ownerOf(%s, a stranger): %v", daemons, err)
	}
	if powerless != nil {
		t.Errorf("a non-root caller offered to chown: %+v", powerless)
	}

	// And a machine where nothing was packaged: no daemon user, nobody else.
	absent, err := ownerOf(filepath.Join(t.TempDir(), "not-there"), 0)
	if err != nil {
		t.Fatalf("ownerOf(absent): %v", err)
	}
	if absent != nil {
		t.Errorf("a directory that does not exist was marked for handing over: %+v", absent)
	}
}

// The one that matters most, and it needs no root at all.
//
// Under the system unit the daemon's user is the one arbitrary agent programs run
// as, so everything under its home is a path somebody else controls. `MkdirAll`
// succeeds on a symlink to a directory and `Chown` follows one — so the obvious
// version of this, run as root, chowns whatever that user has pointed the path
// at. `ln -s /etc ~/.distributed` and wait for the operator to enrol.
func TestASymlinkWhereTheIdentityGoesIsRefused(t *testing.T) {
	home := t.TempDir()
	elsewhere := t.TempDir()

	// What an agent running as the daemon's user could arrange.
	trap := filepath.Join(home, ".distributed")
	if err := os.Symlink(elsewhere, trap); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	before, err := os.Lstat(elsewhere)
	if err != nil {
		t.Fatalf("stat %s: %v", elsewhere, err)
	}

	host := setup.Host{Root: filepath.Dir(home), Home: home, GOOS: "linux"}
	_, err = prepare(trap, host, setup.User)
	if err == nil {
		t.Fatal("prepare followed a symbolic link out of the daemon's directory")
	}
	if !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("error = %v, want it to say what it found", err)
	}

	// And the thing it pointed at is untouched.
	after, err := os.Lstat(elsewhere)
	if err != nil {
		t.Fatalf("stat %s: %v", elsewhere, err)
	}
	if after.Mode() != before.Mode() {
		t.Errorf("%s changed from %v to %v", elsewhere, before.Mode(), after.Mode())
	}
}

// The directory a node's identity lives in is 0700 and made by this command, not
// left to whatever happens to create it first: the daemon writes its state there
// too, and nobody else on the machine has business reading a credential.
func TestTheCredentialDirectoryIsMadeForTheDaemonAlone(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".distributed")

	host := setup.Host{Root: filepath.Dir(home), Home: home, GOOS: "linux"}
	if _, err := prepare(dir, host, setup.User); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	// Nothing to hand over here — the home is already ours — so prepare leaves
	// the directory to the save below, which is the ordinary path. What must hold
	// is that whoever makes it makes it 0700.
	if err := hublink.SaveCredentials(filepath.Join(dir, "credentials.json"),
		hublink.Credentials{Hub: "ws://x/enroll", NodeID: "nod_x", Credential: "ndc_x"}); err != nil {
		t.Fatalf("save: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("%s is %v, want 0700", dir, got)
	}
}

// And when there is somebody to hand to, the credential is written with them as
// its owner rather than chowned into place afterwards — on the open descriptor,
// before the rename, where no path can be substituted for it.
//
// Asserted with this process's own ids, which is what a non-root suite can ask
// for; that the right ids are chosen is the test above, and that the syscall
// works as root was checked against a real `distributed` user in a container.
func TestTheCredentialIsWrittenAsItsOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "credentials.json")

	own := &hublink.Ownership{UID: os.Geteuid(), GID: os.Getegid()}
	if err := hublink.SaveCredentialsFor(path,
		hublink.Credentials{Hub: "ws://x/enroll", NodeID: "nod_x", Credential: "ndc_x"},
		own); err != nil {
		t.Fatalf("SaveCredentialsFor: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("this filesystem does not report an owner")
	}
	if int(stat.Uid) != own.UID || int(stat.Gid) != own.GID {
		t.Errorf("owned by %d:%d, want %d:%d", stat.Uid, stat.Gid, own.UID, own.GID)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("mode = %v, want 0600", got)
	}
}

// An ownership the caller cannot grant has to fail loudly rather than leave a
// credential the daemon cannot read.
func TestACredentialThatCannotBeHandedOverIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Fatal("this must not run as root: root can hand anything to anybody")
	}

	path := filepath.Join(t.TempDir(), "credentials.json")

	// Some other user. Nobody but root may give a file away.
	err := hublink.SaveCredentialsFor(path,
		hublink.Credentials{Hub: "ws://x/enroll", NodeID: "nod_x", Credential: "ndc_x"},
		&hublink.Ownership{UID: os.Geteuid() + 1, GID: os.Getegid()})
	if err == nil {
		t.Fatal("SaveCredentialsFor claimed to hand a file to another user")
	}
	if !strings.Contains(err.Error(), "the user the daemon runs as") {
		t.Errorf("error = %v, want it to say what it could not do", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a credential was left behind that the daemon could not read")
	}
}

// The hub records a node's description afresh on every connection, so what
// `enroll` says about this machine has to be what the daemon would say. It was
// not: with no --name it sent the hostname, and a machine whose environment file
// names it something else was renamed in the operator's fleet — put back by the
// daemon on the restart, and left renamed under --no-restart.
//
// The VM suite is what found this, because it is the only place a node has a
// name, a hostname and an environment file that disagree.
func TestEnrollingDescribesTheMachineAsTheDaemonWould(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	envPath, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{
		"DISTRIBUTED_NAME":        "the-machine-under-test",
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:   hub.enrollURL(),
		token: hub.issue(t),
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	records, err := hub.store.ListNodes(t.Context())
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("the hub has %d nodes, want 1", len(records))
	}

	if records[0].Name != "the-machine-under-test" {
		t.Errorf("name = %q, want the one the daemon is configured with", records[0].Name)
	}
	if records[0].ProjectDir != "/srv/work" {
		t.Errorf("projectDir = %q, want the configured one", records[0].ProjectDir)
	}
}

// And a flag still wins over the file, since that is the point of passing one.
func TestANameOnTheCommandLineWinsOverTheConfiguredOne(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	envPath, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{
		"DISTRIBUTED_NAME": "the-old-name",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:        hub.enrollURL(),
		token:      hub.issue(t),
		name:       "renamed",
		projectDir: "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	records, err := hub.store.ListNodes(t.Context())
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if records[0].Name != "renamed" {
		t.Errorf("name = %q, want the one on the command line", records[0].Name)
	}
	if m.env(t)["DISTRIBUTED_NAME"] != "renamed" {
		t.Errorf("the new name was not written down: %v", m.env(t))
	}
}

// Two daemons running at once is the one case scope selection will not guess at,
// and `enroll` has to stop before it opens a socket rather than after — a token
// spent on a machine it then refuses to configure is a token gone.
func TestEnrollingRefusesAMachineRunningBothDaemons(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)
	m.scope = "both"

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{
		hub:   hub.enrollURL(),
		token: hub.issue(t),
	}, m.host, nil, &out, &out, strings.NewReader(""))
	if !errors.Is(err, setup.ErrAmbiguous) {
		t.Fatalf("runEnroll = %v, want ErrAmbiguous", err)
	}

	if got := hub.nodeCount(t); got != 0 {
		t.Errorf("the hub gained %d nodes from a run that refused", got)
	}
	if changed := m.changes(); len(changed) != 0 {
		t.Errorf("did %v, want nothing", changed)
	}
}

// What a node can do is a fact about the daemon's environment, not about the
// shell that ran this command.
//
// `harness.Installed` and `Checkout.Possible` are both `exec.LookPath`, so
// without care they answer for whoever typed the command — under `sudo`, root's
// PATH, while the daemon runs as another user under systemd's with `ProtectHome`
// between it and every harness installed under a home directory. The hub
// re-records the description on every connection, so getting this wrong offers
// the operator a spawn that fails, and does so permanently under --no-restart.
func TestWhatTheMachineCanDoIsAskedOfTheDaemonsEnvironment(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	// A PATH with one harness on it and a checkout command that is there, both
	// belonging to the daemon rather than to this test's own environment.
	daemonPath := t.TempDir()
	for _, program := range []string{"claude", "gh"} {
		if err := os.WriteFile(filepath.Join(daemonPath, program),
			[]byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatalf("write %s: %v", program, err)
		}
	}

	envPath, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatalf("EnvPath: %v", err)
	}
	if err := setup.MergeEnv(envPath, map[string]string{
		"PATH":                    daemonPath,
		"DISTRIBUTED_PROJECT_DIR": "/srv/work",
	}); err != nil {
		t.Fatalf("MergeEnv: %v", err)
	}

	// And nothing on this command's own PATH, so anything reported has to have
	// come from the daemon's.
	t.Setenv("PATH", t.TempDir())

	var out bytes.Buffer
	if err := runEnroll(t.Context(), enrollOptions{
		hub:   hub.enrollURL(),
		token: hub.issue(t),
	}, m.host, nil, &out, &out, strings.NewReader("")); err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}

	records, err := hub.store.ListNodes(t.Context())
	if err != nil {
		t.Fatalf("list nodes: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("the hub has %d nodes, want 1", len(records))
	}

	// `gh` is on the daemon's PATH and the checkout command defaults to using it,
	// so this machine can fetch a repository. It reported false from everywhere
	// before, because the Checkout was built with no argv at all.
	if !records[0].CanCheckout {
		t.Error("canCheckout is false, but the daemon has gh and a checkout command")
	}

	// And this command's own PATH is put back, since it is a process that goes on
	// to do other things.
	if os.Getenv("PATH") == daemonPath {
		t.Error("the daemon's PATH was left behind in this process")
	}
}

// A node.env that names the hub on this machine does not stop enrol from
// asking it: with no --hub, no token and no credential to present, the hubd
// answering on loopback is asked for a token when it is the hub the file names,
// compared without the case of the scheme or a trailing slash.
func TestEnrollingWithAHubInNodeEnvStillAsksTheHubOnThisMachine(t *testing.T) {
	hub := newRealHub(t, "")
	m := newTestMachine(t)

	path, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_HUB": strings.ToUpper("ws://") + strings.TrimPrefix(enrollURL(hub.base), "ws://") + "/"}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{hub.base}, &out, &out, strings.NewReader(hubPassword+"\n"))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}
	if m.credentials(t).Credential == "" {
		t.Fatalf("nothing was enrolled:\n%s", out.String())
	}
	if got := hub.nodeCount(t); got != 1 {
		t.Errorf("the hub has %d nodes, want 1", got)
	}
}

// A hub that announces a public URL is still the hub on this machine when
// node.env names the loopback enroll URL it was found at, which is what the
// refusal tells the operator to pass as --hub.
func TestEnrollingWithTheLoopbackURLOfAPublicHubInNodeEnvAsksTheHubOnThisMachine(t *testing.T) {
	hub := newRealHub(t, "https://hub.example")
	m := newTestMachine(t)

	path, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_HUB": enrollURL(hub.base)}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{hub.base}, &out, &out, strings.NewReader(hubPassword+"\n"))
	// The announced public address is not reachable from the test, so the dial
	// after the token fails; getting a token is what shows the hub was accepted.
	if err != nil && strings.Contains(err.Error(), "a different hub answers") {
		t.Fatalf("runEnroll refused the hub on this machine: %v", err)
	}
	if !strings.Contains(out.String(), "issued this machine an enrollment token") {
		t.Fatalf("the hub on this machine was not asked for a token (err %v):\n%s", err, out.String())
	}
}

func TestSameHubIgnoresDefaultPortsOnly(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{"wss://h:443/enroll", "wss://h/enroll", true},
		{"ws://h:80/enroll", "ws://H/enroll/", true},
		{"wss://h:80/enroll", "wss://h/enroll", false},
		{"ws://h:443/enroll", "ws://h/enroll", false},
		{"wss://h:8443/enroll", "wss://h/enroll", false},
		{"wss://u@h/enroll", "wss://h/enroll", false},
		{"wss://h/enroll?x=1", "wss://h/enroll", false},
		{"ws://h/enroll", "wss://h/enroll", false},
		{"wss://h/enroll/more", "wss://h/enroll", false},
		{"ws://localhost:80/enroll", "ws://127.0.0.1/enroll", false},
	} {
		if got := sameHub(tc.a, tc.b); got != tc.same {
			t.Errorf("sameHub(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.same)
		}
	}
}

// A node.env that names a different hub is not re-pointed at whatever hubd
// answers on loopback: enrol refuses, naming both hubs and both ways on.
func TestEnrollingWithADifferentHubInNodeEnvRefusesTheHubOnThisMachine(t *testing.T) {
	local := newRealHub(t, "")
	m := newTestMachine(t)

	path, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	const remote = "wss://elsewhere.example/enroll"
	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_HUB": remote}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = runEnroll(t.Context(), enrollOptions{credentials: m.credentialPath(), projectDir: "/srv/work"},
		m.host, []string{local.base}, &out, &out, strings.NewReader(hubPassword+"\n"))
	if err == nil {
		t.Fatalf("runEnroll enrolled with the hub on this machine:\n%s", out.String())
	}
	for _, want := range []string{remote, "--hub " + enrollURL(local.base), "--enroll-token"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
	if got := local.nodeCount(t); got != 0 {
		t.Errorf("the hub on this machine has %d nodes, want 0", got)
	}
	configured, err := setup.ReadEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	if configured["DISTRIBUTED_HUB"] != remote {
		t.Errorf("node.env names %q after the refusal, want %q", configured["DISTRIBUTED_HUB"], remote)
	}
}

// The way on the refusal names: an explicit --hub with the loopback enroll URL
// of the hub on this machine asks that hub for a token with the password, and
// enrols with it, whatever node.env remembers.
func TestEnrollingWithAnExplicitLoopbackHubAsksItForAToken(t *testing.T) {
	local := newRealHub(t, "")
	m := newTestMachine(t)

	path, err := m.host.EnvPath(setup.Node, setup.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := setup.MergeEnv(path, map[string]string{"DISTRIBUTED_HUB": "wss://elsewhere.example/enroll"}); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	err = runEnroll(t.Context(), enrollOptions{
		hub: enrollURL(local.base), credentials: m.credentialPath(), projectDir: "/srv/work",
	}, m.host, nil, &out, &out, strings.NewReader(hubPassword+"\n"))
	if err != nil {
		t.Fatalf("runEnroll: %v\n%s", err, out.String())
	}
	if got := local.nodeCount(t); got != 1 {
		t.Errorf("the hub on this machine has %d nodes, want 1", got)
	}
	if got := m.credentials(t).Hub; got != enrollURL(local.base) {
		t.Errorf("the credential names hub %q, want %q", got, enrollURL(local.base))
	}
}

// An explicit --hub keeps its meaning: it is used, and no hub on this machine
// is asked in its place.
func TestEnrollingWithAnExplicitHubDoesNotAskTheHubOnThisMachine(t *testing.T) {
	local := newRealHub(t, "")
	m := newTestMachine(t)

	var out bytes.Buffer
	err := runEnroll(t.Context(), enrollOptions{
		hub: "wss://elsewhere.example/enroll", credentials: m.credentialPath(), projectDir: "/srv/work",
	}, m.host, []string{local.base}, &out, &out, strings.NewReader(hubPassword+"\n"))
	if err == nil || !strings.Contains(err.Error(), "nothing to present") {
		t.Fatalf("runEnroll = %v, want the refusal to enrol with a hub somewhere else", err)
	}
	if got := local.nodeCount(t); got != 0 {
		t.Errorf("the hub on this machine has %d nodes, want 0", got)
	}
}
