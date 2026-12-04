package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type failingRunStore struct {
	*node.AcceptanceStore
	err error
}

func (s *failingRunStore) Run(string, string) error { return s.err }

type watchedCheckout struct {
	called chan struct{}
}

func (c *watchedCheckout) EnsureAt(context.Context, protocol.ProjectDescriptor, *protocol.RepositorySource, string) (string, bool, error) {
	c.called <- struct{}{}
	return "", false, errors.New("checkout should not be reached")
}

func lifecycleAPI(t *testing.T, checkout *projects.Checkout) (*httptest.Server, *node.AcceptanceStore) {
	t.Helper()

	// Allocate the store before the node registers its Close cleanup, so Close
	// drains lifecycle work before testing removes the directory beneath it.
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	api := nodeAPI(t, checkout)
	useReadySandbox(t, api.Node)
	api.Node.UseLifecycleCustody(store, nil)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	return server, store
}

// useReadySandbox gives the node a sandbox manager whose every topic has a
// running VM: a node without one refuses every lifecycle command.
func useReadySandbox(t *testing.T, n *node.Node) {
	t.Helper()

	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	n.UseSandbox(readySandbox{Files: &recordingFiles{}}, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Project: commandProject, Source: commandSource, Repo: commandProject.Namespace, Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	useSandboxOAuth(t, n)
}

// commandProject is the project every fixture command prepares.
var commandProject = protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/payments-api"}

// commandSource is the public repository metadata of commandProject.
var commandSource = &protocol.RepositorySource{SSHCloneURL: "git@github.com:acme/payments-api.git", HTTPSCloneURL: "https://github.com/acme/payments-api.git"}

// commandConfig is the project configuration every fixture command carries,
// the same bytes checkoutOf writes for "# sandboxed".
const commandConfig = "# sandboxed\n"

func command(dir, opID string, kind protocol.OperationKind) protocol.LifecycleCommand {
	hash, err := sandbox.RuntimeConfigHash([]byte(commandConfig))
	if err != nil {
		panic(err)
	}
	return protocol.LifecycleCommand{
		EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte(commandConfig), RuntimeConfigHash: hash},
		TopicID:                "tpc_1", OperationID: opID, Kind: kind, Generation: 1,
		Project:     commandProject,
		Profile:     protocol.ExecutionProfile{Image: "ghcr.io/acme/dev:1", Harnesses: []protocol.Harness{protocol.HarnessClaudeCode}},
		Repo:        "acme/payments-api",
		Dir:         dir,
		ProfileHash: "abc",
		ImageTag:    "2.1.0",
	}
}

// The command is durably held before the 202 goes out, with the exact
// identities a sandboxed operation intends to create, and redelivery answers
// the same 202 without rewinding anything.
func TestALifecycleCommandIsHeldDurablyAndRedeliveryIsIdempotent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := checkoutOf(t, root, "payments-api", commandConfig)
	server, store := lifecycleAPI(t, &projects.Checkout{Dir: root})
	prepare := command(dir, "opn_1", protocol.OperationPrepare)
	answer := do(t, server, http.MethodPost, "/topic-lifecycle", prepare)
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusAccepted {
		var problem protocol.ErrorResponse
		if err := json.NewDecoder(answer.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("status = %d, want 202: %s", answer.StatusCode, problem.Error)
	}
	var accepted protocol.LifecycleCommandAccepted
	if err := json.NewDecoder(answer.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if accepted.TopicID != "tpc_1" || accepted.OperationID != "opn_1" {
		t.Fatalf("accepted = %+v", accepted)
	}

	var record node.TopicAcceptance
	deadline := time.Now().Add(5 * time.Second)
	for {
		var found bool
		var err error
		record, found, err = store.Read("tpc_1")
		if err != nil || !found {
			t.Fatalf("record: %+v found %v err %v", record, found, err)
		}
		if record.LastApplied != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("command did not finish: %+v", record)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if record.Current != nil || record.LastApplied.OperationID != "opn_1" ||
		record.LastApplied.Outcome != "succeeded" {
		t.Fatalf("applied = %+v (%+v)", record, record.LastApplied)
	}

	again := do(t, server, http.MethodPost, "/topic-lifecycle", prepare)
	defer func() { _ = again.Body.Close() }()
	if again.StatusCode != http.StatusAccepted {
		t.Fatalf("redelivery status = %d, want 202", again.StatusCode)
	}
	updated, _, err := store.Read("tpc_1")
	if err != nil || updated.Current != nil || updated.LastApplied == nil {
		t.Fatalf("redelivery rewound the record: %+v err %v", updated, err)
	}
}

// Execution is serialized per topic: a second command is refused while the
// accepted command is running; another topic's command is still accepted.
func TestACommandAgainstRunningCustodyIsRefused(t *testing.T) {
	t.Parallel()

	// Built by hand rather than through lifecycleAPI: the fixture's running
	// command has to belong to this daemon instance, or the store would rightly
	// treat it as a dead instance's leftover and supersede it.
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	api := nodeAPI(t, nil)
	useReadySandbox(t, api.Node)
	api.Node.UseLifecycleCustody(store, nil)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	dir := t.TempDir()
	if err := store.Accept("tpc_1", node.Acceptance{
		OperationID: "opn_2", Kind: string(protocol.OperationRestart), Daemon: api.Node.InstanceID(),
	}); err != nil {
		t.Fatalf("accept fixture command: %v", err)
	}
	if err := store.Run("tpc_1", "opn_2"); err != nil {
		t.Fatalf("advance to running: %v", err)
	}
	third := do(t, server, http.MethodPost, "/topic-lifecycle", command(dir, "opn_3", protocol.OperationRecreate))
	defer func() { _ = third.Body.Close() }()
	if third.StatusCode != http.StatusConflict {
		var problem protocol.ErrorResponse
		if err := json.NewDecoder(third.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("command against running custody status = %d, want 409: %s", third.StatusCode, problem.Error)
	}

	other := command(dir, "opn_9", protocol.OperationRestart)
	other.TopicID = "tpc_other"
	answer := do(t, server, http.MethodPost, "/topic-lifecycle", other)
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusAccepted {
		t.Fatalf("another topic's command status = %d, want 202", answer.StatusCode)
	}
}

func TestRunPersistenceFailureIsRefusedBeforeExecution(t *testing.T) {
	t.Parallel()

	store := &failingRunStore{
		AcceptanceStore: &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")},
		err:             errors.New("injected running persistence failure"),
	}
	checkout := &watchedCheckout{called: make(chan struct{}, 1)}
	api := nodeAPI(t, nil)
	useReadySandbox(t, api.Node)
	api.Node.UseProjects(checkout)
	api.Node.UseLifecycleCustody(store, nil)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	answer := do(t, server, http.MethodPost, "/topic-lifecycle",
		command(t.TempDir(), "opn_failed_run", protocol.OperationPrepare))
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 rather than 202", answer.StatusCode)
	}
	var problem protocol.ErrorResponse
	if err := json.NewDecoder(answer.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(problem.Error, store.err.Error()) {
		t.Fatalf("request did not reach the injected persistence failure: %s", problem.Error)
	}
	record, found, err := store.Read("tpc_1")
	if err != nil || !found || record.Current == nil || record.Current.Status != node.AcceptanceAccepted {
		t.Fatalf("accepted residue = %+v, found %v, error %v", record, found, err)
	}
	select {
	case <-checkout.called:
		t.Fatal("failed Run reached the project checkout")
	default:
	}
}

func TestAMalformedLifecycleCommandIsRefused(t *testing.T) {
	t.Parallel()

	server, _ := lifecycleAPI(t, nil)

	bad := command(t.TempDir(), "opn_1", protocol.OperationKind("upgrade"))
	answer := do(t, server, http.MethodPost, "/topic-lifecycle", bad)
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown kind status = %d, want 400", answer.StatusCode)
	}

	unnamed := command(t.TempDir(), "", protocol.OperationPrepare)
	second := do(t, server, http.MethodPost, "/topic-lifecycle", unnamed)
	defer func() { _ = second.Body.Close() }()
	if second.StatusCode != http.StatusBadRequest {
		t.Fatalf("unnamed operation status = %d, want 400", second.StatusCode)
	}
}

// The inventory route answers the hub's query from the node's custody, over
// real HTTP on the hub-token mux.
func TestTheInventoryRouteAnswersTheHubsQuery(t *testing.T) {
	t.Parallel()

	server, store := lifecycleAPI(t, nil)
	if err := store.Accept("tpc_1", node.Acceptance{
		OperationID: "opn_dead", Kind: "prepare", Generation: 2, Daemon: "ins_gone",
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	answer := do(t, server, http.MethodPost, "/topic-lifecycle-inventory", protocol.LifecycleQuery{
		Topics: []protocol.LifecycleTopicQuery{{TopicID: "tpc_1"}},
	})
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", answer.StatusCode)
	}
	var inventory protocol.LifecycleInventory
	if err := json.NewDecoder(answer.Body).Decode(&inventory); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(inventory.Reports) != 1 || inventory.Reports[0].OperationID != "opn_dead" ||
		inventory.Reports[0].Outcome != protocol.OperationFailed ||
		inventory.Reports[0].Failure == nil || inventory.Reports[0].Failure.Code != "process_lost" {
		t.Fatalf("inventory = %+v", inventory.Reports)
	}
}

// A command that arrives while the node stops its sandboxes to exit gets no
// answer at all: any status is a refusal the hub fails the operation over,
// while a dropped request is a delivery it repeats once the node is back.
func TestALifecycleCommandIsDroppedWhileTheNodeStopsItsSandboxes(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	dir := checkoutOf(t, root, "payments-api", commandConfig)
	store := &node.AcceptanceStore{Dir: filepath.Join(t.TempDir(), "lifecycle")}
	api := nodeAPI(t, &projects.Checkout{Dir: root})
	useReadySandbox(t, api.Node)
	api.Node.UseLifecycleCustody(store, nil)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)
	raw, err := json.Marshal(command(dir, "opn_late", protocol.OperationPrepare))
	if err != nil {
		t.Fatal(err)
	}
	api.Node.StopSandboxes(t.Context())
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/topic-lifecycle", strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testToken)
	if resp, err := server.Client().Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("the command was answered with %d, want no answer", resp.StatusCode)
	}
	if record, found, err := store.Read("tpc_1"); err != nil || found {
		t.Fatalf("the command was taken into custody: %+v, %v", record, err)
	}
}
