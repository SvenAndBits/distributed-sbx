package api_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

func TestMCPCreateTopicUsesOperatorHandler(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	ctx := t.Context()
	selection := vaultAPISelection()
	selection.Secrets = []vault.SecretSelection{}
	target, _ := vaultAPINode(t, h, selection)
	caller := h.online("caller node", http.NotFoundHandler())
	const callerTopic = "top_mcp"
	h.sandboxedTopicOn(caller.record.ID, callerTopic, "MCP caller")
	if err := h.store.SetTopicMCPEnabled(ctx, callerTopic, true); err != nil {
		t.Fatal(err)
	}
	if err := h.store.SetMCPTopicOverride(ctx, callerTopic, "create_topic", "allow"); err != nil {
		t.Fatal(err)
	}
	server := h.reports(caller.record.ID)
	call := func(t *testing.T, request api.CreateTopicRequest) mcpTestResult {
		t.Helper()
		var result mcpTestResult
		nodeCall(t, server.URL, http.MethodPost, "/mcp/calls", map[string]any{
			"topicId": callerTopic, "name": "create_topic", "arguments": request,
		}, http.StatusOK, &result)
		if len(result.Content) != 1 || result.Content[0].Type != "text" {
			t.Fatalf("create_topic result = %+v", result)
		}
		return result
	}

	projectID := h.projectID(t, "acme/widgets")
	t.Run("sandbox options", func(t *testing.T) {
		private, hostKey, _ := newSigningKey(t)
		var inventory api.FleetInventory
		h.call(http.MethodPost, "/api/fleet/credentials", map[string]any{
			"revision": 0, "label": "diagnostics", "privateKey": private,
		}, http.StatusOK, &inventory)
		h.call(http.MethodPost, "/api/fleet/machines", map[string]any{
			"revision": inventory.Revision,
			"machine": map[string]any{
				"name": "test-machine", "endpoint": "machine.example.test", "port": 22, "account": "diagnostics",
				"credentialId": inventory.Credentials[0].ID, "hostKey": hostKey, "nodeIds": []string{target},
			},
		}, http.StatusOK, &inventory)
		machine := inventory.Machines[0].ID
		overrides := map[string]string{"create_topic": "blocked"}
		result := call(t, api.CreateTopicRequest{
			RequestID: "mcp-sandbox", NodeID: target, Name: "sandbox work", ProjectID: projectID,
			Dir: "/work/widgets", Vault: selection, Fleet: []string{machine},
			MCP: true, MCPOverrides: overrides,
		})
		if result.IsError {
			t.Fatalf("create_topic result = %+v", result)
		}
		var accepted protocol.TopicCreateAccepted
		if err := json.Unmarshal([]byte(result.Content[0].Text), &accepted); err != nil {
			t.Fatal(err)
		}
		topic := accepted.Topic
		if topic.ID == "" {
			t.Fatalf("created sandbox topic = %+v", topic)
		}
		status := vaultAPIStatus(t, h, topic.ID)
		if !status.Enabled || len(status.Grants) != 2 {
			t.Fatalf("initial Vault status = %+v", status)
		}
		if grant := vaultAPIGrant(t, status, vault.AgentGrant); grant.Name != selection.Profiles[0].Name ||
			grant.GCP.ServiceAccount != selection.Profiles[0].Profile.GCP.ServiceAccount {
			t.Fatalf("initial Vault profile = %+v", grant)
		}
		if grant := vaultAPIGrant(t, status, vault.BuildGrant); grant.Host != selection.Registries[0].Host {
			t.Fatalf("initial Vault registry = %+v", grant)
		}
		var shares api.TopicFleetShares
		h.call(http.MethodGet, "/api/topics/"+topic.ID+"/fleet", nil, http.StatusOK, &shares)
		if !slices.Equal(shares.Shares, []api.FleetShare{{MachineID: machine, Policy: store.FleetApproval}}) {
			t.Fatalf("initial Fleet shares = %+v", shares)
		}
		var settings struct {
			Enabled   bool              `json:"enabled"`
			Overrides map[string]string `json:"overrides"`
		}
		h.call(http.MethodGet, "/api/topics/"+topic.ID+"/mcp", nil, http.StatusOK, &settings)
		if !settings.Enabled || !reflect.DeepEqual(settings.Overrides, overrides) {
			t.Fatalf("initial MCP settings = %+v", settings)
		}
	})

	t.Run("validation", func(t *testing.T) {
		undeclared := vaultAPISelection()
		undeclared.Profiles[0].Name = "undeclared"
		for _, tc := range []struct {
			name  string
			vault vault.Selection
			want  string
		}{
			{name: "undeclared profile", vault: undeclared, want: `profile "undeclared"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				request := api.CreateTopicRequest{
					RequestID: tc.name, NodeID: target, Name: "invalid work", ProjectID: projectID, Dir: "/work/widgets",
					Vault: tc.vault,
				}
				result := call(t, request)
				if !result.IsError || !strings.Contains(result.Content[0].Text, tc.want) {
					t.Fatalf("create_topic result = %+v, want error with %q", result, tc.want)
				}
				if _, found, err := h.store.TopicByCreateRequest(ctx, request.RequestID); found || err != nil {
					t.Fatalf("rejected creation was recorded: found=%t, err=%v", found, err)
				}
			})
		}
	})
}
