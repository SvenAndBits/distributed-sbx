package api_test

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestNetworkSilenceReportRouteRemoved(t *testing.T) {
	h := newHub(t, "")
	response := vaultAPIRequest(t, http.MethodPost, h.reports("unknown").URL+"/topic-network-silence", []byte(`{}`), "")
	vaultAPIDo(t, h.client, response, http.StatusNotFound)
}

func TestProjectSilenceComesFromHubOnlyConfiguration(t *testing.T) {
	h := newHub(t, "")
	node := h.online("a machine", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: false})
	}))
	h.sandboxedTopicOn(node.record.ID, "silence-owned", "work")
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  silence: [.example.com]\n"}); err != nil {
		t.Fatal(err)
	}
	var rules store.NetworkSilenceRules
	h.call(http.MethodGet, h.projectPath("/api/project-network-silence/", "acme/payments-api"), nil, http.StatusOK, &rules)
	if len(rules.Projects) != 1 || len(rules.Projects[0].Rules) != 1 || rules.Projects[0].Rules[0] != ".example.com" {
		t.Fatalf("hub-only silence: %+v", rules)
	}
}

func TestProjectSilenceCachesCheckoutUntilPollButSeesHubEdit(t *testing.T) {
	h := newHub(t, "")
	var pulls atomic.Int32
	node := h.online("a machine", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pulls.Add(1)
		_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: true, Bytes: []byte("network:\n  silence: [.checkout.example.com]\n")})
	}))
	h.sandboxedTopicOn(node.record.ID, "silence-owned", "work")
	read := func() store.NetworkSilenceRules {
		t.Helper()
		var rules store.NetworkSilenceRules
		h.call(http.MethodGet, h.projectPath("/api/project-network-silence/", "acme/payments-api"), nil, http.StatusOK, &rules)
		return rules
	}
	first := read()
	read()
	if pulls.Load() != 1 || len(first.Projects) != 1 || len(first.Projects[0].Rules) != 1 {
		t.Fatalf("poll cache: pulls %d rules %+v", pulls.Load(), first)
	}
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  silence: [.hub.example.com]\n"}); err != nil {
		t.Fatal(err)
	}
	updated := read()
	if pulls.Load() != 2 || len(updated.Projects) != 1 || len(updated.Projects[0].Rules) != 2 {
		t.Fatalf("hub edit invalidation: pulls %d rules %+v", pulls.Load(), updated)
	}
	h.clock(time.Now().Add(2 * time.Minute))
	read()
	if pulls.Load() != 3 {
		t.Fatalf("expired checkout silence was not refreshed: %d pulls", pulls.Load())
	}
}

func TestNetworkSilenceAPIAndSafeProjectBatch(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("offline").ID
	h.sandboxedTopicOn(node, "silence-topic", "silence")
	var rules struct {
		Rules []string `json:"rules"`
	}
	h.call(http.MethodGet, "/api/network-silence", nil, http.StatusOK, &rules)
	if rules.Rules == nil || len(rules.Rules) != 0 {
		t.Fatalf("initial rules: %+v", rules)
	}
	h.call(http.MethodPut, "/api/network-silence", map[string]string{"rule": "TELEMETRY.NPMJS.ORG:0443"}, http.StatusOK, &rules)
	if len(rules.Rules) != 1 || rules.Rules[0] != "telemetry.npmjs.org:443" {
		t.Fatalf("normalized: %+v", rules)
	}
	h.call(http.MethodPut, "/api/network-silence", map[string]string{"rule": "1.2.3.4"}, http.StatusBadRequest, nil)
	if err := h.store.RecordTopicDenials(t.Context(), "silence-topic", []protocol.DeniedHost{
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "registry.npmjs.org", Port: "443", Count: 2, LastSeen: time.Now()},
		{Direction: "egress", Protocol: "tcp", PeerKind: "domain", Peer: "telemetry.npmjs.org", Port: "443", Count: 5, LastSeen: time.Now()},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var project api.ProjectDenialsResponse
	h.call(http.MethodGet, h.projectPath("/api/project-denials/", "acme/payments-api"), nil, http.StatusOK, &project)
	if len(project.Destinations) != 2 {
		t.Fatalf("destinations: %+v", project)
	}
	for _, d := range project.Destinations {
		if d.Peer == "registry.npmjs.org" && d.BatchAllow != "" {
			t.Fatalf("unreachable destination entered batch: %+v", d)
		}
		if d.Peer == "telemetry.npmjs.org" && (len(d.SilenceMatches) != 1 || d.BatchAllow != "") {
			t.Fatalf("silenced batch: %+v", d)
		}
	}
	var topic api.TopicDenialsResponse
	h.call(http.MethodGet, "/api/topics/silence-topic/denials", nil, http.StatusOK, &topic)
	for _, d := range topic.Denials {
		if d.State != "unavailable" || d.SilenceRule != ".npmjs.org:443" || d.BatchAllow != "" {
			t.Fatalf("silence changed policy state: %+v", d)
		}
	}
	h.call(http.MethodDelete, "/api/network-silence", map[string]string{"rule": "telemetry.npmjs.org"}, http.StatusOK, &rules)
	project = api.ProjectDenialsResponse{}
	h.call(http.MethodGet, h.projectPath("/api/project-denials/", "acme/payments-api"), nil, http.StatusOK, &project)
	for _, d := range project.Destinations {
		if d.BatchAllow != "" || len(d.SilenceMatches) != 0 {
			t.Fatalf("removal not reflected: %+v", d)
		}
	}
	var snapshots store.NetworkSilenceRules
	h.call(http.MethodGet, h.projectPath("/api/project-network-silence/", "acme/payments-api"), nil, http.StatusOK, &snapshots)
	if snapshots.Global == nil || snapshots.Projects == nil {
		t.Fatalf("null lists: %+v", snapshots)
	}
}
