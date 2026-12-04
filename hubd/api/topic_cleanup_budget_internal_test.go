package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A node ends a deleted topic's process trees under deadlines that exceed
// nodeTimeout. The hub waits endTimeout for one attempt; a
// shorter wait records a failed attempt while the node keeps ending the
// processes, and the errand stays pending until ForgetRetry has passed.
func TestTopicCleanupRequestHasTheEndBudget(t *testing.T) {
	a, _, node := reconciliationAPI(t, http.NotFoundHandler(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/topic-cleanup" {
			t.Errorf("unexpected node request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var command protocol.CleanupCommand
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(w).Encode(cacheAbsentCleanup(command.TopicID, command.OperationID, command.Generation)); err != nil {
			t.Error(err)
		}
	}))
	var budgets []time.Duration
	a.Client.Transport = requestBudgetTransport{base: a.Client.Transport, observe: func(r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Errorf("%s has no deadline", r.URL.Path)
			return
		}
		budgets = append(budgets, time.Until(deadline))
	}}
	if _, err := a.Store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "topic", NodeID: node.Record.ID, Dir: "/work/api"}, "prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if gone, err := a.Store.ForgetTopic(t.Context(), "topic", node.Record.ID); err != nil || !gone {
		t.Fatalf("delete topic: %v %v", gone, err)
	}
	errand, err := a.Store.Forget(t.Context(), "topic")
	if err != nil || errand.OperationID == "" {
		t.Fatalf("deletion errand = %+v, %v; want an aggregate cleanup operation", errand, err)
	}
	if !a.claim(t.Context(), errand) {
		t.Fatal("could not claim the deletion errand")
	}

	a.settle(t.Context(), node, errand)

	if len(budgets) != 1 || budgets[0] <= nodeTimeout || budgets[0] > endTimeout {
		t.Fatalf("cleanup request budgets = %v, want one within (%v, %v]", budgets, nodeTimeout, endTimeout)
	}
	pending, err := a.Store.PendingForgets(t.Context(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 0 {
		t.Fatalf("deletion backlog = %+v, want the acknowledged cleanup settled", pending)
	}
}
