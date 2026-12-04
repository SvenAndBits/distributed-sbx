package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestReconnectKeepsAppliedRepositoryAfterMoveUntilFreshRestart(t *testing.T) {
	t.Parallel()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user":
			write(t, w, map[string]string{"login": "operator"})
		case "/repos/acme/payments-api":
			write(t, w, map[string]any{"id": 101, "full_name": "acme/payments-api", "ssh_url": "git@github.com:acme/payments-api.git", "clone_url": "https://github.com/acme/payments-api.git"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(service.Close)
	h := newHub(t, service.URL)
	h.call(http.MethodPut, "/api/github", map[string]string{"token": "ghp_good"}, http.StatusOK, nil)
	machine := &inventoryNode{}
	boots := make(chan protocol.LifecycleCommand, 1)
	node := h.online("moved sandbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/topic-lifecycle" {
			var command protocol.LifecycleCommand
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Error(err)
				return
			}
			boots <- command
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID})
			return
		}
		machine.ServeHTTP(w, r)
	}))
	var accepted protocol.TopicCreateAccepted
	projectID := h.projectID(t, "acme/payments-api")
	h.call(http.MethodPost, "/api/topics", map[string]any{"nodeId": node.record.ID, "projectId": projectID, "name": "retained boot", "dir": "/srv/work"}, http.StatusAccepted, &accepted)
	boot := <-boots
	if boot.Source == nil || boot.Project.Namespace != "acme/payments-api" {
		t.Fatalf("fixture lacks a source-bearing initial boot: %+v", boot)
	}
	sshState, err := h.store.TopicSSHState(t.Context(), boot.TopicID)
	if err != nil || sshState.Pending == nil {
		t.Fatalf("initial boot has no pending SSH application: %+v %v", sshState, err)
	}
	binding := sshState.Pending.Binding
	binding.BootID = "boot_before_move"
	application, err := h.store.AcknowledgeTopicSSH(t.Context(), node.record.ID, boot.TopicID, binding)
	if err != nil || application.Snapshot.Project == nil || !reflect.DeepEqual(*application.Snapshot.Project, boot.Project) || !reflect.DeepEqual(application.Snapshot.Source, boot.Source) {
		t.Fatalf("initial SSH application differs from boot: %+v, %v", application, err)
	}
	if err := h.store.RecordProjectMove(t.Context(), projectID, "acme/moved-payments", 101); err != nil {
		t.Fatal(err)
	}
	currentSource := &protocol.RepositorySource{SSHCloneURL: "ssh://deploy@new-ssh.github.example:2222/acme/moved-payments.git", HTTPSCloneURL: "https://github.com/acme/moved-payments.git"}
	if _, err := h.store.MoveProject(t.Context(), projectID, nil, currentSource); err != nil {
		t.Fatal(err)
	}
	topic, found, err := h.store.FindTopic(t.Context(), boot.TopicID)
	if err != nil || !found || topic.Repo != "acme/moved-payments" {
		t.Fatalf("Move did not update current project: %+v, %v", topic, err)
	}
	checkQuery := func(expected protocol.LifecycleCommand) {
		t.Helper()
		select {
		case <-h.api.NodeConnected(node.connected(), alreadyRegistered()):
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		queries := machine.asked()
		query := queries[len(queries)-1]
		if len(query.Topics) != 1 {
			t.Fatalf("reconnect topic query: %+v", query)
		}
		actual := query.Topics[0]
		if !reflect.DeepEqual(actual.Project, expected.Project) || !reflect.DeepEqual(actual.Source, expected.Source) || actual.Repo != expected.Project.Namespace || actual.ExpectedBootOperationID != expected.OperationID {
			t.Fatalf("query borrowed another boot's repository: %+v, want %+v", actual, expected)
		}
	}
	checkQuery(boot)
	ready, err := h.store.ApplyLifecycleProgress(t.Context(), boot.TopicID, lifecycle.Progress{OperationID: boot.OperationID, Generation: boot.Generation, Daemon: "ins_boot", Seq: 1, Status: lifecycle.StatusSucceeded}, "ins_boot")
	if err != nil {
		t.Fatal(err)
	}
	checkQuery(boot)
	// The store retains only the latest operation row. A failed replacement
	// must still recover the old resource's identity from its SSH application.
	failed, err := h.store.IntendLifecycle(t.Context(), boot.TopicID, lifecycle.KindRestart, "failed_after_move", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = h.store.ApplyLifecycleProgress(t.Context(), boot.TopicID, lifecycle.Progress{OperationID: failed.Op.ID, Generation: failed.Generation, Daemon: "ins_boot", Seq: 1, Status: lifecycle.StatusFailed, Retained: lifecycle.StateStopped, Failure: &lifecycle.Failure{Category: "infrastructure", Code: "boot_failed", Message: "replacement failed"}}, "ins_boot")
	if err != nil {
		t.Fatal(err)
	}
	checkQuery(boot)
	// A subsequent replacement is accepted against the new project. This exact
	// command, not the prior boot's SSH application, must then own reconnect IO.
	restart, err := h.store.IntendLifecycle(t.Context(), boot.TopicID, lifecycle.KindRestart, "restart_after_move", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	project, err := h.store.Project(t.Context(), topic.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	next := boot
	next.OperationID, next.Generation, next.Revision, next.Kind = restart.Op.ID, restart.Generation, restart.Revision, protocol.OperationRestart
	next.Project, next.Repo, next.Source = project.Descriptor, project.Namespace, currentSource
	if _, err := h.store.PinLifecycleCommand(t.Context(), next, nil); err != nil {
		t.Fatal(err)
	}
	checkQuery(next)
}
