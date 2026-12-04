package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestSandboxStorageOperatorAPI(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("offline")
	h.sandboxedTopicOn(node.ID, "storage", "storage")
	var value protocol.TopicSandboxStorage
	h.call("GET", "/api/topics/storage/sandbox-storage", nil, 200, &value)
	if !value.Stale || value.Observation != nil || !value.Desired.Enabled {
		t.Fatalf("initial storage = %+v", value)
	}
	h.call("PATCH", "/api/topics/storage/sandbox-storage", map[string]any{"expectedRevision": value.Revision, "enabled": false}, 200, &value)
	if value.Desired.Enabled || value.Applied != nil || !value.RestartRequired {
		t.Fatalf("saved = %+v", value)
	}
	h.call("PATCH", "/api/topics/storage/sandbox-storage", map[string]any{"expectedRevision": 1, "enabled": true}, 409, nil)
	h.call("POST", "/api/topics/storage/delete-docker-data", map[string]any{"expectedRevision": value.Revision, "confirmVolumeLoss": true}, 400, nil)
	h.call("POST", "/api/topics/storage/force-stop", map[string]any{"expectedRevision": value.Revision}, 400, nil)
	var accepted protocol.TopicLifecycle
	h.call("POST", "/api/topics/storage/delete-docker-data", map[string]any{"expectedRevision": value.Revision, "confirmVolumeLoss": true, "confirmInterruption": true}, 202, &accepted)
	if accepted.Operation == nil || accepted.Operation.Kind != protocol.OperationDeleteDockerData {
		t.Fatalf("purge intent = %+v", accepted)
	}
	h.call("PATCH", "/api/topics/storage/sandbox-storage", map[string]any{"expectedRevision": accepted.Revision, "enabled": true}, 409, nil)
	request, err := http.NewRequestWithContext(t.Context(), "GET", h.url+"/api/topics/storage/sandbox-storage", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated read = %d", response.StatusCode)
	}
}

func TestSandboxStorageDefaultsAndNodeReserveAPI(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("offline")
	var defaults protocol.SandboxDockerSettings
	h.call("GET", "/api/settings/sandbox-storage", nil, 200, &defaults)
	if defaults.Capacities.RootBytes != 8<<30 || defaults.Capacities.WorkingBytes != 32<<30 || defaults.Capacities.VolumeBytes != 8<<30 {
		t.Fatalf("defaults = %+v", defaults)
	}
	defaults.Capacities.RootBytes = 16 << 30
	h.call("PATCH", "/api/settings/sandbox-storage", defaults, 200, nil)
	var reserve protocol.NodeSandboxStorage
	h.call("GET", "/api/nodes/"+node.ID+"/sandbox-storage", nil, 200, &reserve)
	if reserve.HostReserveBytes != 5<<30 {
		t.Fatalf("reserve = %+v", reserve)
	}
	h.call("PATCH", "/api/nodes/"+node.ID+"/sandbox-storage", protocol.NodeSandboxStorage{HostReserveBytes: 7 << 30}, 200, &reserve)
	if reserve.HostReserveBytes != 7<<30 {
		t.Fatalf("saved reserve = %+v", reserve)
	}
	h.call("PATCH", "/api/nodes/"+node.ID+"/sandbox-storage", protocol.NodeSandboxStorage{HostReserveBytes: -1}, 400, nil)
	h.sandboxedTopicOn(node.ID, "storage", "storage")
	command, err := h.store.SandboxStorageCommand(t.Context(), "storage", "opn_seed_storage")
	if err != nil || command == nil || command.Settings != defaults || command.HostReserveBytes != 7<<30 {
		t.Fatalf("accepted command = %+v %v", command, err)
	}
}

func TestSandboxStorageOfflineFilingAndReportOwnership(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("offline")
	h.sandboxedTopicOn(node.ID, "storage", "storage")
	path := "/api/topic-views/" + node.ID + "/storage"
	h.call("PUT", path, map[string]bool{"stopped": true}, 200, nil)
	state, found, err := h.store.Lifecycle(t.Context(), "storage")
	if err != nil || !found || state.Op.Kind != lifecycle.KindSuspend || state.State != lifecycle.StateReady {
		t.Fatalf("offline suspend = %+v %v", state, err)
	}
	// Start while the suspend is still owed fences it with an activation.
	h.call("PUT", path, map[string]bool{"stopped": false}, 200, nil)
	state, _, err = h.store.Lifecycle(t.Context(), "storage")
	if err != nil || state.Op.Kind != lifecycle.KindActivate {
		t.Fatalf("start fence = %+v %v", state, err)
	}
	other := h.enroll("other")
	server := h.reports(other.ID)
	report := protocol.SandboxStorageReport{TopicID: "storage", OperationID: state.Op.ID, Generation: state.Generation, Daemon: "ins_" + other.ID, Seq: 1}
	body, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", server.URL+"/reports/sandbox-storage", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != 404 {
		t.Fatalf("wrong node report = %d", res.StatusCode)
	}
}

// The new-topic dialog's Docker switch. Absent is the hub-wide default the
// storage settings screen owns; a value overrides it for that topic alone, and
// the prepare command the node is handed carries the answer.
func TestCreateTopicDockerOverride(t *testing.T) {
	h := newHub(t, "")
	node := h.enroll("offline")
	create := func(name string, docker *bool) protocol.TopicCreateAccepted {
		h.t.Helper()
		body := map[string]any{
			"nodeId": node.ID, "name": name, "projectId": h.projectID(t, "acme/payments-api"),
			"dir": "/srv/work/" + name,
		}
		if docker != nil {
			body["docker"] = *docker
		}
		var accepted protocol.TopicCreateAccepted
		h.call("POST", "/api/topics", body, 202, &accepted)
		return accepted
	}
	desired := func(topicID string) bool {
		h.t.Helper()
		var value protocol.TopicSandboxStorage
		h.call("GET", "/api/topics/"+topicID+"/sandbox-storage", nil, 200, &value)
		return value.Desired.Enabled
	}
	on, off := true, false

	if !desired(create("seeded", nil).Topic.ID) {
		t.Fatal("a topic that said nothing about Docker did not take the hub default")
	}
	chosenOff := create("chosen-off", &off)
	if desired(chosenOff.Topic.ID) {
		t.Fatal("Docker off at creation was not applied")
	}
	if !desired(create("chosen-on", &on).Topic.ID) {
		t.Fatal("Docker on at creation was not applied")
	}
	command, err := h.store.SandboxStorageCommand(t.Context(), chosenOff.Topic.ID, chosenOff.Lifecycle.Operation.ID)
	if err != nil || command == nil || command.Settings.Enabled {
		t.Fatalf("prepare command for a topic created with Docker off = %+v %v", command, err)
	}

	// The default moves; a topic with no opinion follows it, one with an
	// opinion does not.
	h.call("PATCH", "/api/settings/sandbox-storage", map[string]any{
		"enabled":    false,
		"capacities": protocol.SandboxStorageCapacities{RootBytes: 8 << 30, WorkingBytes: 32 << 30, VolumeBytes: 8 << 30},
	}, 200, nil)
	if desired(create("seeded-off", nil).Topic.ID) {
		t.Fatal("a topic that said nothing about Docker did not follow the new hub default")
	}
	if !desired(create("chosen-on-again", &on).Topic.ID) {
		t.Fatal("Docker on at creation did not override a default that is off")
	}
}
