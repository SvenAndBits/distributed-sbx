package api_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRepositoryEndpointChangesWaitForRestart(t *testing.T) {
	t.Parallel()
	// The instance's web identity stays fixed while its public SSH endpoint changes.
	before := &protocol.RepositorySource{SSHCloneURL: "ssh://deploy@old.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	after := &protocol.RepositorySource{SSHCloneURL: "ssh://deploy@new.enterprise.example:2200/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	var current atomic.Pointer[protocol.RepositorySource]
	current.Store(before)
	var lookups atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) {
		write(t, w, map[string]any{"id": 12, "login": "operator"})
	})
	repositoryResponse := func(w http.ResponseWriter, _ *http.Request) {
		lookups.Add(1)
		source := current.Load()
		write(t, w, map[string]any{"id": 71, "full_name": "acme/api", "ssh_url": source.SSHCloneURL, "clone_url": source.HTTPSCloneURL})
	}
	mux.HandleFunc("GET /repos/acme/api", repositoryResponse)
	mux.HandleFunc("GET /repositories/71", repositoryResponse)
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)
	h := newHubWith(t, upstream.URL, "https://enterprise.example", "")
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "fixture-token"}, http.StatusOK, nil)
	machine := &inventoryNode{}
	node := h.online("sandbox", machine)
	accepted := h.createTopic(map[string]any{"nodeId": node.record.ID, "projectId": h.projectID(t, "acme/api"), "dir": "/work/api"})
	waitFor(t, "source command", func() bool {
		machine.mu.Lock()
		defer machine.mu.Unlock()
		return len(machine.commands) == 1
	})
	ssh, err := h.store.TopicSSHState(t.Context(), accepted.Topic.ID)
	if err != nil || ssh.Pending == nil || ssh.Pending.Snapshot.Project == nil || ssh.Pending.Snapshot.Project.Provider != "github" || ssh.Pending.Snapshot.Project.Instance != "https://enterprise.example" || ssh.Pending.Snapshot.Project.Namespace != "acme/api" || ssh.Pending.Snapshot.Project.UpstreamID == nil || *ssh.Pending.Snapshot.Project.UpstreamID != 71 || ssh.Pending.Snapshot.Source == nil || *ssh.Pending.Snapshot.Source != *before {
		t.Fatalf("test requires a pinned original source: %+v %v", ssh, err)
	}
	binding := ssh.Pending.Binding
	binding.BootID = "source-boot"
	if _, err := h.store.AcknowledgeTopicSSH(t.Context(), node.record.ID, accepted.Topic.ID, binding); err != nil {
		t.Fatal(err)
	}
	h.settle(node.record.ID, accepted.Topic.ID, accepted.Lifecycle.Operation.ID, accepted.Lifecycle.Operation.Generation)
	initialLookups := lookups.Load()
	current.Store(after)
	state, _, err := h.store.Lifecycle(t.Context(), accepted.Topic.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The 204 means the node already accepted the Restart. A background drain
	// can deliver the same pending operation again before the acceptance is
	// recorded, so the node may hold it twice; redelivery is idempotent.
	h.call(http.MethodPost, "/api/topics/"+accepted.Topic.ID+"/reset", map[string]any{"mode": "soft", "expectedRevision": state.Revision}, http.StatusNoContent, nil)
	commands := machine.caught()
	at := slices.IndexFunc(commands, func(c protocol.LifecycleCommand) bool { return c.Kind == protocol.OperationRestart })
	if at < 0 {
		t.Fatalf("the node did not receive the Restart: %+v", commands)
	}
	restart := commands[at]
	if restart.Source == nil || *restart.Source != *after || lookups.Load() <= initialLookups {
		t.Fatalf("Restart did not capture the current provider endpoint: %+v", restart.Source)
	}
	pinned, err := h.store.TopicSSHState(t.Context(), accepted.Topic.ID)
	if err != nil || pinned.Pending == nil || pinned.Applied == nil || *pinned.Pending.Snapshot.Source != *after || *pinned.Applied.Snapshot.Source != *before {
		t.Fatalf("Restart changed the retained applied source: %+v %v", pinned, err)
	}
}
