package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	dnode "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node/nodetest"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type dispatcherAcceptanceNode struct {
	t        *testing.T
	project  store.Project
	kind     lifecycle.Kind
	handler  http.Handler
	accepted atomic.Int32
}

func (n *dispatcherAcceptanceNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/topic-lifecycle" {
		n.t.Errorf("non-boot delivery requested external state: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var command protocol.LifecycleCommand
	body, err := io.ReadAll(r.Body)
	if err != nil {
		n.t.Error(err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := json.Unmarshal(body, &command); err != nil {
		n.t.Error(err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !reflect.DeepEqual(command.Project, n.project.Descriptor) || command.Repo != n.project.Namespace || command.Source != nil || command.EffectiveSandboxConfig != nil || command.Kind != protocol.OperationKind(n.kind) {
		n.t.Errorf("dispatcher changed non-boot authority: %+v", command)
		http.Error(w, "unexpected dispatcher command", http.StatusBadRequest)
		return
	}
	forwarded := r.Clone(r.Context())
	forwarded.Body = io.NopCloser(bytes.NewReader(body))
	// The production HTTP handler calls Node.AcceptLifecycleCommand and writes
	// its typed acceptance receipt. The dispatcher must validate that receipt.
	n.handler.ServeHTTP(w, forwarded)
	n.accepted.Add(1)
}

func TestDispatcherNonBootCommandsPassRealNodeAcceptanceWithoutRepositorySource(t *testing.T) {
	for _, provider := range []projectidentity.Provider{projectidentity.GitLab, projectidentity.GitHub} {
		for _, kind := range []lifecycle.Kind{lifecycle.KindRearmRelay, lifecycle.KindSuspend, lifecycle.KindActivate, lifecycle.KindForceStop, lifecycle.KindDeleteDockerData} {
			t.Run(string(provider)+"/"+string(kind), func(t *testing.T) {
				t.Parallel()
				a := catalogAPI(t)
				const topicID = "tpc_0123456789abcdef"
				const nodeID = "nod_acceptance"
				dir := t.TempDir()
				upstream := int64(7)
				instance := "https://gitlab.example/deploy"
				if provider == projectidentity.GitHub {
					instance = GithubWeb
				}
				project, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: provider, Instance: instance, Namespace: "group/project", UpstreamID: &upstream})
				if err != nil {
					t.Fatal(err)
				}
				created, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: topicID, NodeID: nodeID, ProjectID: project.ProjectID, Dir: dir}, "op_prepare", store.ExecutionProfile{})
				if err != nil {
					t.Fatal(err)
				}
				// The running boot has relay authority. Non-boot delivery must not
				// consult provider credentials, clone URLs or checkout configuration.
				_, err = a.Store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: project.Descriptor, TopicID: topicID, OperationID: created.Op.ID, Generation: created.Generation, Kind: protocol.OperationPrepare, Dir: dir, Repo: project.Namespace, Relay: &protocol.RelayAuthority{Scheme: "http", Authority: "relay.example:31000"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}}, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000}})
				if err != nil {
					t.Fatal(err)
				}
				ready, err := a.Store.ApplyLifecycleProgress(t.Context(), topicID, lifecycle.Progress{OperationID: created.Op.ID, Generation: created.Generation, Daemon: "ins_boot", Seq: 1, Status: lifecycle.StatusSucceeded}, "ins_boot")
				if err != nil {
					t.Fatal(err)
				}
				pending, err := a.Store.IntendLifecycle(t.Context(), topicID, kind, "op_nonboot", ready.Revision)
				if err != nil {
					t.Fatal(err)
				}
				executor, err := dnode.New(dnode.Config{ID: nodeID, Endpoint: "http://127.0.0.1:1", Cols: 80, Rows: 24})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := executor.Close(); err != nil {
						t.Error(err)
					}
				})
				// A node accepts lifecycle commands only with a sandbox manager.
				if err := nodetest.Use(t.Context(), executor, nodetest.ReadySandbox{}); err != nil {
					t.Fatal(err)
				}
				custody := &dnode.AcceptanceStore{Dir: t.TempDir()}
				executor.UseLifecycleCustody(custody, nil)
				if err := custody.Accept(topicID, dnode.Acceptance{OperationID: created.Op.ID, Kind: string(protocol.OperationPrepare), Generation: created.Generation, Revision: created.Revision, Daemon: executor.InstanceID()}); err != nil {
					t.Fatal(err)
				}
				if err := custody.Complete(topicID, dnode.LastApplied{OperationID: created.Op.ID, Generation: created.Generation, Revision: created.Revision, Outcome: string(protocol.OperationSucceeded)}); err != nil {
					t.Fatal(err)
				}
				const token = "node_acceptance_fixture"
				machine := &dispatcherAcceptanceNode{t: t, project: project, kind: kind, handler: (&httpapi.Server{Node: executor, Token: token}).Handler()}
				server := httptest.NewServer(machine)
				t.Cleanup(server.Close)
				a.Nodes = &captureFleet{node: nodes.Connected{Record: store.Node{ID: nodeID}, InstanceID: executor.InstanceID(), BaseURL: server.URL, Token: token}, connected: true}
				operation := store.PendingOperation{NodeID: nodeID, TopicID: topicID, OperationID: pending.Op.ID, Generation: pending.Generation, Kind: kind}
				command, err := a.lifecycleCommand(t.Context(), operation)
				if err != nil {
					t.Fatal(err)
				}
				// Prepare idempotent delivery outside the HTTP deadline without executing guest operations.
				if err := custody.Accept(command.TopicID, dnode.Acceptance{OperationID: command.OperationID, Kind: string(command.Kind), Generation: command.Generation, Revision: command.Revision, Daemon: executor.InstanceID(), Source: command.Source, SandboxStorage: command.SandboxStorage, ProfileHash: command.ProfileHash, Cleanup: command.Cleanup}); err != nil {
					t.Fatal(err)
				}
				if err := custody.Run(command.TopicID, command.OperationID); err != nil {
					t.Fatal(err)
				}
				// Fixture precondition: timed delivery must find the real non-boot command already running.
				before, found, err := custody.Read(topicID)
				if err != nil || !found || before.Current == nil || before.Current.OperationID != command.OperationID || before.Current.Kind != string(command.Kind) || before.Current.Generation != command.Generation || before.Current.Revision != command.Revision || before.Current.Daemon != executor.InstanceID() || before.Current.Status != dnode.AcceptanceRunning || before.Current.Source != nil || before.LastApplied == nil || before.LastApplied.OperationID != created.Op.ID || before.LastApplied.Generation != created.Generation || before.LastApplied.Outcome != string(protocol.OperationSucceeded) {
					t.Fatalf("non-boot running custody must be prepared before delivery: found=%t error=%v", found, err)
				}
				if outcome := a.deliverOneLifecycle(t.Context(), operation); outcome != lifecycleDeliveryAccepted {
					t.Fatalf("dispatcher did not receive real node acceptance: %v", outcome)
				}
				if machine.accepted.Load() != 1 {
					t.Fatalf("accepted %d commands, want one real node delivery", machine.accepted.Load())
				}
				record, found, err := custody.Read(topicID)
				if err != nil || !found || record.Current == nil || record.Current.OperationID != pending.Op.ID || record.Current.Kind != string(kind) || record.Current.Status != dnode.AcceptanceRunning || record.Current.Source != nil {
					t.Fatalf("node lost non-boot custody: %+v %v", record, err)
				}
				remaining, err := a.Store.PendingLifecycleDeliveries(t.Context())
				if err != nil || len(remaining) != 0 {
					t.Fatalf("hub retained acknowledged delivery: %+v %v", remaining, err)
				}
			})
		}
	}
}

// captureFleet is one node, connected while connected is set.
type captureFleet struct {
	mu        sync.Mutex
	node      nodes.Connected
	connected bool
}

func (f *captureFleet) Get(id string) (nodes.Connected, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.node, f.connected && id == f.node.Record.ID
}

func (f *captureFleet) List() []nodes.Connected                   { return nil }
func (f *captureFleet) Disconnect(string)                         {}
func (f *captureFleet) DisconnectConnection(nodes.Connected) bool { return false }

func (f *captureFleet) WithConnection(ctx context.Context, node nodes.Connected, apply func(context.Context) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.connected || node.InstanceID != f.node.InstanceID || node.BaseURL != f.node.BaseURL {
		return false, nil
	}
	return true, apply(ctx)
}
