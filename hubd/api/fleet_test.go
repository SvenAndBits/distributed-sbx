package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestLabelFleetMachineHTTP(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "Labels"}, http.StatusOK, &inventory)
	node := h.enroll("Label executor")
	h.topicOn(node.ID, "label-topic", "Labels")
	_, hostKey, _ := newSigningKey(t)
	for _, name := range []string{"production", "backup"} {
		h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": map[string]any{
			"name": name, "endpoint": "example.com", "port": 2222, "account": "deploy", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{node.ID}, "aliases": []string{name + "-alias"},
		}}, http.StatusOK, &inventory)
	}
	before := inventory.Machines[slices.IndexFunc(inventory.Machines, func(m api.FleetMachine) bool { return m.Name == "production" })]
	id := before.ID
	h.call(http.MethodPut, "/api/topics/label-topic/fleet/"+id, map[string]any{"revision": inventory.Revision, "policy": "approval"}, http.StatusOK, nil)
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	db := h.database.Raw(t)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO fleet_permits(topic_id,machine_id,kind) VALUES('label-topic',?,'topic')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO fleet_pending_requests(id,topic_id,machine_id,node_id,connection_id,expires_at) VALUES('request','label-topic',?,?,'connection','2099-01-01T00:00:00.000Z')`, id, node.ID); err != nil {
		t.Fatal(err)
	}
	path := "/api/fleet/machines/" + id
	var seededPermits, seededPending int
	if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM fleet_permits WHERE machine_id=?), (SELECT count(*) FROM fleet_pending_requests WHERE machine_id=?)`, id, id).Scan(&seededPermits, &seededPending); err != nil {
		t.Fatal(err)
	}
	if seededPermits != 1 || seededPending != 1 {
		t.Fatalf("approval seed: permits=%d pending=%d", seededPermits, seededPending)
	}
	for _, missing := range []string{"revision", "aliases", "description"} {
		for _, null := range []bool{false, true} {
			body := map[string]any{"revision": inventory.Revision, "aliases": []string{}, "description": ""}
			if null {
				body[missing] = nil
			} else {
				delete(body, missing)
			}
			h.call(http.MethodPatch, path, body, http.StatusBadRequest, nil)
		}
	}
	for _, field := range []string{"name", "endpoint", "port", "account", "credentialId", "hostKey", "nodeIds"} {
		body := map[string]any{"revision": inventory.Revision, "aliases": []string{}, "description": "", field: "replacement"}
		h.call(http.MethodPatch, path, body, http.StatusBadRequest, nil)
	}
	for _, tc := range []struct {
		aliases     []string
		description string
		status      int
	}{
		{[]string{"BACKUP"}, "", http.StatusConflict},
		{[]string{"BACKUP-ALIAS"}, "", http.StatusConflict},
		{[]string{"PRODUCTION"}, "", http.StatusConflict},
		{[]string{"dup", "DUP"}, "", http.StatusConflict},
		{[]string{"bad\n"}, "", http.StatusBadRequest},
		{[]string{}, "bad\n", http.StatusBadRequest},
		{make([]string, store.FleetAliasCountLimit+1), "", http.StatusBadRequest},
		{[]string{strings.Repeat("x", store.FleetAliasBytesLimit+1)}, "", http.StatusBadRequest},
		{[]string{}, strings.Repeat("x", store.FleetDescriptionBytesLimit+1), http.StatusBadRequest},
	} {
		h.call(http.MethodPatch, path, map[string]any{"revision": inventory.Revision, "aliases": tc.aliases, "description": tc.description}, tc.status, nil)
	}
	h.call(http.MethodPatch, "/api/fleet/machines/missing", map[string]any{"revision": inventory.Revision, "aliases": []string{}, "description": ""}, http.StatusNotFound, nil)
	var response map[string]json.RawMessage
	h.call(http.MethodPatch, path, map[string]any{"revision": inventory.Revision, "aliases": []string{" DB "}, "description": "Primary database"}, http.StatusOK, &response)
	var revision uint64
	if err := json.Unmarshal(response["revision"], &revision); err != nil {
		t.Fatal(err)
	}
	if len(response) != 1 || revision != inventory.Revision+1 {
		t.Fatalf("label response: %s, previous revision %d", response, inventory.Revision)
	}
	var problem struct {
		Error    string
		Conflict string
	}
	h.call(http.MethodPatch, path, map[string]any{"revision": inventory.Revision, "aliases": []string{}, "description": ""}, http.StatusConflict, &problem)
	if problem.Conflict != "revision" || problem.Error != "Fleet changed; refresh before saving" {
		t.Fatalf("stale refusal: %+v", problem)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	after := inventory.Machines[slices.IndexFunc(inventory.Machines, func(m api.FleetMachine) bool { return m.ID == id })]
	if !slices.Equal(after.Aliases, []string{"DB"}) || after.Description != "Primary database" || inventory.Revision != revision {
		t.Fatalf("saved labels: %+v", after)
	}
	after.Aliases, after.Description = before.Aliases, before.Description
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("non-label fields changed: before %+v, after %+v", before, after)
	}
	var permits, pending int
	if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM fleet_permits WHERE machine_id=?), (SELECT count(*) FROM fleet_pending_requests WHERE machine_id=?)`, id, id).Scan(&permits, &pending); err != nil {
		t.Fatal(err)
	}
	if permits != 1 || pending != 1 {
		t.Fatalf("approval state changed: permits=%d pending=%d", permits, pending)
	}
	h.call(http.MethodPatch, path, map[string]any{"revision": revision, "aliases": []string{}, "description": ""}, http.StatusOK, nil)
}

func TestMCPLabelFleetMachineOutsideCallerShares(t *testing.T) {
	t.Parallel()
	// This exercises real HTTP, MCP dispatch and SQLite. No new node/guest transport
	// is introduced, so a separate multi-process end-to-end test is unnecessary.
	h := newHub(t, "")
	node := h.online("MCP caller", http.NotFoundHandler())
	h.sandboxedTopicOn(node.record.ID, "top_labels", "Labels")
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_labels", true); err != nil {
		t.Fatal(err)
	}
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "Labels"}, http.StatusOK, &inventory)
	_, hostKey, _ := newSigningKey(t)
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": map[string]any{
		"name": "unshared", "endpoint": "example.com", "port": 22, "account": "deploy", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey,
	}}, http.StatusOK, &inventory)
	before := inventory.Machines[0]
	server := h.reports(node.record.ID)
	call := func(name string, args map[string]any) string {
		t.Helper()
		var result mcpTestResult
		nodeCall(t, server.URL, http.MethodPost, "/mcp/calls", map[string]any{"topicId": "top_labels", "name": name, "arguments": args}, http.StatusOK, &result)
		if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" {
			t.Fatalf("%s result: %+v", name, result)
		}
		return result.Content[0].Text
	}
	var shares api.TopicFleetShares
	if err := json.Unmarshal([]byte(call("get_topic_fleet", map[string]any{})), &shares); err != nil {
		t.Fatal(err)
	}
	if len(shares.Shares) != 0 || shares.Revision != inventory.Revision {
		t.Fatalf("caller should have no shares: %+v", shares)
	}
	var response map[string]uint64
	if err := json.Unmarshal([]byte(call("label_fleet_machine", map[string]any{"machineId": before.ID, "revision": shares.Revision, "aliases": []string{"database"}, "description": "Primary database"})), &response); err != nil {
		t.Fatal(err)
	}
	if len(response) != 1 || response["revision"] != shares.Revision+1 {
		t.Fatalf("label response: %+v", response)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	after := inventory.Machines[0]
	if !slices.Equal(after.Aliases, []string{"database"}) || after.Description != "Primary database" {
		t.Fatalf("MCP labels not saved: %+v", after)
	}
	after.Aliases, after.Description = before.Aliases, before.Description
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("MCP changed non-label fields: before %+v, after %+v", before, after)
	}
}

func TestFleetMachineLabelsHTTP(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "Labels"}, http.StatusOK, &inventory)
	_, hostKey, _ := newSigningKey(t)
	machine := map[string]any{"name": "production", "endpoint": "example.com", "port": 22, "account": "deploy", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{}, "aliases": []string{" DB "}, "description": "Primary database"}
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	id := inventory.Machines[0].ID
	if !slices.Equal(inventory.Machines[0].Aliases, []string{"DB"}) || inventory.Machines[0].Description != "Primary database" {
		t.Fatalf("create labels: %+v", inventory)
	}
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, tc := range []struct {
			name        string
			aliases     []string
			description string
			status      int
			message     string
		}{
			{"secondary", []string{"PRODUCTION"}, "", http.StatusConflict, "production"},
			{"secondary", []string{"db"}, "", http.StatusConflict, "production"},
			{"dB", nil, "", http.StatusConflict, "production"},
			{"secondary", []string{"SECONDARY"}, "", http.StatusConflict, "secondary"},
			{"secondary", []string{"dup", "DUP"}, "", http.StatusConflict, "secondary"},
			{"secondary", []string{" "}, "", http.StatusBadRequest, fmt.Sprint(store.FleetAliasBytesLimit)},
			{"secondary", []string{strings.Repeat("x", store.FleetAliasBytesLimit+1)}, "", http.StatusBadRequest, fmt.Sprint(store.FleetAliasBytesLimit)},
			{"secondary", make([]string, store.FleetAliasCountLimit+1), "", http.StatusBadRequest, fmt.Sprint(store.FleetAliasCountLimit)},
			{"secondary", []string{"db\n"}, "", http.StatusBadRequest, "control"},
			{"secondary", []string{"db\x00"}, "", http.StatusBadRequest, "control"},
			{"secondary", nil, strings.Repeat("x", store.FleetDescriptionBytesLimit+1), http.StatusBadRequest, fmt.Sprint(store.FleetDescriptionBytesLimit)},
			{"secondary", nil, "description\n", http.StatusBadRequest, "control"},
			{"secondary", nil, "description\x7f", http.StatusBadRequest, "control"},
		} {
			// Updating a separate machine exercises collisions against the same saved inventory.
			var updateID string
			if method == http.MethodPut {
				machine["name"], machine["aliases"], machine["description"] = "temporary", []string{}, ""
				h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
				for _, saved := range inventory.Machines {
					if saved.Name == "temporary" {
						updateID = saved.ID
					}
				}
				if updateID == "" {
					t.Fatal("update machine not created")
				}
			}
			machine["name"], machine["aliases"], machine["description"] = tc.name, tc.aliases, tc.description
			path := "/api/fleet/machines"
			if method == http.MethodPut {
				path += "/" + updateID
			}
			var problem struct {
				Error string `json:"error"`
			}
			h.call(method, path, map[string]any{"revision": inventory.Revision, "machine": machine}, tc.status, &problem)
			if !strings.Contains(problem.Error, tc.message) {
				t.Fatalf("%s %+v: %q", method, tc, problem.Error)
			}
			if method == http.MethodPut {
				h.call(http.MethodDelete, path, map[string]any{"revision": inventory.Revision}, http.StatusOK, &inventory)
			}
		}
	}
	machine["name"], machine["aliases"], machine["description"] = "production", []string{"Main DB"}, "Updated description"
	h.call(http.MethodPut, "/api/fleet/machines/"+id, map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	if !slices.Equal(inventory.Machines[0].Aliases, []string{"Main DB"}) || inventory.Machines[0].Description != "Updated description" {
		t.Fatalf("updated labels: %+v", inventory)
	}
}

func TestFleetMachineLabelOnlyPUTKeepsAccess(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "Labels"}, http.StatusOK, &inventory)
	_, hostKey, _ := newSigningKey(t)
	node := h.enroll("Label executor")
	if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: "label-topic", NodeID: node.ID, Name: "Labels", Dir: "/work"}, "label-prepare", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	machine := map[string]any{"name": "production", "endpoint": "example.com", "port": 22, "account": "deploy", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{node.ID}}
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	id := inventory.Machines[0].ID
	db := h.database.Raw(t)
	if _, err := h.store.SetTopicFleetShare(t.Context(), inventory.Revision, "label-topic", id, store.FleetApproval); err != nil {
		t.Fatal(err)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	assertAccess := func(want int) {
		t.Helper()
		var permits, pending int
		if err := db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM fleet_permits WHERE machine_id=?), (SELECT count(*) FROM fleet_pending_requests WHERE machine_id=?)`, id, id).Scan(&permits, &pending); err != nil {
			t.Fatal(err)
		}
		if permits != want || pending != want {
			t.Fatalf("access: permits=%d pending=%d, want %d", permits, pending, want)
		}
	}
	for _, field := range []string{"labels", "endpoint", "name"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO fleet_permits(topic_id,machine_id,kind) VALUES('label-topic',?,'topic')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO fleet_pending_requests(id,topic_id,machine_id,node_id,connection_id,expires_at) VALUES('request','label-topic',?,?,'connection','2099-01-01T00:00:00.000Z')`, id, node.ID); err != nil {
			t.Fatal(err)
		}
		assertAccess(1)
		switch field {
		case "labels":
			machine["aliases"], machine["description"] = []string{"db"}, "Primary database"
		case "endpoint":
			machine["endpoint"] = "other.example.com"
		case "name":
			machine["name"] = "renamed"
		}
		h.call(http.MethodPut, "/api/fleet/machines/"+id, map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
		if field == "labels" {
			assertAccess(1)
			// Reset only the test seed before testing invalidating edits.
			if _, err := db.ExecContext(t.Context(), `DELETE FROM fleet_permits WHERE machine_id=?`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), `DELETE FROM fleet_pending_requests WHERE machine_id=?`, id); err != nil {
				t.Fatal(err)
			}
		} else {
			assertAccess(0)
		}
	}
}

func TestFleetMachineUnmappedFailureIsServerError(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	_, hostKey, _ := newSigningKey(t)
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "Failure test"}, http.StatusOK, &inventory)
	db := h.database.Raw(t)
	if _, err := db.ExecContext(t.Context(), `CREATE TRIGGER refuse_fleet_machine BEFORE INSERT ON fleet_machines BEGIN SELECT RAISE(ABORT,'fixture write failure'); END`); err != nil {
		t.Fatal(err)
	}
	var problem struct {
		Error string `json:"error"`
	}
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": map[string]any{"name": "production", "endpoint": "example.com", "port": 22, "account": "deploy", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "aliases": []string{"database"}, "description": "Primary"}}, http.StatusInternalServerError, &problem)
	if problem.Error != "Fleet operation failed" {
		t.Fatalf("unmapped failure: %q", problem.Error)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	if inventory.Revision != 1 || len(inventory.Machines) != 0 {
		t.Fatalf("failed write changed inventory: %+v", inventory)
	}
}

func TestFleetInventoryAndSharesHTTP(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var inventory api.FleetInventory
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	if inventory.Revision != 0 || inventory.Credentials == nil || inventory.Machines == nil || len(inventory.Machines) != 0 {
		t.Fatalf("unexpected fresh inventory: %+v", inventory)
	}
	private, _, _ := newSigningKey(t)
	_, hostKey, _ := newSigningKey(t)
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": inventory.Revision, "label": "diagnostics", "privateKey": private, "passphrase": ""}, http.StatusOK, &inventory)
	if len(inventory.Credentials) != 1 || inventory.Revision != 1 {
		t.Fatalf("credential not imported: %+v", inventory)
	}
	credentialID := inventory.Credentials[0].ID
	node := h.enroll("Fleet owner")
	machine := map[string]any{"name": "production-db", "endpoint": "10.20.30.40", "port": 22, "account": "diagnostics", "credentialId": credentialID, "hostKey": hostKey, "nodeIds": []string{node.ID}}
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	if len(inventory.Machines) != 1 || inventory.Machines[0].Name != "production-db" || inventory.Machines[0].Endpoint != "10.20.30.40" {
		t.Fatalf("machine not saved: %+v", inventory)
	}
	machineID := inventory.Machines[0].ID
	publicJSON, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(publicJSON), "PRIVATE KEY") || strings.Contains(string(publicJSON), "passphrase") || strings.Contains(string(publicJSON), `"policy"`) {
		t.Fatalf("inventory exposed private fields or machine policy: %s", publicJSON)
	}
	for _, topic := range []string{"fleet-first", "fleet-second"} {
		if _, err := h.store.CreateTopicLifecycle(t.Context(), store.Topic{ID: topic, NodeID: node.ID, Name: topic, Dir: "/work"}, topic+"-operation", store.ExecutionProfile{}); err != nil {
			t.Fatal(err)
		}
	}
	var shares api.TopicFleetShares
	h.call(http.MethodGet, "/api/topics/fleet-first/fleet", nil, http.StatusOK, &shares)
	if shares.Shares == nil || len(shares.Shares) != 0 || shares.Revision != inventory.Revision {
		t.Fatalf("missing shares must deny: %+v", shares)
	}
	h.call(http.MethodPut, "/api/topics/fleet-first/fleet/"+machineID, map[string]any{"revision": shares.Revision, "policy": "approval"}, http.StatusOK, &shares)
	if len(shares.Shares) != 1 || shares.Shares[0].Policy != store.FleetApproval {
		t.Fatalf("topic share missing: %+v", shares)
	}
	h.call(http.MethodGet, "/api/topics/fleet-second/fleet", nil, http.StatusOK, &shares)
	if len(shares.Shares) != 0 {
		t.Fatalf("policy leaked to another topic: %+v", shares)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	h.call(http.MethodDelete, "/api/fleet/credentials/"+credentialID, map[string]any{"revision": inventory.Revision}, http.StatusConflict, nil)
	machine["endpoint"] = "2001:db8::2"
	machine["port"] = 2222
	h.call(http.MethodPut, "/api/fleet/machines/"+machineID, map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusOK, &inventory)
	if inventory.Machines[0].Endpoint != "2001:db8::2" || inventory.Machines[0].Port != 2222 {
		t.Fatalf("IPv6 edit not stored: %+v", inventory)
	}
	h.call(http.MethodDelete, "/api/fleet/machines/"+machineID, map[string]any{"revision": inventory.Revision}, http.StatusOK, &inventory)
	h.call(http.MethodGet, "/api/topics/fleet-first/fleet", nil, http.StatusOK, &shares)
	if len(shares.Shares) != 0 {
		t.Fatalf("removed machine retained shares: %+v", shares)
	}
	h.call(http.MethodDelete, "/api/fleet/credentials/"+credentialID, map[string]any{"revision": inventory.Revision}, http.StatusOK, &inventory)
	if len(inventory.Machines) != 0 || len(inventory.Credentials) != 0 {
		t.Fatalf("entries not removed: %+v", inventory)
	}
}

func TestFleetHTTPRejectsInvalidInputAndStaleChanges(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	private, _, _ := newSigningKey(t)
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"label": "missing revision", "privateKey": private}, http.StatusBadRequest, nil)
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": 0, "label": "diagnostics", "privateKey": private}, http.StatusOK, &inventory)
	var conflict struct {
		Conflict string `json:"conflict"`
	}
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": 0, "label": "stale", "privateKey": private}, http.StatusConflict, &conflict)
	if conflict.Conflict != "revision" {
		t.Fatalf("stale revision not distinguished: %+v", conflict)
	}
	conflict.Conflict = ""
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": inventory.Revision, "label": "duplicate", "privateKey": private}, http.StatusConflict, &conflict)
	if conflict.Conflict != "" {
		t.Fatal("duplicate input was classified as stale inventory")
	}
	for _, payload := range []any{
		map[string]any{"revision": inventory.Revision},
		map[string]any{"revision": inventory.Revision, "machine": map[string]any{"name": "missing endpoint"}},
		map[string]any{"revision": inventory.Revision, "machine": map[string]any{"policy": "allow"}},
		[]string{"not an object"},
	} {
		h.call(http.MethodPost, "/api/fleet/machines", payload, http.StatusBadRequest, nil)
	}
	h.call(http.MethodPut, "/api/topics/missing/fleet/missing", map[string]any{"revision": inventory.Revision, "policy": "unknown"}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, "/api/topics/missing/fleet/missing", map[string]any{"revision": inventory.Revision, "policy": "allow"}, http.StatusNotFound, nil)
	h.call(http.MethodGet, "/api/topics/missing/fleet", nil, http.StatusNotFound, nil)
	h.call(http.MethodDelete, "/api/fleet/machines/missing", map[string]any{"revision": inventory.Revision}, http.StatusNotFound, nil)
	_, hostKey, _ := newSigningKey(t)
	for _, endpoint := range []string{"public", "999.1.1.1", "10.20.30.0/24", "fe80::1%eth0", "valid.example\nProxyCommand bad"} {
		machine := map[string]any{"name": "bad endpoint", "endpoint": endpoint, "port": 22, "account": "diagnostics", "credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{}}
		h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": inventory.Revision, "machine": machine}, http.StatusBadRequest, nil)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	if inventory.Revision != 1 || len(inventory.Machines) != 0 {
		t.Fatalf("rejected writes changed inventory: %+v", inventory)
	}
}

func TestFleetHTTPRequiresOperatorAndRedactsSecrets(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	private, _, _ := newSigningKey(t)
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": 0, "label": "fleet", "privateKey": private}, http.StatusOK, &inventory)
	// The same key cannot enter the global collection even through its existing API.
	h.call(http.MethodPost, "/api/settings/ssh/keys", map[string]any{"revision": 0, "label": "global", "privateKey": private}, http.StatusConflict, nil)
	const secret = "PRIVATE-INPUT-NOT-FOR-OUTPUT"
	var problem struct{ Error string }
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": inventory.Revision, "label": "bad", "privateKey": secret, "passphrase": secret}, http.StatusBadRequest, &problem)
	if strings.Contains(problem.Error, secret) || strings.Contains(h.said.String(), secret) || strings.Contains(h.said.String(), private) {
		t.Fatal("private key or passphrase reached response/log")
	}
	h.token = ""
	for _, path := range []string{"/api/fleet", "/api/topics/missing/fleet"} {
		h.call(http.MethodGet, path, nil, http.StatusUnauthorized, nil)
	}
	h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{"revision": 1, "label": "unauthorized", "privateKey": private}, http.StatusUnauthorized, nil)
	h.call(http.MethodPost, "/api/fleet/machines", map[string]any{"revision": 1}, http.StatusUnauthorized, nil)
	h.call(http.MethodPatch, "/api/fleet/credentials/"+inventory.Credentials[0].ID, map[string]any{"revision": 1, "label": "unauthorized"}, http.StatusUnauthorized, nil)
	h.call(http.MethodPut, "/api/topics/missing/fleet/missing", map[string]any{"revision": 1, "policy": "allow"}, http.StatusUnauthorized, nil)
}

func TestRenameFleetCredentialHTTP(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	var inventory api.FleetInventory
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 0, "label": "First"}, http.StatusOK, &inventory)
	id := inventory.Credentials[0].ID
	identity := inventory.Credentials[0]
	path := "/api/fleet/credentials/" + id
	h.call(http.MethodPatch, path, map[string]any{"revision": 1, "label": "Renamed"}, http.StatusOK, &inventory)
	identity.Label = "Renamed"
	if inventory.Revision != 2 || inventory.Credentials[0] != identity {
		t.Fatalf("renamed identity: %+v", inventory)
	}
	h.call(http.MethodPatch, path, map[string]any{"revision": 2, "label": "Renamed"}, http.StatusOK, &inventory)
	if inventory.Revision != 3 {
		t.Fatalf("same-label revision: %d", inventory.Revision)
	}
	h.call(http.MethodPost, "/api/fleet/credentials/generate", map[string]any{"revision": 3, "label": "Other"}, http.StatusOK, &inventory)
	for _, refusal := range []struct {
		path   string
		body   map[string]any
		status int
	}{
		{path, map[string]any{"revision": 4, "label": "Other"}, http.StatusConflict},
		{path, map[string]any{"revision": 4, "label": ""}, http.StatusBadRequest},
		{path, map[string]any{"label": "Missing revision"}, http.StatusBadRequest},
		{"/api/fleet/credentials/missing", map[string]any{"revision": 4, "label": "Unknown"}, http.StatusNotFound},
	} {
		h.call(http.MethodPatch, refusal.path, refusal.body, refusal.status, nil)
	}
	var conflict struct {
		Conflict string `json:"conflict"`
	}
	h.call(http.MethodPatch, path, map[string]any{"revision": 3, "label": "Stale"}, http.StatusConflict, &conflict)
	if conflict.Conflict != "revision" {
		t.Fatalf("stale conflict: %+v", conflict)
	}
	h.call(http.MethodGet, "/api/fleet", nil, http.StatusOK, &inventory)
	if inventory.Revision != 4 {
		t.Fatalf("refused changes advanced revision: %d", inventory.Revision)
	}
}
