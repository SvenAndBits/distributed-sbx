package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dnode "github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func repositoryReviewHub(t *testing.T) (*hub, *atomic.Pointer[protocol.RepositorySource]) {
	t.Helper()
	current := &atomic.Pointer[protocol.RepositorySource]{}
	current.Store(&protocol.RepositorySource{SSHCloneURL: "ssh://deploy@enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		write(t, w, map[string]any{"id": 12, "login": "operator"})
	})
	repository := func(w http.ResponseWriter, _ *http.Request) {
		source := current.Load()
		_, repo, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		write(t, w, map[string]any{"id": 71, "full_name": repo, "ssh_url": source.SSHCloneURL, "clone_url": source.HTTPSCloneURL})
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}", repository)
	mux.HandleFunc("GET /repositories/71", repository)
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)
	h := newHubWith(t, upstream.URL, "https://enterprise.example", "")
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "review-fixture"}, http.StatusOK, nil)
	return h, current
}

func removeReviewCredentials(t *testing.T, h *hub) {
	t.Helper()
	links, err := h.store.GithubLinks(t.Context())
	if err != nil || len(links) != 1 {
		t.Fatalf("test requires one removable provider credential: %+v %v", links, err)
	}
	if err := h.store.DeleteGithub(t.Context(), links[0].ID); err != nil {
		t.Fatal(err)
	}
}

func repositoryReviewGit(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRepositoryBindingSurvivesCredentialRemovalWithoutAnAuthenticationKey(t *testing.T) {
	for _, mode := range []string{"soft", "hard"} {
		t.Run(mode, func(t *testing.T) {
			checkRepositoryBindingAfterCredentialRemoval(t, mode, false)
		})
	}
}

func TestRepositoryBindingSurvivesDuplicateResetDelivery(t *testing.T) {
	for _, mode := range []string{"soft", "hard"} {
		t.Run(mode, func(t *testing.T) {
			checkRepositoryBindingAfterCredentialRemoval(t, mode, true)
		})
	}
}

func checkRepositoryBindingAfterCredentialRemoval(t *testing.T, mode string, duplicate bool) {
	t.Helper()
	h, provider := repositoryReviewHub(t)
	machine := &inventoryNode{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	redelivered := make(chan struct{})
	var resets atomic.Int32
	node := h.online("sandbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !duplicate || r.URL.Path != "/topic-lifecycle" {
			machine.ServeHTTP(w, r)
			return
		}
		// Record the command before withholding its ACK, just as the node
		// takes custody before responding. Only reset ACKs are delayed.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var command protocol.LifecycleCommand
		if err := json.Unmarshal(body, &command); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		ack := httptest.NewRecorder()
		machine.ServeHTTP(ack, r)
		if command.Kind == protocol.OperationRestart || command.Kind == protocol.OperationRecreate {
			switch resets.Add(1) {
			case 1:
				wait, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				h.api.KickDrain(ctx)
				select {
				case <-redelivered:
				case <-wait.Done():
					t.Error("reset was not redelivered before its first ACK")
				}
			case 2:
				close(redelivered)
			}
		}
		for key, values := range ack.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(ack.Code)
		if _, err := w.Write(ack.Body.Bytes()); err != nil {
			t.Error(err)
		}
	}))
	accepted := h.createTopic(map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"})
	waitFor(t, "bound preparation", func() bool {
		machine.mu.Lock()
		defer machine.mu.Unlock()
		for _, command := range machine.commands {
			if command.OperationID == accepted.Lifecycle.Operation.ID {
				return true
			}
		}
		return false
	})
	public, err := h.store.TopicSSHState(t.Context(), accepted.Topic.ID)
	if err != nil || public.Pending == nil || public.Pending.Snapshot.Source == nil || public.Pending.Snapshot.AuthenticationKeyID != "" {
		t.Fatalf("test requires a source-bound boot with no authentication key: %+v %v", public, err)
	}
	h.settle(node.record.ID, accepted.Topic.ID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Operation.Generation)
	removeReviewCredentials(t, h)
	state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPost, "/api/topics/"+accepted.Topic.ID+"/reset", map[string]any{"mode": mode, "expectedRevision": state.Revision}, http.StatusNoContent, nil)
	reset, found, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
	if err != nil || !found || reset.Op == nil || reset.Op.ID == accepted.Lifecycle.Operation.ID {
		t.Fatalf("test requires a new durable reset operation: %+v %v", reset, err)
	}
	wantKind := protocol.OperationRestart
	if mode == "hard" {
		wantKind = protocol.OperationRecreate
	}
	machine.mu.Lock()
	defer machine.mu.Unlock()
	deliveries := 0
	for _, command := range machine.commands {
		if command.OperationID != accepted.Lifecycle.Operation.ID && command.OperationID != reset.Op.ID {
			t.Fatalf("unexpected lifecycle operation: %+v", command)
		}
		want := protocol.OperationPrepare
		if command.OperationID == reset.Op.ID {
			want = wantKind
			deliveries++
		}
		if command.Kind != want || command.TopicID != accepted.Topic.ID || command.Source == nil || *command.Source != *provider.Load() {
			t.Fatalf("operation lost kind, topic or checkout provenance: %+v", command)
		}
	}
	if deliveries == 0 || (duplicate && deliveries < 2) {
		t.Fatalf("reset deliveries = %d, duplicate required = %v", deliveries, duplicate)
	}
	retained, err := h.store.TopicRepositorySource(t.Context(), accepted.Topic.ID)
	if err != nil || retained == nil || *retained != *provider.Load() {
		t.Fatalf("reset lost durable binding: %+v %v", retained, err)
	}
}

func TestRepositoryKnownProviderProjectCannotBecomeManualWithoutCredentials(t *testing.T) {
	h, _ := repositoryReviewHub(t)
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/api")); err != nil {
		t.Fatal(err)
	}
	if err := h.store.RecordUpstreamID(t.Context(), h.projectID(t, "acme/api"), 71); err != nil {
		t.Fatalf("test requires a known provider project: %v", err)
	}
	removeReviewCredentials(t, h)
	catcher := &commandCatcher{}
	node := h.online("host", catcher)
	accepted := h.createTopic(map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"})
	waitFor(t, "missing source authority failure", func() bool {
		state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
		if err != nil {
			t.Fatal(err)
		}
		return state.Op != nil && state.Op.Failure != nil && state.Op.Failure.Code == "repository_source_unavailable"
	})
	if len(catcher.caught()) != 0 {
		t.Fatal("known provider project was delivered as an unbound manual topic")
	}
}

func TestRepositoryStopDoesNotReadForeignCheckoutConfiguration(t *testing.T) {
	for _, action := range []string{"suspend", "force-stop"} {
		t.Run(action, func(t *testing.T) {
			h, provider := repositoryReviewHub(t)
			machine := &inventoryNode{}
			root := t.TempDir()
			dir := filepath.Join(root, "api")
			repositoryReviewGit(t, "init", dir)
			repositoryReviewGit(t, "-C", dir, "remote", "add", "origin", provider.Load().SSHCloneURL)
			if err := os.Mkdir(filepath.Join(dir, ".distributed"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, ".distributed", "sandbox.yaml"), []byte("network: {}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			files := &dnode.Node{}
			files.UseProjects(&projects.Checkout{Dir: root})
			var foreign atomic.Bool
			var reads atomic.Int32
			node := h.online("sandbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/sandbox-file") {
					if foreign.Load() {
						reads.Add(1)
					}
					var source *protocol.RepositorySource
					if r.URL.Query().Has("sshCloneUrl") {
						source = &protocol.RepositorySource{SSHCloneURL: r.URL.Query().Get("sshCloneUrl"), HTTPSCloneURL: r.URL.Query().Get("httpsCloneUrl")}
					}
					file, err := files.SandboxFile(r.Context(), r.PathValue("topicId"), dir, protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"}, source)
					if err != nil {
						http.Error(w, err.Error(), http.StatusForbidden)
						return
					}
					write(t, w, file)
					return
				}
				machine.ServeHTTP(w, r)
			}))
			accepted := h.createTopic(map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": dir})
			waitFor(t, "preparation delivered", func() bool {
				machine.mu.Lock()
				defer machine.mu.Unlock()
				return len(machine.commands) == 1
			})
			h.settle(node.record.ID, accepted.Topic.ID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Operation.Generation)
			repositoryReviewGit(t, "-C", dir, "remote", "set-url", "origin", "ssh://deploy@foreign.example:2222/acme/api.git")
			if _, err := files.SandboxFile(t.Context(), accepted.Topic.ID, dir, protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"}, provider.Load()); err == nil {
				t.Fatal("test requires an actual foreign same-path origin rejected by bound reads")
			}
			foreign.Store(true)
			removeReviewCredentials(t, h)
			state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
			if err != nil {
				t.Fatal(err)
			}
			h.call(http.MethodPost, "/api/topics/"+accepted.Topic.ID+"/"+action, map[string]any{"expectedRevision": state.Revision, "confirmUncleanShutdown": action == "force-stop"}, http.StatusAccepted, nil)
			waitFor(t, "stop delivered without configuration", func() bool {
				machine.mu.Lock()
				defer machine.mu.Unlock()
				return len(machine.commands) == 2
			})
			if reads.Load() != 0 {
				t.Fatal("stop attempted to read a foreign checkout")
			}
			machine.mu.Lock()
			command := machine.commands[1]
			machine.mu.Unlock()
			if command.EffectiveSandboxConfig != nil {
				t.Fatal("stop carried mutable checkout configuration")
			}
		})
	}
}
