package api_test

import (
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestFleetHTTPTopicCreationSharesAndRetry(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	node := h.enroll("Fleet executor")
	other := h.enroll("Other executor")
	private, hostKey, _ := newSigningKey(t)
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": 0, "label": "diagnostics", "privateKey": private}, http.StatusOK, &inventory)
	machine := map[string]any{"name": "production-db", "endpoint": "10.20.30.40", "port": 22, "account": "diagnostics", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{node.ID}}
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	machineID := inventory.Machines[0].ID
	request := map[string]any{"requestId": "fleet-create", "nodeId": node.ID, "name": "incident", "fleet": []string{machineID}}
	var accepted protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", request, http.StatusAccepted, &accepted)
	topic := accepted.Topic
	if topic.ID == "" {
		t.Fatal("created topic has no ID")
	}
	var shares api.TopicFleetShares
	h.call(http.MethodGet, "/api/topics/"+topic.ID+"/fleet", nil, http.StatusOK, &shares)
	if len(shares.Shares) != 1 || string(shares.Shares[0].Policy) != "approval" {
		t.Fatalf("initial shares must require approval: %+v", shares)
	}
	h.call(http.MethodPut, "/api/topics/"+topic.ID+"/fleet/"+machineID, map[string]any{"revision": shares.Revision, "policy": "deny"}, http.StatusOK, &shares)
	var retried protocol.TopicCreateAccepted
	h.call(http.MethodPost, "/api/topics", request, http.StatusAccepted, &retried)
	if retried.Topic.ID != topic.ID {
		t.Fatal("retry created another topic")
	}
	h.call(http.MethodGet, "/api/topics/"+topic.ID+"/fleet", nil, http.StatusOK, &shares)
	if len(shares.Shares) != 1 || string(shares.Shares[0].Policy) != "deny" {
		t.Fatal("creation retry overwrote withdrawn access")
	}
	request["fleet"] = []string{}
	h.call(http.MethodPost, "/api/topics", request, http.StatusConflict, nil)
	request["requestId"] = "ineligible-create"
	request["nodeId"] = other.ID
	request["fleet"] = []string{machineID}
	h.call(http.MethodPost, "/api/topics", request, http.StatusForbidden, nil)
	request["requestId"] = "invalid-create"
	request["nodeId"] = node.ID
	request["fleet"] = []string{machineID, machineID}
	h.call(http.MethodPost, "/api/topics", request, http.StatusBadRequest, nil)
}
