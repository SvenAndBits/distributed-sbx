package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestLifecycleInventoryBatchesExactBytes(t *testing.T) {
	query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
	for _, id := range []string{"one", "two", "three", "four"} {
		query.Topics = append(query.Topics, protocol.LifecycleTopicQuery{TopicID: id, EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte(strings.Repeat("x", 600<<10)), Dockerfile: &protocol.SandboxDockerfile{Path: "Dockerfile", Bytes: []byte(strings.Repeat("y", 64<<10))}}})
	}
	batches, err := lifecycleInventoryBatches(query)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 {
		t.Fatalf("batches = %d", len(batches))
	}
	count := 0
	for _, batch := range batches {
		encoded, err := json.Marshal(batch)
		if err != nil || len(encoded) > protocol.MaxSandboxCommandBytes {
			t.Fatalf("batch bytes = %d, %v", len(encoded), err)
		}
		for _, topic := range batch.Topics {
			if topic.TopicID != query.Topics[count].TopicID {
				t.Fatal("inventory order changed")
			}
			count++
		}
	}
	if count != len(query.Topics) {
		t.Fatal("inventory entry lost")
	}
	query.Topics[0].EffectiveSandboxConfig.YAML = []byte(strings.Repeat("x", protocol.MaxSandboxCommandBytes))
	if _, err := lifecycleInventoryBatches(query); err == nil || !strings.Contains(err.Error(), "one") {
		t.Fatalf("oversized topic = %v", err)
	}
}

func TestSandboxCommandSerializedLimitPreventsDelivery(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	a := &API{Client: server.Client()}
	node := nodes.Connected{BaseURL: server.URL}
	command := protocol.LifecycleCommand{TopicID: "oversized-topic", OperationID: "oversized-operation", EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte(strings.Repeat("x", protocol.MaxSandboxCommandBytes))}}
	if err := a.sendJSON(t.Context(), node, http.MethodPost, "/topic-lifecycle", command, nil); err == nil || !strings.Contains(err.Error(), "2097152") {
		t.Fatalf("serialized limit = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatal("oversized command reached node")
	}
	command.EffectiveSandboxConfig.YAML = []byte("network: {}")
	if err := a.sendJSON(t.Context(), node, http.MethodPost, "/topic-lifecycle", command, nil); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 1 {
		t.Fatal("bounded command did not reach node")
	}
}

func TestLifecycleInventoryDeliversAndConsumesEachByteBatch(t *testing.T) {
	query := protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{}}
	for _, id := range []string{"one", "two", "three"} {
		query.Topics = append(query.Topics, protocol.LifecycleTopicQuery{TopicID: id, ExpectedBootOperationID: "successful-" + id, EffectiveSandboxConfig: &protocol.EffectiveSandboxConfig{YAML: []byte(strings.Repeat("x", 800<<10))}})
	}
	var delivered atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch protocol.LifecycleQuery
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, protocol.MaxSandboxCommandBytes)).Decode(&batch); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delivered.Add(1)
		answer := protocol.LifecycleInventory{Reports: []protocol.LifecycleReconcileReport{}}
		for _, topic := range batch.Topics {
			if topic.ExpectedBootOperationID != "successful-"+topic.TopicID {
				t.Errorf("byte batch lost runtime owner: %+v", topic)
			}
			answer.Reports = append(answer.Reports, protocol.LifecycleReconcileReport{TopicID: topic.TopicID})
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	consumed := 0
	node := nodes.Connected{BaseURL: server.URL}
	a := &API{Client: server.Client(), Nodes: &reconciliationFleet{node: node}}
	var requestContexts []context.Context
	a.Client.Transport = requestBudgetTransport{base: a.Client.Transport, observe: func(r *http.Request) {
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > nodeTimeout || time.Until(deadline) < nodeTimeout-time.Second {
			t.Errorf("inventory request budget = %v", time.Until(deadline))
		}
		for _, previous := range requestContexts {
			if previous == r.Context() || previous.Err() != context.Canceled {
				t.Error("inventory batches reused or retained the previous request budget")
			}
		}
		requestContexts = append(requestContexts, r.Context())
	}}
	if err := a.sendLifecycleInventory(t.Context(), node, query, func(answer protocol.LifecycleInventory) error {
		if delivered.Load() != int32(consumed+1) {
			t.Fatal("next batch delivered before consuming the previous response")
		}
		if len(answer.Reports) != 1 || answer.Reports[0].TopicID != query.Topics[consumed].TopicID {
			t.Fatalf("batch response = %+v", answer)
		}
		consumed++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if consumed != 3 {
		t.Fatalf("consumed batches = %d", consumed)
	}
}
