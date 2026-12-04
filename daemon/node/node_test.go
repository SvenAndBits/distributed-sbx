package node_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/oauthgrant"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"go.yaml.in/yaml/v4"
)

// newNode is a node with the configuration every test node shares, and extra
// entries appended to its environment.
func newNode(t *testing.T, extra ...string) *node.Node {
	t.Helper()

	return nodeWith(t, node.Config{Env: append([]string{"PATH=" + os.Getenv("PATH")}, extra...)})
}

// nodeWith is a node built from a configuration a test cares about, with the
// parts every node needs filled in.
func nodeWith(t *testing.T, cfg node.Config) *node.Node {
	t.Helper()

	cfg.ID = "nod_test"
	cfg.Endpoint = "http://127.0.0.1:7777"
	cfg.Cols, cfg.Rows = 80, 24

	// The test's temp directories are claimed before the node exists, so
	// their removal is registered before the node's Close and — cleanups
	// running last-in first-out — happens after it. Close waits for the
	// preparations still running; a preparation finishing its output file
	// into a directory that was already being removed failed a cleanup, once
	// in twenty runs.
	_ = t.TempDir()

	n, err := node.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = n.Close() })
	n.UseSandboxDiagnostics(loggingAt(protocol.SandboxLogOff))
	// The OAuth wiring every sandbox-capable node has. distributed-node builds
	// the sentinel, grant and mint stores and opens the broker socket whenever
	// it has a sandbox manager at all, so "can sandbox, cannot broker" is a
	// shape production never takes — and since a topic composes the logins its
	// harnesses sign in through, every sandboxed preparation now needs it,
	// not only one that selected a service by hand. A test that wants its own
	// stores calls UseSandboxOAuth again and replaces these.
	stateDir := t.TempDir()
	sentinels, err := oauthgrant.NewSentinelStore(stateDir)
	if err != nil {
		t.Fatalf("sentinel store: %v", err)
	}
	n.UseSandboxOAuth(sentinels, filepath.Join(stateDir, "oauth.sock"), opencodeGrantStore(t, "{}"), mintStoreAt(t, stateDir))

	return n
}

func loggingAt(level protocol.SandboxLogLevel) node.SandboxDiagnostics {
	return diagnosticsAt(protocol.SandboxDiagnostics{LogLevel: level})
}

func diagnosticsAt(diagnostics protocol.SandboxDiagnostics) node.SandboxDiagnostics {
	return func(context.Context) (protocol.SandboxDiagnostics, error) { return diagnostics, nil }
}

// The default image a fixture topic is pinned to, and the reference
// the node composes from it. Every sandboxed lifecycle command carries a
// version — the hub pins one at creation — and a preparation that boots the
// default image refuses without it.
const (
	testImageTag     = "2.1.0"
	testDefaultImage = protocol.SandboxImageRepository + ":" + testImageTag
)

func prepareSandboxLifecycle(t *testing.T, n *node.Node, topic, checkout string, catalogs ...*sandbox.Catalog) {
	t.Helper()

	var serviceCatalog *sandbox.Catalog
	if len(catalogs) == 0 {
		serviceCatalog = catalog(t)
	} else {
		serviceCatalog = catalogs[0]
	}
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	n.UseLifecycleCustody(store, nil)
	if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{
		TopicID: topic, OperationID: "opn_" + topic, Kind: protocol.OperationPrepare,
		Generation: 1, ImageTag: testImageTag,
		Project: testProject("acme/widgets"), Repo: "acme/widgets", Dir: checkout, ProfileHash: "test-profile",
		EffectiveSandboxConfig: testSandboxStampWithCatalog(t, checkout, serviceCatalog),
	}); err != nil {
		t.Fatalf("prepare sandbox: %v", err)
	}
	awaitPrep(t, n, topic, "ready")
	awaitCustodySettled(t, store, topic)
}

func testSandboxStamp(t *testing.T, checkout string) *protocol.EffectiveSandboxConfig {
	t.Helper()
	return testSandboxStampWithCatalog(t, checkout, catalog(t))
}

func testSandboxStampWithCatalog(t *testing.T, checkout string, serviceCatalog *sandbox.Catalog) *protocol.EffectiveSandboxConfig {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(checkout, ".distributed", "sandbox.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := sandbox.Parse(raw, serviceCatalog)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := sandbox.RuntimeConfigHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	return &protocol.EffectiveSandboxConfig{YAML: canonical, RuntimeConfigHash: hash}
}

func TestInstanceIDLivesForExactlyOneNodeProcess(t *testing.T) {
	first := newNode(t)
	second := newNode(t)
	firstID := first.InstanceID()
	if firstID == "" || firstID != first.InstanceID() {
		t.Fatalf("first instance id is not stable: %q", firstID)
	}
	if firstID == second.InstanceID() {
		t.Fatalf("two daemon instances share %q", firstID)
	}
}

func TestTerminalResultReportsResolvedShellAndPath(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "shell-args")
	shell := filepath.Join(dir, "terminal-shell")
	executableFile(t, shell, `printf '%s\n' "$*" >"$SHELL_MARKER"
exec cat
`)
	n, _, _ := topicTerminalNode(t, "tpc_work", "SHELL_MARKER="+marker)

	result, err := n.OpenTerminal(protocol.TerminalOpenCommand{
		TopicID: "tpc_work",
		Shells: protocol.ShellList{Entries: append([]protocol.ShellEntry{{
			Kind: protocol.ShellCustom, Enabled: true,
			Paths: []string{filepath.Join(dir, "missing"), shell},
			Args:  []string{"--exact", "two words"},
		}}, shellsOf("").Entries[1:]...)},
	})
	if err != nil {
		t.Fatalf("OpenTerminal: %v", err)
	}
	if result.TopicID != "tpc_work" || result.Launch.Shell.Executable != shell ||
		!slices.Equal(result.Launch.Shell.Args, []string{"--exact", "two words"}) {
		t.Errorf("terminal result = %+v", result)
	}
	if result.Launch.Path != os.Getenv("PATH") {
		t.Errorf("terminal PATH = %q, want %q", result.Launch.Path, os.Getenv("PATH"))
	}
	waitForExactFile(t, marker, "--exact two words\n")
}

// TestReportDenials is the node-level boundary of the sandboxed-topics deny
// slice: the sandbox reader has already summed the runtime's deny events per
// destination, and this asserts the node hands that aggregate to the dedicated
// denial hook, attributed to the topic — the sender behind the hook posts it
// on the hub's own control route. Persistence and the panel are a later hub
// slice; this stops at "the aggregate reaches the hook".
func TestReportDenials(t *testing.T) {
	said := make(chan protocol.TopicDenials, 4)

	n := nodeWith(t, node.Config{
		AnnounceDenials: func(denials protocol.TopicDenials) { said <- denials },
	})

	seen := time.Date(2026, 8, 10, 9, 14, 31, 0, time.UTC)
	saturation := &protocol.DenialSaturation{Count: 37, LastSeen: seen}
	n.ReportDenials("tpc_01J0", []protocol.DeniedHost{
		{Peer: "api.example.com", Port: "443", Count: 20, LastSeen: seen},
		{Peer: "8.8.8.8", Port: "53", Count: 2, LastSeen: seen},
	}, saturation)

	var denials protocol.TopicDenials
	select {
	case denials = <-said:
	case <-time.After(5 * time.Second):
		t.Fatal("the denial aggregate never reached the hook")
	}
	if denials.TopicID != "tpc_01J0" {
		t.Errorf("topic = %q, want tpc_01J0", denials.TopicID)
	}

	byPeer := map[string]protocol.DeniedHost{}
	for _, host := range denials.Hosts {
		byPeer[host.Peer] = host
	}
	// The summed count arrives intact — the node passes the aggregate through,
	// it does not recount.
	if byPeer["api.example.com"].Count != 20 || byPeer["8.8.8.8"].Count != 2 {
		t.Errorf("hosts = %+v, want the reader's own sums untouched", denials.Hosts)
	}
	if len(byPeer) != 2 {
		t.Errorf("reported %d destinations, want 2", len(byPeer))
	}
	if denials.Saturation == nil || *denials.Saturation != *saturation {
		t.Errorf("saturation = %+v, want %+v", denials.Saturation, saturation)
	}
}

// executableFile writes a /bin/sh fixture program; testexec.Write says why
// fixtures are not written with os.WriteFile.
func executableFile(t *testing.T, path, body string) {
	t.Helper()

	testexec.Write(t, path, "#!/bin/sh\n"+body)
}

// waitForFile waits for a fixture to write a file — and for there to be
// something in it.
//
// The second half is the whole point. Every fixture here writes with a shell
// redirection, which creates the file before the program that fills it has
// run, so a reader that took the first successful open saw an empty one often
// enough to fail a run outright. Nothing here writes an empty file on purpose,
// so there is no case this waits forever for.
func waitForFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			return string(raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s was not written", path)
	return ""
}

// waitForExactFile waits until the file holds exactly want — the fixture
// writes it in one go, and anything else after the deadline is the failure.
func waitForExactFile(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(path); err == nil {
			got = string(raw)
			if got == want {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s = %q, want %q", path, got, want)
}
