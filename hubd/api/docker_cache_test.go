package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Real HTTP and SQLite prove the operator/MCP bindings and command payloads.
// No new transport or VM behavior is introduced here; T10 owns the VM proof.
func TestDockerCacheOperatorRoutes(t *testing.T) {
	checks := make(chan protocol.GoldenCheck, 4)
	a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceResponse(t, w, "acme/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/golden-check" {
			t.Errorf("unexpected node request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var command protocol.GoldenCheck
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		checks <- command
		w.WriteHeader(http.StatusAccepted)
	}))
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	other := sourceProjectFixture(t, a, "acme/other")
	if _, err := a.Store.PutProjectConfig(t.Context(), project.ProjectID, store.ProjectConfig{YAML: "docker:\n  cache:\n    images: [redis:7]\n"}); err != nil {
		t.Fatal(err)
	}
	report := protocol.DockerCacheReport{Project: project.ProjectID, Node: node.Record.ID, State: "stale", GoldenID: "golden-one", Refs: []string{"redis:7"}}
	if err := a.Store.PutDockerCacheReport(t.Context(), report); err != nil {
		t.Fatal(err)
	}
	otherReport := report
	otherReport.Project = other.ProjectID
	if err := a.Store.PutDockerCacheReport(t.Context(), otherReport); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(a.OperatorHandler())
	t.Cleanup(server.Close)
	call := func(tool string, args any, status int, result any) {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		req, err := catalogTool(t, tool).Request(t.Context(), raw, "unrelated-caller")
		if err != nil {
			t.Fatal(err)
		}
		req.URL.Scheme = "http"
		req.URL.Host = server.Listener.Addr().String()
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close() //nolint:errcheck // HTTP fixture response
		if response.StatusCode != status {
			t.Fatalf("%s status = %d, want %d", tool, response.StatusCode, status)
		}
		if result != nil {
			if err := json.NewDecoder(response.Body).Decode(result); err != nil {
				t.Fatal(err)
			}
		}
	}
	var reports []protocol.DockerCacheReport
	call("get_docker_cache", map[string]any{"projectId": fmt.Sprint(project.ProjectID)}, http.StatusOK, &reports)
	if !reflect.DeepEqual(reports, []protocol.DockerCacheReport{report}) {
		t.Fatalf("reports = %+v", reports)
	}
	emptyProject := sourceProjectFixture(t, a, "acme/empty")
	call("get_docker_cache", map[string]any{"projectId": fmt.Sprint(emptyProject.ProjectID)}, http.StatusOK, &reports)
	if reports == nil || len(reports) != 0 {
		t.Fatalf("empty project reports = %+v", reports)
	}
	for _, withTopic := range []bool{false, true} {
		if withTopic {
			if _, err := createTestTopic(t.Context(), a.Store, store.Topic{ID: "cache-topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/retained/checkout"}); err != nil {
				t.Fatal(err)
			}
		}
		for tool, action := range map[string]string{"rebuild_docker_cache": "force", "delete_docker_cache": "remove"} {
			var accepted struct {
				Accepted bool `json:"accepted"`
			}
			call(tool, dockerCacheActionRequest{ProjectID: project.ProjectID, NodeID: node.Record.ID}, http.StatusAccepted, &accepted)
			command := dockerCacheEvent(t, checks)
			wantDir := "/work/enterprise.example/acme/api"
			if withTopic {
				wantDir = "/retained/checkout"
			}
			if !accepted.Accepted || command.Action != action || command.ProjectID != project.ProjectID || command.Dir != wantDir {
				t.Fatalf("%s accepted=%v command=%+v", tool, accepted.Accepted, command)
			}
			if action == "force" {
				if command.RepositorySource == nil || command.WorkingBytes == 0 || !bytes.Contains(command.HubLayerYAML, []byte("redis:7")) {
					t.Fatalf("rebuild lost required inputs: %+v", command)
				}
			} else if command.RepositorySource != nil || command.WorkingBytes != 0 || len(command.HubLayerYAML) != 0 || command.Image != (protocol.GoldenImage{}) {
				t.Fatalf("delete acquired repository or build inputs: %+v", command)
			}
		}
	}
	for _, tool := range []string{"rebuild_docker_cache", "delete_docker_cache"} {
		call(tool, dockerCacheActionRequest{ProjectID: project.ProjectID}, http.StatusBadRequest, nil)
		call(tool, dockerCacheActionRequest{NodeID: node.Record.ID}, http.StatusBadRequest, nil)
		call(tool, dockerCacheActionRequest{ProjectID: project.ProjectID, NodeID: "offline"}, http.StatusBadGateway, nil)
		call(tool, dockerCacheActionRequest{ProjectID: emptyProject.ProjectID + 1, NodeID: node.Record.ID}, http.StatusNotFound, nil)
	}
	call("get_docker_cache", map[string]any{"projectId": fmt.Sprint(emptyProject.ProjectID + 1)}, http.StatusNotFound, nil)
	fleet.Disconnect(node.Record.ID)
	call("get_docker_cache", map[string]any{"projectId": fmt.Sprint(project.ProjectID)}, http.StatusOK, &reports)
	if !reflect.DeepEqual(reports, []protocol.DockerCacheReport{report}) {
		t.Fatalf("disconnected reports = %+v", reports)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/docker-cache/invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // HTTP fixture response
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid project status = %d", response.StatusCode)
	}
	if err := a.Store.Close(); err != nil {
		t.Fatal(err)
	}
	call("get_docker_cache", map[string]any{"projectId": fmt.Sprint(project.ProjectID)}, http.StatusInternalServerError, nil)
	call("rebuild_docker_cache", dockerCacheActionRequest{ProjectID: project.ProjectID, NodeID: node.Record.ID}, http.StatusInternalServerError, nil)
}

func dockerCacheEvent[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case event := <-ch:
		return event
	case <-time.After(15 * time.Second):
		t.Fatal("Docker cache command did not arrive")
		var zero T
		return zero
	}
}

func TestAutomaticCacheHookSkipsUndeclaredProjectsAndKeepsDeletedDeclarations(t *testing.T) {
	for _, declared := range []bool{false, true} {
		t.Run(map[bool]string{false: "undeclared", true: "deleted-declaration"}[declared], func(t *testing.T) {
			var metadata, checks atomic.Int32
			a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				metadata.Add(1)
				sourceResponse(t, w, "acme/api", 71)
			}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/golden-check" {
					t.Errorf("unexpected cache request: %s", r.URL.Path)
				}
				checks.Add(1)
				w.WriteHeader(http.StatusAccepted)
			}))
			project := sourceProjectFixture(t, a, "acme/api")
			saveSourceCredential(t, a, "metadata-token")
			if declared {
				state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "deleted-cache", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api"}, "prepare-cache", store.ExecutionProfile{})
				if err != nil {
					t.Fatal(err)
				}
				stamp := &protocol.EffectiveSandboxConfig{YAML: []byte("docker: {cache: {images: [redis:7]}}")}
				if _, err := a.Store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: project.Descriptor, TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Dir: "/work/api", EffectiveSandboxConfig: stamp}, nil); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Store.ApplyLifecycleProgress(t.Context(), state.TopicID, lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:cached"}, "daemon"); err != nil {
					t.Fatal(err)
				}
				if deleted, err := a.Store.ForgetTopic(t.Context(), state.TopicID, node.Record.ID); err != nil || !deleted {
					t.Fatalf("delete cache declaration fixture: %v %v", deleted, err)
				}
			}
			a.dispatchGoldenCheck(t.Context(), node, project.ProjectID, "/work/api", "check", protocol.GoldenImage{})
			// Join the optional hook, rather than asserting before its asynchronous
			// source lookup had a chance to run or canceling it through Stop.
			a.drains.Wait()
			want := int32(0)
			if declared {
				want = 1
			}
			if metadata.Load() != want || checks.Load() != want {
				t.Fatalf("declaration=%v: metadata=%d checks=%d, want %d", declared, metadata.Load(), checks.Load(), want)
			}
		})
	}
}

func cacheReportRequest(t *testing.T, server *httptest.Server, path string, body any) {
	t.Helper()
	if status := cacheReportStatus(t, server, path, body); status != http.StatusNoContent {
		t.Fatalf("%s status = %d", path, status)
	}
}

func cacheReportStatus(t *testing.T, server *httptest.Server, path string, body any) int {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close() //nolint:errcheck // no content response
	return response.StatusCode
}

// Actual HTTP and SQLite cover these orchestration boundaries. T10 adds the
// VM proof; no VM is needed to prove dispatch ordering and cached provenance.
func TestGoldenCheckAfterFirstSuccessfulPreparation(t *testing.T) {
	for _, status := range []protocol.OperationStatus{protocol.OperationSucceeded, protocol.OperationFailed} {
		t.Run(string(status), func(t *testing.T) {
			commands := make(chan protocol.LifecycleCommand, 1)
			checks := make(chan protocol.GoldenCheck, 4)
			var metadata atomic.Int32
			a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				metadata.Add(1)
				sourceResponse(t, w, "acme/api", 71)
			}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/topics/topic/sandbox-file":
					if r.URL.Query().Get("checkoutRead") != "prepare" {
						t.Errorf("first checkout read has no operation lease: %s", r.URL.RawQuery)
					}
					_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")})
				case "/topic-lifecycle":
					var command protocol.LifecycleCommand
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					commands <- command
					_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID})
				case "/checkout-reads/prepare":
					w.WriteHeader(http.StatusNoContent)
				case "/golden-check":
					var command protocol.GoldenCheck
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					checks <- command
					w.WriteHeader(http.StatusAccepted)
				default:
					t.Errorf("unexpected node request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			project := sourceProjectFixture(t, a, "acme/api")
			saveSourceCredential(t, a, "metadata-token")
			if _, err := a.Store.PutProjectConfig(t.Context(), project.ProjectID, store.ProjectConfig{YAML: "docker:\n  cache:\n    images: [redis:7]\n"}); err != nil {
				t.Fatal(err)
			}
			state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api", ImageTag: "2.1.0"}, "prepare", store.ExecutionProfile{})
			if err != nil {
				t.Fatal(err)
			}
			image, err := a.Store.GoldenImage(t.Context(), project.ProjectID, node.Record.ID)
			if err != nil || image.Digest != "" {
				t.Fatalf("first project already has image: %+v %v", image, err)
			}
			pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending = %v %v", pending, err)
			}
			if got := a.deliverOneLifecycle(t.Context(), pending[0]); got != lifecycleDeliveryAccepted {
				t.Fatalf("delivery = %v", got)
			}
			dockerCacheEvent(t, commands)
			select {
			case c := <-checks:
				t.Fatalf("check dispatched before topic was ready: %+v", c)
			default:
			}
			handler := a.ReportsForConnection(node)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node.Record.ID)))
			}))
			t.Cleanup(server.Close)
			report := protocol.LifecycleProgressReport{TopicID: "topic", OperationID: state.Op.ID, Generation: state.Generation, Daemon: "ins_" + node.Record.ID, Seq: 1, Status: status}
			if status == protocol.OperationSucceeded {
				report.Digest = "sha256:first-ready"
			} else {
				report.Failure = &protocol.LifecycleFailure{Category: "execution", Code: "boot", Message: "boot failed", At: time.Now()}
			}
			cacheReportRequest(t, server, "/topic-lifecycle-reports", report)
			cacheReportRequest(t, server, "/topic-lifecycle-reports", report)
			if status == protocol.OperationSucceeded {
				command := dockerCacheEvent(t, checks)
				if command.Image.Digest != "sha256:first-ready" || command.Image.ImageTag != "2.1.0" || command.ProjectID != project.ProjectID || command.Dir != "/work/api" || command.RepositorySource == nil || command.WorkingBytes == 0 || !bytes.Contains(command.HubLayerYAML, []byte("redis:7")) {
					t.Fatalf("first ready check lost project inputs: %+v", command)
				}
				if metadata.Load() < 2 {
					t.Fatal("check reused preparation's source metadata")
				}
			}
			a.Stop()
			select {
			case c := <-checks:
				t.Fatalf("duplicate or failed preparation dispatched check: %+v", c)
			default:
			}
		})
	}
}

func TestDockerCacheReportIngestionUsesTunnelNode(t *testing.T) {
	a, _, node := reconciliationAPI(t, http.NotFoundHandler(), http.NotFoundHandler())
	project := sourceProjectFixture(t, a, "acme/api")
	handler := a.ReportsForConnection(node)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node.Record.ID)))
	}))
	t.Cleanup(server.Close)
	cacheReportRequest(t, server, "/project-docker-cache-reports", protocol.DockerCacheReport{Project: project.ProjectID, Node: "forged", State: "current", Refs: []string{"redis:7"}})
	reports, err := a.Store.DockerCacheReports(t.Context(), project.ProjectID)
	if err != nil || len(reports) != 1 || reports[0].Node != node.Record.ID || !slices.Equal(reports[0].Refs, []string{"redis:7"}) {
		t.Fatalf("reports = %+v %v", reports, err)
	}
}

func TestDockerCacheReportDistinguishesMissingProjectAndStoreFailure(t *testing.T) {
	a, _, node := reconciliationAPI(t, http.NotFoundHandler(), http.NotFoundHandler())
	project := sourceProjectFixture(t, a, "acme/api")
	handler := a.ReportsForConnection(node)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node.Record.ID)))
	}))
	t.Cleanup(server.Close)
	report := protocol.DockerCacheReport{Project: project.ProjectID + 1, State: "current"}
	if status := cacheReportStatus(t, server, "/project-docker-cache-reports", report); status != http.StatusNotFound {
		t.Fatalf("missing project status = %d", status)
	}
	if err := a.Store.Close(); err != nil {
		t.Fatal(err)
	}
	report.Project = project.ProjectID
	if status := cacheReportStatus(t, server, "/project-docker-cache-reports", report); status != http.StatusInternalServerError {
		t.Fatalf("store failure status = %d", status)
	}
}

func cacheAbsentCleanup(topic, operation string, generation uint64) *protocol.CleanupAck {
	absent := protocol.CleanupResult{Outcome: protocol.CleanupAbsent}
	return &protocol.CleanupAck{TopicID: topic, OperationID: operation, Generation: generation, CompletedAt: time.Now(), Terminals: absent, VMs: absent, Snapshots: absent, Prepared: absent, Output: absent, Signing: absent, Sentinels: absent, Minted: absent, DockerWorking: absent, DockerVolumes: absent}
}

func TestPreparationConfigFailureReleasesCheckoutRead(t *testing.T) {
	var reads, releases atomic.Int32
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sourceResponse(t, w, "acme/api", 71) }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/topics/topic/sandbox-file":
			if r.URL.Query().Get("checkoutRead") != "prepare" {
				t.Error("missing operation-bound checkout read")
			}
			reads.Add(1)
			if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("unknown: true\n")}); err != nil {
				t.Error(err)
			}
		case r.Method == http.MethodDelete && r.URL.Path == "/checkout-reads/prepare":
			releases.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("failed configuration dispatched work: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	if _, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api"}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %v %v", pending, err)
	}
	if got := a.deliverOneLifecycle(t.Context(), pending[0]); got != lifecycleDeliveryConfigFailure {
		t.Fatalf("delivery = %v", got)
	}
	if reads.Load() != 1 || releases.Load() != 1 {
		t.Fatalf("checkout lease reads=%d releases=%d", reads.Load(), releases.Load())
	}
}

func TestGoldenCacheRemoveDoesNotAcquireRepositoryOrBuildInputs(t *testing.T) {
	var sourceCalls atomic.Int32
	checks := make(chan protocol.GoldenCheck, 1)
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceCalls.Add(1)
		http.Error(w, "repository unavailable", http.StatusGone)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/golden-check" {
			t.Errorf("delete acquired node inputs: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var command protocol.GoldenCheck
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		checks <- command
		w.WriteHeader(http.StatusAccepted)
	}))
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	if err := a.sendGoldenCheck(t.Context(), node, project.ProjectID, "", "remove", protocol.GoldenImage{Digest: "must-not-use"}); err != nil {
		t.Fatal(err)
	}
	command := dockerCacheEvent(t, checks)
	if sourceCalls.Load() != 0 {
		t.Fatal("delete contacted the unavailable source resolver")
	}
	if command.Action != "remove" || command.ProjectID != project.ProjectID || command.RepositorySource != nil || len(command.HubLayerYAML) != 0 || command.WorkingBytes != 0 || len(command.GuestRegistries) != 0 || command.Image != (protocol.GoldenImage{}) {
		t.Fatalf("delete acquired build inputs: %+v", command)
	}
}

func TestGoldenCheckLastTopicCleanupUsesRetainedAppliedDeclaration(t *testing.T) {
	checks := make(chan protocol.GoldenCheck, 1)
	var sourceCalls atomic.Int32
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceCalls.Add(1)
		sourceResponse(t, w, "acme/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/topic-cleanup":
			var command protocol.CleanupCommand
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Error(err)
				return
			}
			if err := json.NewEncoder(w).Encode(cacheAbsentCleanup(command.TopicID, command.OperationID, command.Generation)); err != nil {
				t.Error(err)
			}
		case "/golden-check":
			var command protocol.GoldenCheck
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Error(err)
				return
			}
			checks <- command
			w.WriteHeader(http.StatusAccepted)
		default:
			t.Errorf("cache eligibility read node files: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api"}, "prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	stamp := &protocol.EffectiveSandboxConfig{YAML: []byte("docker: {cache: {images: [redis:7]}}")}
	if _, err := a.Store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{Project: project.Descriptor, TopicID: "topic", OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Dir: "/work/api", EffectiveSandboxConfig: stamp}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:ready"}, "daemon"); err != nil {
		t.Fatal(err)
	}
	if gone, err := a.Store.ForgetTopic(t.Context(), "topic", node.Record.ID); err != nil || !gone {
		t.Fatalf("delete last cache topic: %v %v", gone, err)
	}
	errands, err := a.Store.Forget(t.Context(), "topic")
	if err != nil || errands.GoldenContext == nil || errands.GoldenContext.AppliedConfig == "" {
		t.Fatalf("last topic lost cache evidence: %+v %v", errands, err)
	}
	if _, err := a.cleanupTopicOnNode(t.Context(), node, errands); err != nil {
		t.Fatal(err)
	}
	// Qualification must occur before the deletion backlog discards its evidence,
	// not later in the asynchronous source-refresh worker.
	if err := a.Store.SettleForget(t.Context(), "topic"); err != nil {
		t.Fatal(err)
	}
	command := dockerCacheEvent(t, checks)
	if command.ProjectID != project.ProjectID || command.Image.Digest != "sha256:ready" || command.Action != "check" || sourceCalls.Load() != 1 {
		t.Fatalf("last-topic cache check = %+v, source calls=%d", command, sourceCalls.Load())
	}
}

func TestGoldenCheckExplicitForceBypassesDeclarationGate(t *testing.T) {
	checks := make(chan protocol.GoldenCheck, 1)
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sourceResponse(t, w, "acme/api", 71) }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/golden-check" {
			t.Errorf("unexpected force request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var command protocol.GoldenCheck
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		checks <- command
		w.WriteHeader(http.StatusAccepted)
	}))
	project := sourceProjectFixture(t, a, "acme/api")
	saveSourceCredential(t, a, "metadata-token")
	if eligible, err := a.Store.HasDockerCacheDeclaration(t.Context(), project.ProjectID, node.Record.ID); err != nil || eligible {
		t.Fatalf("force fixture already declares a cache: %v %v", eligible, err)
	}
	a.dispatchGoldenCheck(t.Context(), node, project.ProjectID, "/work/api", "force", protocol.GoldenImage{Digest: "sha256:explicit"})
	if command := dockerCacheEvent(t, checks); command.Action != "force" || command.Image.Digest != "sha256:explicit" {
		t.Fatalf("explicit force lost inputs: %+v", command)
	}
}

func TestGoldenCheckLifecycleAndCleanupHooks(t *testing.T) {
	for _, kind := range []lifecycle.Kind{lifecycle.KindActivate, lifecycle.KindRecreate, lifecycle.KindSuspend, "cleanup"} {
		t.Run(string(kind), func(t *testing.T) {
			checks := make(chan protocol.GoldenCheck, 4)
			commands := make(chan protocol.LifecycleCommand, 1)
			a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sourceResponse(t, w, "acme/api", 71) }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/topics/topic/sandbox-file":
					_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")})
				case "/topic-lifecycle":
					var command protocol.LifecycleCommand
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					commands <- command
					_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID})
				case "/golden-check":
					var command protocol.GoldenCheck
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					checks <- command
					w.WriteHeader(http.StatusAccepted)
				case "/topic-cleanup":
					var command protocol.CleanupCommand
					if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
						t.Error(err)
						return
					}
					_ = json.NewEncoder(w).Encode(cacheAbsentCleanup(command.TopicID, command.OperationID, command.Generation))
				case "/checkout-reads/hook":
					if r.Method != http.MethodDelete {
						t.Errorf("checkout release method = %s", r.Method)
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected hook request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			project := sourceProjectFixture(t, a, "acme/api")
			saveSourceCredential(t, a, "metadata-token")
			if _, err := a.Store.PutProjectConfig(t.Context(), project.ProjectID, store.ProjectConfig{YAML: "docker:\n  cache:\n    images: [redis:7]\n"}); err != nil {
				t.Fatal(err)
			}
			initial, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: project.ProjectID, Dir: "/work/api", ImageTag: "2.1.0"}, "prepare", store.ExecutionProfile{})
			if err != nil {
				t.Fatal(err)
			}
			ready, err := a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: initial.Op.ID, Generation: initial.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Digest: "sha256:ready"}, "daemon")
			if err != nil {
				t.Fatal(err)
			}
			if kind == "cleanup" {
				if _, err := a.Store.ForgetTopic(t.Context(), "topic", node.Record.ID); err != nil {
					t.Fatal(err)
				}
				errands, err := a.Store.UnfinishedForgets(t.Context())
				if err != nil || len(errands) != 1 {
					t.Fatalf("errands = %v %v", errands, err)
				}
				for range 2 {
					if _, err := a.cleanupTopicOnNode(t.Context(), node, errands[0]); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				if kind == lifecycle.KindActivate {
					stopping, err := a.Store.IntendLifecycle(t.Context(), "topic", lifecycle.KindSuspend, "suspend", ready.Revision)
					if err != nil {
						t.Fatal(err)
					}
					ready, err = a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: stopping.Op.ID, Generation: stopping.Generation, Daemon: "daemon", Seq: 1, Status: lifecycle.StatusSucceeded, Cleanup: cacheAbsentCleanup("topic", stopping.Op.ID, stopping.Generation)}, "daemon")
					if err != nil {
						t.Fatal(err)
					}
				}
				state, err := a.Store.IntendLifecycle(t.Context(), "topic", kind, "hook", ready.Revision)
				if err != nil {
					t.Fatal(err)
				}
				pending, err := a.Store.PendingLifecycleDeliveries(t.Context())
				if err != nil || len(pending) != 1 {
					t.Fatalf("pending = %v %v", pending, err)
				}
				if got := a.deliverOneLifecycle(t.Context(), pending[0]); got != lifecycleDeliveryAccepted {
					t.Fatalf("delivery = %v", got)
				}
				command := dockerCacheEvent(t, commands)
				if command.Kind != protocol.OperationKind(kind) {
					t.Fatalf("topic kind = %s", command.Kind)
				}
				handler := a.ReportsForConnection(node)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), node.Record.ID)))
				}))
				t.Cleanup(server.Close)
				report := protocol.LifecycleProgressReport{TopicID: "topic", OperationID: state.Op.ID, Generation: state.Generation, Daemon: "ins_" + node.Record.ID, Seq: 1, Status: protocol.OperationSucceeded, Digest: "sha256:ready"}
				if kind == lifecycle.KindRecreate || kind == lifecycle.KindSuspend {
					report.Cleanup = cacheAbsentCleanup("topic", state.Op.ID, state.Generation)
				}
				cacheReportRequest(t, server, "/topic-lifecycle-reports", report)
				cacheReportRequest(t, server, "/topic-lifecycle-reports", report)
			}
			check := dockerCacheEvent(t, checks)
			if check.ProjectID != project.ProjectID || check.Image.Digest != "sha256:ready" || check.Dir != "/work/api" || check.RepositorySource == nil || !bytes.Contains(check.HubLayerYAML, []byte("redis:7")) {
				t.Fatalf("hook lost inputs: %+v", check)
			}
			a.Stop()
			select {
			case check := <-checks:
				t.Fatalf("hook dispatched twice: %+v", check)
			default:
			}
		})
	}
}
