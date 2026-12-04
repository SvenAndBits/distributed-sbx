package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	dnode "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/golden"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Real HTTP, Git, SQLite and node checkout locks cover recovery. No VM is
// needed: an undeclared cache check still takes the exclusive checkout lock.
func TestCheckoutReadReleaseRecoversAfterTerminalAssemblyFailure(t *testing.T) {
	for _, lostGET := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-config", true: "lost-get-response"}[lostGET], func(t *testing.T) {
			checkCheckoutReadRecovery(t, lostGET)
		})
	}
}

// DELETE must fence a superseded request even before that GET reaches the node.
// The barriers order real HTTP requests; SQLite and node checkout locks are real.
func TestCheckoutReadReleaseFencesSupersededLateGET(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "api")
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "https://enterprise.example/acme/api.git"}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".distributed", "sandbox.yaml"), []byte("network: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := dnode.New(dnode.Config{ID: "late-checkout-node", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		n.EndCheckoutRead("recreate")
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	n.UseProjects(&projects.Checkout{Dir: root})
	cache, err := golden.Open(filepath.Join(root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan protocol.DockerCacheReport, 8)
	n.UseDockerCache(cache, nil, func(report protocol.DockerCacheReport) { reports <- report })
	handler := (&httpapi.Server{Node: n, Token: "node-token"}).Handler()
	getPaused, resumeGET := make(chan struct{}), make(chan struct{})
	var resume sync.Once
	resumeRead := func() { resume.Do(func() { close(resumeGET) }) }
	var acquired atomic.Bool
	deleteACK := make(chan int, 4)
	lateResponse := make(chan int, 1)
	a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sourceResponse(t, w, "acme/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("checkoutRead") == "recreate" {
			close(getPaused)
			<-resumeGET
			acquired.Store(true)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			lateResponse <- response.Code
			w.WriteHeader(response.Code)
			if _, err := w.Write(response.Body.Bytes()); err != nil {
				t.Error(err)
			}
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/checkout-reads/recreate" {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			deleteACK <- response.Code
			w.WriteHeader(response.Code)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	// Release the HTTP barrier before fixture servers are closed on failure.
	t.Cleanup(resumeRead)
	node.Token = "node-token"
	fleet.node = node
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: dir}, "prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: "prepare", Generation: state.Generation, Daemon: "d1", Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:ready"}, "d1")
	if err != nil {
		t.Fatal(err)
	}
	recreate, err := a.Store.IntendLifecycle(t.Context(), "topic", lifecycle.KindRecreate, "recreate", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].OperationID != "recreate" {
		t.Fatalf("recreate delivery = %+v %v", pending, err)
	}
	delivery := make(chan lifecycleDelivery, 1)
	go func() { delivery <- a.deliverOneLifecycle(t.Context(), pending[0]) }()
	dockerCacheEvent(t, getPaused)
	if _, err := a.Store.IntendLifecycle(t.Context(), "topic", lifecycle.KindSuspend, "suspend", recreate.Revision); err != nil {
		t.Fatal(err)
	}
	a.releaseAbandonedCheckoutReads(t.Context(), nil)
	if status := dockerCacheEvent(t, deleteACK); status != http.StatusNoContent || acquired.Load() {
		t.Fatalf("DELETE did not acknowledge before node acquisition: status=%d acquired=%v", status, acquired.Load())
	}
	releases, err := a.Store.PendingCheckoutReadReleases(t.Context())
	if err != nil || len(releases) != 0 {
		t.Fatalf("release did not settle: %+v %v", releases, err)
	}
	pending, err = a.Store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 || pending[0].OperationID != "suspend" {
		t.Fatalf("superseded operation remains deliverable: %+v %v", pending, err)
	}
	resumeRead()
	if status := dockerCacheEvent(t, lateResponse); status != http.StatusInternalServerError {
		t.Fatalf("late GET was not refused: %d", status)
	}
	dockerCacheEvent(t, delivery)
	upstream := int64(71)
	descriptor := protocol.ProjectDescriptor{Provider: "github", Instance: a.GithubWeb, Namespace: "acme/api", UpstreamID: &upstream}
	if err := n.CheckDockerCache(protocol.GoldenCheck{Project: descriptor, ProjectID: project.ProjectID, Dir: dir, Action: "check"}); err != nil {
		t.Fatal(err)
	}
	if report := dockerCacheEvent(t, reports); report.State != "current" || report.Failure != "" {
		t.Fatalf("checkout writer did not complete: %+v", report)
	}
	files := make(chan protocol.SandboxFile, 1)
	go func() {
		var file protocol.SandboxFile
		ctx := context.WithValue(t.Context(), checkoutReadKey{}, &checkoutReadRequest{topic: "topic", operation: "later"})
		if err := a.readSourceConfigFile(ctx, node, store.Topic{ID: "topic", ProjectID: project.ProjectID, Dir: dir}, &protocol.RepositorySource{HTTPSCloneURL: "https://enterprise.example/acme/api.git", SSHCloneURL: "git@enterprise.example:acme/api.git"}, nil, &file); err != nil {
			t.Error(err)
		}
		n.EndCheckoutRead("later")
		files <- file
	}()
	if file := dockerCacheEvent(t, files); !file.Present {
		t.Fatal("new checkout read did not progress")
	}
}

func checkCheckoutReadRecovery(t *testing.T, lostGET bool) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "api")
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", "https://enterprise.example/acme/api.git"}} {
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	n, err := dnode.New(dnode.Config{ID: "checkout-node", Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Release the deliberately blocked worker even on an assertion failure.
		n.EndCheckoutRead("prepare")
		n.EndCheckoutRead("later")
		if err := n.Close(); err != nil {
			t.Error(err)
		}
	})
	n.UseProjects(&projects.Checkout{Dir: root})
	cache, err := golden.Open(filepath.Join(root, "golden"))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan protocol.DockerCacheReport, 8)
	n.UseDockerCache(cache, nil, func(report protocol.DockerCacheReport) { reports <- report })
	handler := (&httpapi.Server{Node: n, Token: "node-token"}).Handler()
	var deletes, reads atomic.Int32
	a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sourceResponse(t, w, "acme/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && r.URL.Path == "/checkout-reads/prepare" && deletes.Add(1) == 1 {
			panic(http.ErrAbortHandler) // Drop DELETE before the real node receives it.
		}
		if r.Method == http.MethodGet && reads.Add(1) == 1 {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, r)
			var file protocol.SandboxFile
			if err := json.Unmarshal(response.Body.Bytes(), &file); err != nil || response.Code != http.StatusOK || file.Present {
				t.Errorf("initial real file read = %d %s, error %v", response.Code, response.Body.String(), err)
			}
			if lostGET {
				panic(http.ErrAbortHandler) // The node acquired the read but hubd lost the response.
			}
			w.WriteHeader(response.Code)
			if _, err := w.Write(response.Body.Bytes()); err != nil {
				t.Error(err)
			}
			return
		}
		handler.ServeHTTP(w, r)
	}))
	node.Token = "node-token"
	fleet.node = node
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	if _, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: dir}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v %v", pending, err)
	}
	want := lifecycleDeliveryConfigFailure
	if lostGET {
		want = lifecycleDeliveryUncertain
	}
	if got := a.deliverOneLifecycle(t.Context(), pending[0]); got != want {
		t.Fatalf("missing sandbox config delivery = %v", got)
	}
	if lostGET {
		// A lost GET response retains the original read for redelivery. Neither
		// the immediate path nor a release scan may retire current preparation.
		a.releaseAbandonedCheckoutReads(t.Context(), nil)
		if deletes.Load() != 0 {
			t.Fatal("release scan reclaimed an active preparation")
		}
		if err := n.BeginCheckoutRead("prepare", filepath.Join(root, "other")); err == nil {
			t.Fatal("lost GET response discarded the node's original lease")
		}
		if got := a.deliverOneLifecycle(t.Context(), pending[0]); got != lifecycleDeliveryConfigFailure {
			t.Fatalf("redelivery did not reuse the original lease: %v", got)
		}
	}
	wantReads := int32(1)
	if lostGET {
		wantReads = 2
	}
	if deletes.Load() != 1 || reads.Load() != wantReads {
		t.Fatalf("requests: reads=%d deletes=%d", reads.Load(), deletes.Load())
	}
	// A directory mismatch proves that the actual operation lease still exists.
	if err := n.BeginCheckoutRead("prepare", filepath.Join(root, "other")); err == nil {
		t.Fatal("failed DELETE did not leave the original checkout lease held")
	}
	pending, err = a.Store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 0 {
		t.Fatalf("terminal operation remains deliverable: %+v %v", pending, err)
	}
	releases, err := a.Store.PendingCheckoutReadReleases(t.Context())
	if err != nil || len(releases) != 1 || releases[0].OperationID != "prepare" {
		t.Fatalf("lost durable release: %+v %v", releases, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".distributed", "sandbox.yaml"), []byte("network: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := int64(71)
	descriptor := protocol.ProjectDescriptor{Provider: "github", Instance: a.GithubWeb, Namespace: "acme/api", UpstreamID: &upstream}
	if err := n.CheckDockerCache(protocol.GoldenCheck{Project: descriptor, ProjectID: project.ProjectID, Dir: dir, Action: "check"}); err != nil {
		t.Fatal(err)
	}
	fleet.Disconnect(node.Record.ID)
	a.drain(t.Context(), nil)
	if deletes.Load() != 1 {
		t.Fatal("disconnected drain attempted a release")
	}
	fleet.mu.Lock()
	fleet.node = node
	fleet.mu.Unlock()
	// Reconnect must release before reconciliation reads the checkout, not
	// merely in the later drain which those reads could prevent reaching.
	reconnectWait(t, a, node)
	if deletes.Load() != 2 {
		t.Fatalf("reconnected drain did not retry DELETE: %d", deletes.Load())
	}
	if report := dockerCacheEvent(t, reports); report.State != "current" || report.Failure != "" {
		t.Fatalf("checkout writer did not complete: %+v", report)
	}
	files := make(chan protocol.SandboxFile, 1)
	go func() {
		got, err := n.SandboxFileForOperation(t.Context(), "later", "topic", dir, descriptor, &protocol.RepositorySource{HTTPSCloneURL: "https://enterprise.example/acme/api.git", SSHCloneURL: "ssh://deploy@enterprise.example:2222/acme/api.git"})
		if err != nil {
			t.Error(err)
		}
		files <- got
	}()
	if got := dockerCacheEvent(t, files); !got.Present {
		t.Fatalf("later checkout read failed: %+v", got)
	}
	releases, err = a.Store.PendingCheckoutReadReleases(t.Context())
	if err != nil || len(releases) != 0 {
		t.Fatalf("acknowledged release remains pending: %+v %v", releases, err)
	}
	state, _, err := a.Store.Lifecycle(t.Context(), "topic")
	if err != nil || state.Op.Status != lifecycle.StatusFailed {
		t.Fatalf("recovery changed terminal operation: %+v %v", state, err)
	}
}
