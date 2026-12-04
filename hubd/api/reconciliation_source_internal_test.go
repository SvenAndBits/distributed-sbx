package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// The registry is in-process state; all provider/node traffic below uses real
// loopback HTTP and all topic authority uses the real SQLite store.
type reconciliationFleet struct {
	mu             sync.Mutex
	node           nodes.Connected
	dropped        int
	commitContexts []context.Context
}

func (f *reconciliationFleet) Get(id string) (nodes.Connected, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.node, f.node.Record.ID == id && f.node.BaseURL != ""
}

func (f *reconciliationFleet) List() []nodes.Connected {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []nodes.Connected{f.node}
}

func (f *reconciliationFleet) Disconnect(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.node.Record.ID == id {
		f.dropped++
		f.node.BaseURL = ""
	}
}

func (f *reconciliationFleet) DisconnectConnection(node nodes.Connected) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.node.BaseURL != node.BaseURL || f.node.InstanceID != node.InstanceID {
		return false
	}
	f.dropped++
	f.node.BaseURL = ""
	return true
}

func (f *reconciliationFleet) WithConnection(ctx context.Context, node nodes.Connected, apply func(context.Context) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.node.BaseURL != node.BaseURL || f.node.InstanceID != node.InstanceID {
		return false, nil
	}
	f.commitContexts = append(f.commitContexts, ctx)
	return true, apply(ctx)
}

func reconciliationAPI(t *testing.T, provider, machine http.Handler) (*API, *reconciliationFleet, nodes.Connected) {
	t.Helper()
	return reconciliationAPIOn(t, storetest.New(t), provider, machine)
}

func reconciliationAPIOn(t *testing.T, d storetest.Database, provider, machine http.Handler) (*API, *reconciliationFleet, nodes.Connected) {
	t.Helper()
	s := d.Open(t, storetest.WithCipher(internalTestCipher(t)))
	upstream := httptest.NewServer(provider)
	t.Cleanup(upstream.Close)
	server := httptest.NewServer(machine)
	t.Cleanup(server.Close)
	issued, err := s.CreateEnrollmentToken(t.Context(), store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := s.Enroll(t.Context(), issued.Token, protocol.EnrollRequest{Name: "source node", Platform: "linux/amd64", Version: "1.0.0", ProjectDir: "/work", CanCheckout: true, Token: "node-token"})
	if err != nil {
		t.Fatal(err)
	}
	node := nodes.Connected{Record: enrolled.Node, BaseURL: server.URL, InstanceID: "source-instance"}
	fleet := &reconciliationFleet{node: node}
	a := &API{Store: s, Nodes: fleet, GithubAPI: upstream.URL, GithubWeb: "https://enterprise.example", Client: server.Client()}
	t.Cleanup(a.Stop)
	return a, fleet, node
}

func reconnectWait(t *testing.T, a *API, node nodes.Connected) {
	t.Helper()
	registered := make(chan struct{})
	close(registered)
	awaitReconnect(t, a.NodeConnected(node, registered))
}

func awaitReconnect(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("reconnect did not finish")
	}
}

func seedSourceTopic(t *testing.T, a *API, node nodes.Connected, id, repo string) store.Topic {
	t.Helper()
	var project store.Project
	if repo != "" {
		project = sourceProjectFixture(t, a, repo)
	}
	topic, err := createTestTopic(t.Context(), a.Store, store.Topic{ID: id, NodeID: node.Record.ID, ProjectID: project.ProjectID, Repo: repo, Name: id, Dir: "/work/" + id})
	if err != nil {
		t.Fatal(err)
	}
	settleSourceTopic(t, a, node, id)
	retained, err := a.Store.TopicRepositorySource(t.Context(), id)
	if err != nil || retained != nil {
		t.Fatalf("fixture already retained: %+v %v", retained, err)
	}
	return topic
}

// settleSourceTopic finishes a topic's first preparation: reconnect, not the
// delivery of that preparation, is what reads its source.
func settleSourceTopic(t *testing.T, a *API, node nodes.Connected, id string) {
	t.Helper()
	state, _, err := a.Store.Lifecycle(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.ApplyLifecycleProgress(t.Context(), id, lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: node.InstanceID, Seq: 1, Status: lifecycle.StatusSucceeded}, node.InstanceID); err != nil {
		t.Fatal(err)
	}
}

func sourceProjectFixture(t *testing.T, a *API, namespace string) store.Project {
	t.Helper()
	p, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: a.GithubWeb, Namespace: namespace})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func sourceResponse(t *testing.T, w http.ResponseWriter, repo string, id int64) {
	t.Helper()
	response := struct {
		ID    int64  `json:"id"`
		Name  string `json:"full_name"`
		SSH   string `json:"ssh_url"`
		HTTPS string `json:"clone_url"`
	}{id, repo, "git@enterprise.example:" + repo + ".git", "https://enterprise.example/" + repo + ".git"}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		t.Error(err)
	}
}

func saveSourceCredential(t *testing.T, a *API, token string) {
	t.Helper()
	if _, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, token, token, token); err != nil {
		t.Fatal(err)
	}
}

// Observes request contexts without replacing HTTP: the underlying transport
// still performs the entire real loopback exchange.
type requestBudgetTransport struct {
	base    http.RoundTripper
	observe func(*http.Request)
}

func (r requestBudgetTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	r.observe(request)
	return r.base.RoundTrip(request)
}

func TestReconnectRetains124SourcesAcrossSharedAndDistinctProjects(t *testing.T) {
	for _, projects := range []int{4, 124} {
		t.Run(fmt.Sprintf("projects-%d", projects), func(t *testing.T) {
			var lookups, files, inventories atomic.Int32
			var unavailable atomic.Bool
			var queriesMu sync.Mutex
			var queries []protocol.LifecycleTopicQuery
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if unavailable.Load() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				var id int
				if strings.HasPrefix(r.URL.Path, "/repositories/") {
					if _, err := fmt.Sscanf(r.URL.Path, "/repositories/%d", &id); err != nil {
						t.Error(err)
					}
				} else {
					if _, err := fmt.Sscanf(r.URL.Path, "/repos/acme/repo-%d", &id); err != nil {
						t.Error(err)
					}
				}
				sourceResponse(t, w, fmt.Sprintf("acme/repo-%d", id), int64(id+1))
			})
			machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					files.Add(1)
					if r.URL.Query().Get("sshCloneUrl") == "" {
						t.Error("checkout request lost selected source")
					}
					if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")}); err != nil {
						t.Error(err)
					}
					return
				}
				if r.URL.Path != "/topic-lifecycle-inventory" {
					t.Errorf("unexpected node request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				inventories.Add(1)
				var query protocol.LifecycleQuery
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
					t.Error(err)
				}
				queriesMu.Lock()
				queries = append(queries, query.Topics...)
				queriesMu.Unlock()
				answer := protocol.LifecycleInventory{}
				for _, topic := range query.Topics {
					answer.Reports = append(answer.Reports, protocol.LifecycleReconcileReport{TopicID: topic.TopicID, Daemon: "source-instance", Seq: uint64(inventories.Load()), Generation: topic.Generation, Evidence: protocol.LifecycleEvidenceReady})
				}
				if err := json.NewEncoder(w).Encode(answer); err != nil {
					t.Error(err)
				}
			})
			a, fleet, node := reconciliationAPI(t, provider, machine)
			saveSourceCredential(t, a, "source-token")
			var budgetsMu sync.Mutex
			var providerContexts, fileContexts []context.Context
			a.Client.Transport = requestBudgetTransport{base: a.Client.Transport, observe: func(r *http.Request) {
				want := nodeTimeout
				provider := strings.HasPrefix(r.URL.Path, "/repos/") || strings.HasPrefix(r.URL.Path, "/repositories/")
				if provider {
					want = githubTimeout
				}
				deadline, ok := r.Context().Deadline()
				if !ok || time.Until(deadline) > want || time.Until(deadline) < want-time.Second {
					t.Errorf("%s budget: %v, want fresh %v", r.URL.Path, time.Until(deadline), want)
				}
				budgetsMu.Lock()
				defer budgetsMu.Unlock()
				if provider {
					providerContexts = append(providerContexts, r.Context())
				} else if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					fileContexts = append(fileContexts, r.Context())
				}
			}}
			for i := range 124 {
				id, repo := fmt.Sprintf("topic-%03d", i), fmt.Sprintf("acme/repo-%d", i%projects)
				topic := store.Topic{ID: id, NodeID: node.Record.ID, ProjectID: sourceProjectFixture(t, a, repo).ProjectID, Repo: repo, Name: id, Dir: "/work/" + id}
				state, err := a.Store.CreateTopicLifecycle(t.Context(), topic, "prepare-"+id, store.ExecutionProfile{})
				if err != nil {
					t.Fatal(err)
				}
				topic, _, err = a.Store.FindTopic(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				stamp, _, err := a.composeSourceConfigOnNode(t.Context(), topic, node, true, &protocol.RepositorySource{HTTPSCloneURL: "https://enterprise.example/" + repo + ".git", SSHCloneURL: "git@enterprise.example:" + repo + ".git"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				if i%4 == 3 {
					if _, err := a.Store.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: id, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Repo: repo, EffectiveSandboxConfig: stamp}, nil); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := a.Store.ApplyLifecycleProgress(t.Context(), id, lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: "fixture", Seq: 1, Status: lifecycle.StatusSucceeded}, "fixture"); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Store.SetTopicProvenance(t.Context(), id, stamp.RuntimeConfigHash, "head"); err != nil {
					t.Fatal(err)
				}
				if source, err := a.Store.TopicRepositorySource(t.Context(), id); err != nil || source != nil {
					t.Fatalf("fixture source not empty: %+v %v", source, err)
				}
			}
			files.Store(0)
			budgetsMu.Lock()
			fileContexts = nil
			budgetsMu.Unlock()
			reconnectWait(t, a, node)
			if got := lookups.Load(); got != int32(projects) {
				t.Fatalf("lookups = %d, want %d missing identities", got, projects)
			}
			for i := range projects {
				identity := sourceProjectFixture(t, a, fmt.Sprintf("acme/repo-%d", i))
				if identity.UpstreamID == nil || *identity.UpstreamID != int64(i+1) {
					t.Fatalf("unknown identity was not promoted: %+v", identity)
				}
			}
			const expectedFiles = 93 // Reconstructed sandbox configurations; 31 boots are pinned.
			if files.Load() != expectedFiles {
				t.Fatalf("composition file calls = %d", files.Load())
			}
			fleet.mu.Lock()
			if fleet.dropped != 0 {
				t.Error("healthy reconciliation disconnected node")
			}
			for _, ctx := range fleet.commitContexts {
				if _, deadline := ctx.Deadline(); deadline {
					t.Error("reconciliation retained aggregate deadline")
				}
				if ctx.Err() == nil {
					t.Error("completed reconnect retained watcher parent")
				}
			}
			fleet.mu.Unlock()
			topics, err := a.Store.Topics(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, topic := range topics {
				retained, err := a.Store.TopicRepositorySource(t.Context(), topic.ID)
				if err != nil || retained == nil || retained.ValidateProject(sourceProjectFixture(t, a, topic.Repo).Descriptor) != nil {
					t.Fatalf("missing retained source for %s: %+v %v", topic.ID, retained, err)
				}
				state, found, err := a.Store.Lifecycle(t.Context(), topic.ID)
				if err != nil || !found || state.State != lifecycle.StateReady {
					t.Fatalf("unhealthy %s: %+v %v", topic.ID, state, err)
				}
			}
			queriesMu.Lock()
			for _, topic := range queries {
				// A pinned boot retains its original nil-source declaration; discovery
				// initializes current topic provenance, never immutable boot custody.
				if topic.Source == nil && topic.ExpectedBootOperationID == "" {
					t.Error("inventory lost source")
				}
				if topic.EffectiveSandboxConfig == nil {
					t.Errorf("sandbox composition lost config: %s", topic.TopicID)
				}
			}
			queriesMu.Unlock()
			budgetsMu.Lock()
			if len(providerContexts) != projects || len(fileContexts) != expectedFiles {
				t.Error("missing observed request budgets")
			}
			for i := 1; i < len(providerContexts); i++ {
				if providerContexts[i] == providerContexts[i-1] {
					t.Error("provider calls shared a request budget")
				}
			}
			for i := 1; i < len(fileContexts); i++ {
				if fileContexts[i] == fileContexts[i-1] {
					t.Error("file calls shared a request budget")
				}
			}
			budgetsMu.Unlock()
			unavailable.Store(true)
			reconnectWait(t, a, node)
			if got := lookups.Load(); got != int32(projects) {
				t.Fatalf("retained reconnect refreshed provider: %d", got)
			}
			for _, topic := range topics {
				state, found, err := a.Store.Lifecycle(t.Context(), topic.ID)
				if err != nil || !found || state.State != lifecycle.StateReady {
					t.Fatalf("retained reconnect changed ready state for %s: %+v %v", topic.ID, state, err)
				}
			}
			fleet.mu.Lock()
			defer fleet.mu.Unlock()
			if fleet.dropped != 0 || fleet.node.BaseURL == "" {
				t.Fatal("retained reconnect disconnected node")
			}
		})
	}
}

func TestReconnectCachesSourceFailureAndManualNilSeparately(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(fmt.Sprintf("manual-%t", manual), func(t *testing.T) {
			var lookups, files, sequence atomic.Int32
			var repaired atomic.Bool
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if !repaired.Load() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				repo := strings.TrimPrefix(r.URL.Path, "/repos/")
				id := int64(71)
				if repo == "acme/second" {
					id = 72
				}
				sourceResponse(t, w, repo, id)
			})
			machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					files.Add(1)
					if !repaired.Load() && r.URL.Query().Get("sshCloneUrl") != "" {
						t.Error("invented manual source")
					}
					if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")}); err != nil {
						t.Error(err)
					}
					return
				}
				var query protocol.LifecycleQuery
				if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
					t.Error(err)
				}
				seq := uint64(sequence.Add(1))
				answer := protocol.LifecycleInventory{}
				for _, topic := range query.Topics {
					answer.Reports = append(answer.Reports, protocol.LifecycleReconcileReport{TopicID: topic.TopicID, Daemon: "source-instance", Seq: seq, Generation: topic.Generation, Evidence: protocol.LifecycleEvidenceReady})
				}
				if err := json.NewEncoder(w).Encode(answer); err != nil {
					t.Error(err)
				}
			})
			a, fleet, node := reconciliationAPI(t, provider, machine)
			if !manual {
				saveSourceCredential(t, a, "source-token")
			}
			for _, repo := range []string{"acme/first", "acme/second"} {
				for i := range 2 {
					id := fmt.Sprintf("%s-%d", strings.TrimPrefix(repo, "acme/"), i)
					if i == 0 {
						seedSourceTopic(t, a, node, id, repo)
						continue
					}
					state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: id, NodeID: node.Record.ID, ProjectID: sourceProjectFixture(t, a, repo).ProjectID, Repo: repo, Name: id, Dir: "/work/" + id}, "prepare-"+id, store.ExecutionProfile{})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := a.Store.ApplyLifecycleProgress(t.Context(), id, lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: "fixture", Seq: 1, Status: lifecycle.StatusSucceeded}, "fixture"); err != nil {
						t.Fatal(err)
					}
					if source, err := a.Store.TopicRepositorySource(t.Context(), id); err != nil || source != nil {
						t.Fatalf("fixture source not empty: %+v %v", source, err)
					}
				}
			}
			reconnectWait(t, a, node)
			wantLookups, wantFiles := int32(2), int32(0)
			if manual {
				wantLookups, wantFiles = 0, 4
			}
			if lookups.Load() != wantLookups || files.Load() != wantFiles {
				t.Fatalf("lookup/file counts = %d/%d, want %d/%d", lookups.Load(), files.Load(), wantLookups, wantFiles)
			}
			topics, err := a.Store.Topics(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, topic := range topics {
				source, err := a.Store.TopicRepositorySource(t.Context(), topic.ID)
				if err != nil || source != nil {
					t.Fatalf("negative/nil outcome persisted: %+v %v", source, err)
				}
				state, found, err := a.Store.Lifecycle(t.Context(), topic.ID)
				if err != nil || !found {
					t.Fatalf("missing lifecycle: %+v %v", state, err)
				}
				if !manual && (state.State != lifecycle.StateFailed || state.Failure == nil || state.Failure.Code != "repository_source_unavailable") {
					t.Fatalf("source failure became file evidence: %+v", state)
				}
			}
			if manual {
				saveSourceCredential(t, a, "source-token")
			}
			repaired.Store(true)
			reconnectWait(t, a, node)
			if lookups.Load() != wantLookups+2 {
				t.Fatalf("later pass did not retry each identity: %d", lookups.Load())
			}
			for _, topic := range topics {
				source, err := a.Store.TopicRepositorySource(t.Context(), topic.ID)
				if err != nil || source == nil || source.ValidateProject(sourceProjectFixture(t, a, topic.Repo).Descriptor) != nil {
					t.Fatalf("repair not retained: %+v %v", source, err)
				}
				if !manual {
					state, _, err := a.Store.Lifecycle(t.Context(), topic.ID)
					if err != nil || state.State != lifecycle.StateFailed {
						t.Fatalf("source repair changed lifecycle policy: %+v %v", state, err)
					}
				}
			}
			fleet.mu.Lock()
			defer fleet.mu.Unlock()
			if fleet.dropped != 0 {
				t.Fatal("source outcome changed disconnect policy")
			}
		})
	}
}

func TestReconnectSourceCacheRejectsAnotherProjectHoldingUpstreamIdentity(t *testing.T) {
	var lookups atomic.Int32
	provider := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { lookups.Add(1); sourceResponse(t, w, "acme/api", 71) })
	machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
			t.Error("unexpected file request without inventory reports")
		}
		if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{}); err != nil {
			t.Error(err)
		}
	})
	a, _, node := reconciliationAPI(t, provider, machine)
	saveSourceCredential(t, a, "source-token")
	holder := sourceProjectFixture(t, a, "old/api")
	if err := a.Store.RecordUpstreamID(t.Context(), holder.ProjectID, 71); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		seedSourceTopic(t, a, node, id, "acme/api")
	}
	reconnectWait(t, a, node)
	if lookups.Load() != 1 {
		t.Fatalf("holder siblings rediscovered: %d", lookups.Load())
	}
	identity := sourceProjectFixture(t, a, "acme/api")
	if identity.UpstreamID != nil {
		t.Fatalf("holder identity changed: %+v", identity)
	}
	for _, id := range []string{"first", "second"} {
		source, err := a.Store.TopicRepositorySource(t.Context(), id)
		if err != nil || source != nil {
			t.Fatalf("holder source rebound another project: %+v %v", source, err)
		}
	}
	moves, err := a.Store.ProjectMoves(t.Context())
	if err != nil || len(moves) != 0 {
		t.Fatalf("holder Move changed: %+v %v", moves, err)
	}
}

func TestReconnectSourceCacheSeparatesProvidersAndInstances(t *testing.T) {
	var lookups atomic.Int32
	var queries []protocol.LifecycleTopicQuery
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unexpected original provider lookup")
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
			if err := json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\n")}); err != nil {
				t.Error(err)
			}
			return
		}
		var query protocol.LifecycleQuery
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			t.Error(err)
		}
		queries = append(queries, query.Topics...)
		if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{}); err != nil {
			t.Error(err)
		}
	}))
	servers := make([]*httptest.Server, 0, 2)
	for range 2 {
		var server *httptest.Server
		server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lookups.Add(1)
			response := struct {
				ID          int64  `json:"id"`
				Namespace   string `json:"path_with_namespace,omitempty"`
				WebURL      string `json:"web_url,omitempty"`
				GitlabSSH   string `json:"ssh_url_to_repo,omitempty"`
				GitlabHTTPS string `json:"http_url_to_repo,omitempty"`
				FullName    string `json:"full_name,omitempty"`
				GithubSSH   string `json:"ssh_url,omitempty"`
				GithubHTTPS string `json:"clone_url,omitempty"`
			}{ID: 71}
			if strings.HasPrefix(r.URL.Path, "/api/v4/projects/") {
				if r.Header.Get("PRIVATE-TOKEN") != server.URL {
					t.Error("GitLab lookup used another instance's credential")
				}
				response.Namespace, response.WebURL = "acme/api", server.URL+"/acme/api"
				response.GitlabSSH, response.GitlabHTTPS = "git@ssh.example:acme/api.git", server.URL+"/acme/api.git"
			} else {
				if r.Header.Get("Authorization") != "Bearer github-token" {
					t.Error("GitHub lookup used another provider's credential")
				}
				response.FullName = "acme/api"
				response.GithubSSH, response.GithubHTTPS = "git@ssh.example:acme/api.git", server.URL+"/acme/api.git"
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Error(err)
			}
		}))
		t.Cleanup(server.Close)
		servers = append(servers, server)
		if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, server.URL, 1, "operator", server.URL); err != nil {
			t.Fatal(err)
		}
	}
	a.Client = servers[0].Client()
	a.GithubAPI, a.GithubWeb = servers[0].URL, servers[0].URL
	saveSourceCredential(t, a, "github-token")
	identities := []projectidentity.Descriptor{
		{Provider: projectidentity.GitHub, Instance: servers[0].URL, Namespace: "acme/api"},
		{Provider: projectidentity.GitLab, Instance: servers[0].URL, Namespace: "acme/api"},
		{Provider: projectidentity.GitLab, Instance: servers[1].URL, Namespace: "acme/api"},
	}
	for i, identity := range identities {
		project, err := a.Store.ResolveProject(t.Context(), identity)
		if err != nil {
			t.Fatal(err)
		}
		for sibling := range 2 {
			id := fmt.Sprintf("scoped-%d-%d", i, sibling)
			if _, err := createTestTopic(t.Context(), a.Store, store.Topic{ID: id, NodeID: node.Record.ID, ProjectID: project.ProjectID, Name: id, Dir: "/work/" + id}); err != nil {
				t.Fatal(err)
			}
			settleSourceTopic(t, a, node, id)
		}
	}
	reconnectWait(t, a, node)
	if lookups.Load() != int32(len(identities)) || len(queries) != 2*len(identities) {
		t.Fatalf("scoped lookup/inventory counts = %d/%d", lookups.Load(), len(queries))
	}
	for _, query := range queries {
		retained, err := a.Store.TopicRepositorySource(t.Context(), query.TopicID)
		if err != nil || retained == nil || retained.ValidateProject(query.Project) != nil || query.Source == nil || *query.Source != *retained {
			t.Fatalf("scoped source lost: %+v %+v %v", query, retained, err)
		}
	}
}

func TestReconnectRejectsConcurrentSourceIdentityChange(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		sourceResponse(t, w, "acme/api", 71)
	})
	var inventory atomic.Int32
	a, _, node := reconciliationAPI(t, provider, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		inventory.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	saveSourceCredential(t, a, "source-token")
	seedSourceTopic(t, a, node, "topic", "acme/api")
	registered := make(chan struct{})
	close(registered)
	done := a.NodeConnected(node, registered)
	awaitReconnect(t, started)
	if err := a.Store.RecordUpstreamID(t.Context(), sourceProjectFixture(t, a, "acme/api").ProjectID, 99); err != nil {
		t.Fatal(err)
	}
	close(release)
	awaitReconnect(t, done)
	source, err := a.Store.TopicRepositorySource(t.Context(), "topic")
	if err != nil || source != nil || inventory.Load() != 0 {
		t.Fatalf("stale identity initialized or queried: %+v %v inventory=%d", source, err, inventory.Load())
	}
}

func TestReconnectStopsProviderFallbackOnStopAndReplacement(t *testing.T) {
	for _, stop := range []bool{false, true} {
		for _, deny := range []bool{false, true} {
			t.Run(fmt.Sprintf("stop-%t-deny-%t", stop, deny), func(t *testing.T) {
				started, release, canceled := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var requests, nodeRequests atomic.Int32
				provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if requests.Add(1) != 1 {
						t.Error("stale fallback tried another credential")
						w.WriteHeader(http.StatusForbidden)
						return
					}
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						close(canceled)
						return
					}
					if deny {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					sourceResponse(t, w, "acme/api", 71)
				})
				a, fleet, node := reconciliationAPI(t, provider, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					nodeRequests.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				saveSourceCredential(t, a, "first")
				saveSourceCredential(t, a, "second")
				seedSourceTopic(t, a, node, "topic", "acme/api")
				registered := make(chan struct{})
				close(registered)
				done := a.NodeConnected(node, registered)
				awaitReconnect(t, started)
				if stop {
					stopped := make(chan struct{})
					go func() { a.Stop(); close(stopped) }()
					awaitReconnect(t, canceled)
					awaitReconnect(t, stopped)
				} else {
					fleet.mu.Lock()
					fleet.node.InstanceID = "replacement"
					fleet.mu.Unlock()
					close(release)
				}
				awaitReconnect(t, done)
				if requests.Load() != 1 || nodeRequests.Load() != 0 {
					t.Fatalf("stale work continued: provider=%d node=%d", requests.Load(), nodeRequests.Load())
				}
				if source, err := a.Store.TopicRepositorySource(t.Context(), "topic"); err != nil || source != nil {
					t.Fatalf("stale binding: %+v %v", source, err)
				}
				if state, found, err := a.Store.Lifecycle(t.Context(), "topic"); err != nil || !found || state.Failure != nil || state.State != lifecycle.StateReady {
					t.Fatalf("cancellation synthesized lifecycle failure: %+v %v", state, err)
				}
				assertReconnectGateReleased(t, a, node)
				fleet.mu.Lock()
				defer fleet.mu.Unlock()
				if !stop && (fleet.dropped != 0 || fleet.node.InstanceID != "replacement") {
					t.Fatal("stale work disconnected replacement")
				}
			})
		}
	}
}

func assertReconnectGateReleased(t *testing.T, a *API, node nodes.Connected) {
	t.Helper()
	gate := a.gate(node.Record.ID)
	if !gate.mu.TryLock() {
		t.Fatal("reconciliation retained node gate")
	}
	gate.mu.Unlock()
	gate.sshMu.Lock()
	defer gate.sshMu.Unlock()
	if gate.sshBarrier.reconciled {
		t.Error("stale reconciliation marked SSH ready")
	}
	select {
	case <-gate.sshBarrier.done:
	default:
		t.Error("SSH barrier was not released")
	}
}

func TestReconnectStopCancelsCheckoutFile(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sandbox-file") {
			t.Errorf("unexpected request %s", r.URL.Path)
			return
		}
		close(started)
		<-r.Context().Done()
		close(canceled)
	})
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("manual source queried provider") }), machine)
	seedSourceTopic(t, a, node, "topic", "acme/api")
	registered := make(chan struct{})
	close(registered)
	done := a.NodeConnected(node, registered)
	awaitReconnect(t, started)
	stopped := make(chan struct{})
	go func() { a.Stop(); close(stopped) }()
	awaitReconnect(t, canceled)
	awaitReconnect(t, stopped)
	awaitReconnect(t, done)
	if state, found, err := a.Store.Lifecycle(t.Context(), "topic"); err != nil || !found || state.Failure != nil || state.State != lifecycle.StateReady {
		t.Fatalf("file cancellation synthesized failure: %+v %v", state, err)
	}
	assertReconnectGateReleased(t, a, node)
}

func TestReconnectReplacementDiscardsStaleFileEvidence(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var files atomic.Int32
	machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
			files.Add(1)
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{{TopicID: "topic", Daemon: "old", Seq: 1, Evidence: protocol.LifecycleEvidenceReady}}}); err != nil {
			t.Error(err)
		}
	})
	a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("manual source queried provider") }), machine)
	seedSourceTopic(t, a, node, "topic", "acme/api")
	registered := make(chan struct{})
	close(registered)
	done := a.NodeConnected(node, registered)
	awaitReconnect(t, started)
	fleet.mu.Lock()
	fleet.node.InstanceID = "replacement"
	fleet.mu.Unlock()
	close(release)
	awaitReconnect(t, done)
	if state, found, err := a.Store.Lifecycle(t.Context(), "topic"); err != nil || !found || state.Failure != nil || state.State != lifecycle.StateReady {
		t.Fatalf("stale file became configuration evidence: %+v %v", state, err)
	}
	if files.Load() != 1 {
		t.Fatalf("file calls = %d", files.Load())
	}
	fleet.mu.Lock()
	defer fleet.mu.Unlock()
	if fleet.dropped != 0 {
		t.Fatal("stale file failure disconnected replacement")
	}
	assertReconnectGateReleased(t, a, node)
}

func TestReconnectDrainHasIndependentStopCancelableBudget(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	drainCtx, drainCancel := reconciliationDrainContext(parent)
	defer drainCancel()
	if _, deadline := parent.Deadline(); deadline {
		t.Fatal("test requires cancellation-only parent")
	}
	deadline, ok := drainCtx.Deadline()
	if !ok || time.Until(deadline) > drainTimeout || time.Until(deadline) < drainTimeout-time.Second {
		t.Fatalf("drain budget = %v", time.Until(deadline))
	}
	cancel()
	if drainCtx.Err() != context.Canceled {
		t.Fatalf("parent Stop did not cancel drain: %v", drainCtx.Err())
	}

	started, canceled := make(chan struct{}), make(chan struct{})
	machine := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/topic-cleanup" {
			t.Errorf("unexpected drain request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var command protocol.CleanupCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		close(started)
		<-r.Context().Done()
		close(canceled)
	})
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("drain queried provider") }), machine)
	seedSourceTopic(t, a, node, "deleted", "")
	if removed, err := a.Store.ForgetTopic(t.Context(), "deleted", node.Record.ID); err != nil || !removed {
		t.Fatalf("seed deletion: %t %v", removed, err)
	}
	registered := make(chan struct{})
	close(registered)
	done := a.NodeConnected(node, registered)
	awaitReconnect(t, started)
	// Reconciliation must have finished and released admission before drain I/O.
	gate := a.gate(node.Record.ID)
	gate.sshMu.Lock()
	if !gate.sshBarrier.reconciled {
		t.Error("drain started before reconciliation completed")
	}
	select {
	case <-gate.sshBarrier.done:
	default:
		t.Error("drain started before SSH barrier release")
	}
	gate.sshMu.Unlock()
	select {
	case <-done:
		t.Fatal("reconnect completed while drain was blocked")
	default:
	}
	stopped := make(chan struct{})
	go func() { a.Stop(); close(stopped) }()
	awaitReconnect(t, canceled)
	awaitReconnect(t, stopped)
	awaitReconnect(t, done)
}

func TestReconnectRenameDoesNotBindOldNamespace(t *testing.T) {
	var lookups atomic.Int32
	a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		lookups.Add(1)
		sourceResponse(t, w, "moved/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/topic-lifecycle-inventory" {
			t.Errorf("source error started a file request: %s", r.URL.Path)
		}
		if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{}); err != nil {
			t.Error(err)
		}
	}))
	saveSourceCredential(t, a, "token")
	for _, id := range []string{"first", "second"} {
		seedSourceTopic(t, a, node, id, "acme/api")
	}
	if err := a.Store.RecordUpstreamID(t.Context(), sourceProjectFixture(t, a, "acme/api").ProjectID, 71); err != nil {
		t.Fatal(err)
	}
	reconnectWait(t, a, node)
	if lookups.Load() != 1 {
		t.Fatalf("rename failure not cached: %d", lookups.Load())
	}
	for _, id := range []string{"first", "second"} {
		if source, err := a.Store.TopicRepositorySource(t.Context(), id); err != nil || source != nil {
			t.Fatalf("rename rebound old topic: %+v %v", source, err)
		}
	}
	moves, err := a.Store.ProjectMoves(t.Context())
	if err != nil || len(moves) != 1 || moves[0].From != "acme/api" || moves[0].To != "moved/api" || moves[0].MovedAt != "" {
		t.Fatalf("rename Move lost: %+v %v", moves, err)
	}
}

func TestTopicSourceRetainsEndpointsAndBootRefresh(t *testing.T) {
	for _, host := range []string{"github.com", "enterprise.example"} {
		t.Run(host, func(t *testing.T) {
			var lookups atomic.Int32
			a, _, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				lookups.Add(1)
				response := struct {
					ID    int64  `json:"id"`
					Name  string `json:"full_name"`
					SSH   string `json:"ssh_url"`
					HTTPS string `json:"clone_url"`
				}{71, "acme/api", "ssh://deploy@ssh." + host + ":2222/acme/api.git", "https://" + host + "/acme/api.git"}
				if err := json.NewEncoder(w).Encode(response); err != nil {
					t.Error(err)
				}
			}), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{}); err != nil {
					t.Error(err)
				}
			}))
			a.GithubWeb = "https://" + host
			topic := seedSourceTopic(t, a, node, "topic", "acme/api")
			original := protocol.RepositorySource{SSHCloneURL: "git@" + host + ":acme/api.git", HTTPSCloneURL: "https://" + host + "/acme/api.git"}
			if _, err := a.Store.InitializeTopicRepositorySource(t.Context(), topic.ID, node.Record.ID, sourceProjectFixture(t, a, topic.Repo), original); err != nil {
				t.Fatal(err)
			}
			retained, err := a.topicRepositorySource(t.Context(), topic, false)
			if err != nil || retained == nil || *retained != original {
				t.Fatalf("retained read: %+v %v", retained, err)
			}
			if lookups.Load() != 0 {
				t.Fatal("retained source refreshed")
			}
			saveSourceCredential(t, a, "token")
			refreshed, err := a.topicRepositorySource(t.Context(), topic, true)
			if err != nil || refreshed == nil || refreshed.SSHCloneURL != "ssh://deploy@ssh."+host+":2222/acme/api.git" || lookups.Load() != 1 {
				t.Fatalf("new boot did not refresh: %+v %v", refreshed, err)
			}
			links, err := a.Store.GithubLinks(t.Context())
			if err != nil || len(links) != 1 {
				t.Fatalf("credentials: %+v %v", links, err)
			}
			if err := a.Store.DeleteGithub(t.Context(), links[0].ID); err != nil {
				t.Fatal(err)
			}
			retained, err = a.topicRepositorySource(t.Context(), topic, true)
			if err != nil || retained == nil || *retained != original {
				t.Fatalf("credential removal lost retained endpoint: %+v %v", retained, err)
			}
			missing := seedSourceTopic(t, a, node, "uninitialized", "acme/api")
			if source, err := a.topicRepositorySource(t.Context(), missing, false); err == nil || source != nil {
				t.Fatalf("known provider project weakened to manual: %+v %v", source, err)
			}
		})
	}
}

func TestReconnectRejectsInvalidRetainedSourceWithoutDiscoveryOrFile(t *testing.T) {
	for _, duringLookup := range []bool{false, true} {
		for _, sandboxed := range []bool{false, true} {
			for _, tc := range []struct{ name, raw string }{
				{"namespace", `{"sshCloneUrl":"git@enterprise.example:other/api.git","httpsCloneUrl":"https://enterprise.example/other/api.git"}`},
				{"syntax", `{`},
				{"field-type", `{"sshCloneUrl":42,"httpsCloneUrl":"https://enterprise.example/acme/api.git"}`},
				{"object-type", `[]`},
			} {
				t.Run(fmt.Sprintf("competing-%t/sandbox-%t/%s", duringLookup, sandboxed, tc.name), func(t *testing.T) {
					d := storetest.New(t)
					db := d.Raw(t)
					// Public writers refuse these declarations. A second SQLite
					// connection supplies the invalid retained-data fixture, either
					// before its first read or after discovery started with no binding.
					writeInvalid := func(ctx context.Context) error {
						_, err := db.ExecContext(ctx, "UPDATE topics SET repository_source_json=? WHERE id='topic'", tc.raw)
						return err
					}
					var providerCalls, fileCalls atomic.Int32
					a, fleet, node := reconciliationAPIOn(t, d, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						providerCalls.Add(1)
						if err := writeInvalid(r.Context()); err != nil {
							t.Error(err)
							w.WriteHeader(http.StatusInternalServerError)
							return
						}
						sourceResponse(t, w, "acme/api", 71)
					}), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.URL.Path != "/topic-lifecycle-inventory" {
							fileCalls.Add(1)
							w.WriteHeader(http.StatusForbidden)
							return
						}
						var query protocol.LifecycleQuery
						if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
							t.Error(err)
						}
						inventory := protocol.LifecycleInventory{}
						for _, topic := range query.Topics {
							if topic.Source != nil {
								t.Error("invalid retained source was replaced with discovery candidate")
							}
							inventory.Reports = append(inventory.Reports, protocol.LifecycleReconcileReport{TopicID: topic.TopicID, Generation: topic.Generation, Daemon: "source-instance", Seq: 1, Evidence: protocol.LifecycleEvidenceReady})
						}
						if err := json.NewEncoder(w).Encode(inventory); err != nil {
							t.Error(err)
						}
					}))
					saveSourceCredential(t, a, "token")
					if sandboxed {
						state, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, ProjectID: sourceProjectFixture(t, a, "acme/api").ProjectID, Repo: "acme/api", Name: "topic", Dir: "/work/topic"}, "prepare-topic", store.ExecutionProfile{})
						if err != nil {
							t.Fatal(err)
						}
						if _, err := a.Store.ApplyLifecycleProgress(t.Context(), "topic", lifecycle.Progress{OperationID: state.Op.ID, Generation: state.Generation, Daemon: "fixture", Seq: 1, Status: lifecycle.StatusSucceeded}, "fixture"); err != nil {
							t.Fatal(err)
						}
					} else {
						seedSourceTopic(t, a, node, "topic", "acme/api")
					}
					if retained, err := a.Store.TopicRepositorySource(t.Context(), "topic"); err != nil || retained != nil {
						t.Fatalf("fixture must start unbound: %+v %v", retained, err)
					}
					if !duringLookup {
						if err := writeInvalid(t.Context()); err != nil {
							t.Fatal(err)
						}
					}
					reconnectWait(t, a, node)
					var wantProvider int32
					if duringLookup {
						wantProvider = 1
					}
					if providerCalls.Load() != wantProvider || fileCalls.Load() != 0 {
						t.Fatalf("invalid retained binding started discovery/file reads: %d/%d, want %d/0", providerCalls.Load(), fileCalls.Load(), wantProvider)
					}
					state, found, err := a.Store.Lifecycle(t.Context(), "topic")
					if err != nil || !found || state.State != lifecycle.StateFailed || state.Failure == nil || state.Failure.Code != "repository_source_unavailable" {
						t.Fatalf("invalid binding failure changed: %+v %v", state, err)
					}
					var unchanged string
					if err := db.QueryRowContext(t.Context(), "SELECT repository_source_json FROM topics WHERE id='topic'").Scan(&unchanged); err != nil || unchanged != tc.raw {
						t.Fatalf("invalid winning binding was overwritten: %s %v", unchanged, err)
					}
					fleet.mu.Lock()
					defer fleet.mu.Unlock()
					if fleet.dropped != 0 || fleet.node.BaseURL == "" {
						t.Fatal("invalid retained declaration disconnected node")
					}
				})
			}
		}
	}
}

func TestReconnectRetainsDiscoveryBeforeInventoryTransportFailure(t *testing.T) {
	var providerCalls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		providerCalls.Add(1)
		if !fail.Load() {
			t.Error("later pass rediscovered initialized source")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		sourceResponse(t, w, "acme/api", 71)
	}), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if err := json.NewEncoder(w).Encode(protocol.LifecycleInventory{}); err != nil {
			t.Error(err)
		}
	}))
	saveSourceCredential(t, a, "token")
	seedSourceTopic(t, a, node, "topic", "acme/api")
	reconnectWait(t, a, node)
	source, err := a.Store.TopicRepositorySource(t.Context(), "topic")
	if err != nil || source == nil {
		t.Fatalf("failed pass lost successful discovery: %+v %v", source, err)
	}
	fleet.mu.Lock()
	if fleet.dropped != 1 {
		t.Error("current inventory transport failure did not disconnect exact connection")
	}
	fleet.node = node
	fleet.mu.Unlock()
	fail.Store(false)
	reconnectWait(t, a, node)
	if providerCalls.Load() != 1 {
		t.Fatalf("discovery calls = %d", providerCalls.Load())
	}
	fleet.mu.Lock()
	defer fleet.mu.Unlock()
	if fleet.dropped != 1 || fleet.node.BaseURL == "" {
		t.Fatal("retained reconnect failed")
	}
}

func TestReconnectRepositorySourceReadFailureStillDisconnects(t *testing.T) {
	d := storetest.New(t)
	var requests atomic.Int32
	unexpected := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	a, fleet, node := reconciliationAPIOn(t, d, unexpected, unexpected)
	seedSourceTopic(t, a, node, "topic", "acme/api")
	db := d.Raw(t)
	// Break only the retained-source query, not topic enumeration, so this
	// proves SQL failures at that read boundary still abort reconciliation.
	if _, err := db.ExecContext(t.Context(), "ALTER TABLE topics RENAME COLUMN repository_source_json TO inaccessible_source"); err != nil {
		t.Fatal(err)
	}
	reconnectWait(t, a, node)
	if requests.Load() != 0 {
		t.Fatalf("store failure continued network work: %d", requests.Load())
	}
	if state, found, err := a.Store.Lifecycle(t.Context(), "topic"); err != nil || !found || state.Failure != nil || state.State != lifecycle.StateReady {
		t.Fatalf("store failure became topic configuration evidence: %+v %v", state, err)
	}
	fleet.mu.Lock()
	defer fleet.mu.Unlock()
	if fleet.dropped != 1 || fleet.node.BaseURL != "" {
		t.Fatal("current-connection store read failure did not disconnect node")
	}
}

func TestReconnectCatchUpStopsBeforeAnotherMoveDelivery(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop-%t", stop), func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var deliveries atomic.Int32
			a, fleet, node := reconciliationAPI(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("retained Move source queried provider") }), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/project-moves" {
					t.Errorf("stale catch-up continued: %s", r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				var command protocol.ProjectMoveCommand
				if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
					t.Error(err)
					return
				}
				if deliveries.Add(1) != 1 {
					t.Error("stale catch-up sent another delivery")
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				if err := json.NewEncoder(w).Encode(protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}); err != nil {
					t.Error(err)
				}
			}))
			for i := range 2 {
				from, to := fmt.Sprintf("old/repo-%d", i), fmt.Sprintf("new/repo-%d", i)
				project := sourceProjectFixture(t, a, from)
				if _, err := a.Store.SetProjectFavorite(t.Context(), project.ProjectID); err != nil {
					t.Fatal(err)
				}
				if err := a.Store.RecordProjectMove(t.Context(), project.ProjectID, to, int64(i+1)); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Store.MoveProject(t.Context(), project.ProjectID, []string{node.Record.ID}, &protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:" + to + ".git", HTTPSCloneURL: "https://enterprise.example/" + to + ".git"}); err != nil {
					t.Fatal(err)
				}
			}
			owed, err := a.Store.OwedProjectMoves(t.Context(), node.Record.ID)
			if err != nil || len(owed) != 2 {
				t.Fatalf("missing catch-up fixture: %+v %v", owed, err)
			}
			registered := make(chan struct{})
			close(registered)
			done := a.NodeConnected(node, registered)
			awaitReconnect(t, started)
			if stop {
				stopped := make(chan struct{})
				go func() { a.Stop(); close(stopped) }()
				awaitReconnect(t, stopped)
			} else {
				fleet.mu.Lock()
				fleet.node.InstanceID = "replacement"
				fleet.mu.Unlock()
				close(release)
			}
			awaitReconnect(t, done)
			if deliveries.Load() != 1 {
				t.Fatalf("Move deliveries = %d", deliveries.Load())
			}
			assertReconnectGateReleased(t, a, node)
		})
	}
}
