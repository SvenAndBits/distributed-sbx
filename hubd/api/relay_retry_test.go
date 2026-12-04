package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRelayRetryIsRevisionFencedAndCannotWakeStoppedSandbox(t *testing.T) {
	h := newRelayHub(t)
	commands := make(chan protocol.LifecycleCommand, 1)
	inventory := &inventoryNode{}
	machine := h.online("relay node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/topic-lifecycle" {
			var command protocol.LifecycleCommand
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if err := json.NewEncoder(w).Encode(protocol.LifecycleCommandAccepted{TopicID: command.TopicID, OperationID: command.OperationID}); err != nil {
				t.Error(err)
			}
			commands <- command
			return
		}
		inventory.ServeHTTP(w, r)
	}))
	ctx := t.Context()
	const topic = "tpc_0123456789abcdef"
	instance := machine.connected().InstanceID
	created, err := h.store.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: machine.record.ID, Name: "relay", NameSource: store.NameDefault, ProjectID: h.projectID(t, "owner/repo"), Repo: "owner/repo", Dir: "/work/repo"}, "op_prepare", store.ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.store.PinLifecycleCommand(ctx, protocol.LifecycleCommand{TopicID: topic, OperationID: created.Op.ID, Kind: protocol.OperationPrepare, Generation: 1, Relay: &protocol.RelayAuthority{Authority: "relay.localhost:31000", Scheme: "http"}, RelayLeases: []protocol.RelayLeaseBoot{{Key: "app", Subdomain: "app", Port: 3000}}}, []protocol.RelayLeaseDeclaration{{Key: "app", Subdomain: "app", Port: 3000}})
	if err != nil {
		t.Fatal(err)
	}
	ready, err := h.store.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: created.Op.ID, Generation: 1, Daemon: instance, Seq: 1, Status: lifecycle.StatusSucceeded, RelayProxy: &protocol.RelayProxyStatus{Error: "port conflict"}}, instance)
	if err != nil {
		t.Fatal(err)
	}
	type retry struct {
		ExpectedRevision uint64 `json:"expectedRevision"`
	}
	path := "/api/topics/" + topic + "/relay/retry"
	h.call(http.MethodPost, path, retry{ready.Revision - 1}, http.StatusConflict, nil)
	var accepted protocol.TopicLifecycle
	h.call(http.MethodPost, path, retry{ready.Revision}, http.StatusAccepted, &accepted)
	if accepted.State != protocol.LifecycleReady || accepted.Operation.Kind != protocol.OperationRearmRelay {
		t.Fatalf("retry replaced environment: %+v", accepted)
	}
	select {
	case command := <-commands:
		if command.Kind != protocol.OperationRearmRelay || command.Relay.Authority != "relay.localhost:31000" {
			t.Fatalf("wrong retry command: %+v", command)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("retry was not delivered")
	}
	h.call(http.MethodPost, path, retry{accepted.Revision}, http.StatusConflict, nil)
	done, err := h.store.ApplyLifecycleProgress(ctx, topic, lifecycle.Progress{OperationID: accepted.Operation.ID, Generation: 1, Daemon: instance, Seq: 1, Status: lifecycle.StatusSucceeded, RelayProxy: &protocol.RelayProxyStatus{Up: true, Port: 31000}}, instance)
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := h.store.ApplyLifecycleIdleStop(ctx, topic, instance, done.Op.ID, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodPost, path, retry{stopped.Revision}, http.StatusConflict, nil)
}
