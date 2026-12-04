package api

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// mcpCatalog binds the operator's approved tool inventory to the same request
// types decoded by the handlers.
func mcpCatalog() ([]mcp.Tool, error) {
	rows := []struct {
		name, pattern, level string
		body                 reflect.Type
		query                string
	}{
		{"get_hub", "GET /api/hub", "allow", nil, ""},
		{"list_nodes", "GET /api/nodes", "allow", nil, ""},
		{"delete_node", "DELETE /api/nodes/{id}", "blocked", nil, ""},
		{"rename_node", "PATCH /api/nodes/{id}", "allow", reflect.TypeFor[renameNodeRequest](), ""},
		{"probe_sandbox", "POST /api/nodes/{id}/sandbox-probes", "allow", reflect.TypeFor[sandboxProbeRequest](), ""},
		{"get_overview", "GET /api/overview", "allow", nil, ""},
		{"get_node_file_details", "GET /api/nodes/{id}/file-details", "allow", nil, "root path topic"},
		{"create_enrollment_token", "POST /api/enrollment-tokens", "blocked", reflect.TypeFor[issueTokenRequest](), ""},
		{"list_enrollment_tokens", "GET /api/enrollment-tokens", "blocked", nil, ""},
		{"get_github", "GET /api/github", "blocked", nil, ""},
		{"link_github", "PUT /api/github", "blocked", reflect.TypeFor[linkGithubRequest](), ""},
		{"replace_github", "PUT /api/github/{id}", "blocked", reflect.TypeFor[linkGithubRequest](), ""},
		{"rename_github", "PATCH /api/github/{id}", "blocked", reflect.TypeFor[renameGithubRequest](), ""},
		{"unlink_github", "DELETE /api/github/{id}", "blocked", nil, ""},
		{"check_github", "POST /api/github/{id}/check", "blocked", nil, ""},
		{"cancel_device", "DELETE /api/github/device", "blocked", nil, ""},
		{"start_device", "POST /api/github/device", "blocked", reflect.TypeFor[startDeviceRequest](), ""},
		{"list_repositories", "GET /api/repositories", "allow", nil, ""},
		{"list_projects", "GET /api/projects", "allow", nil, ""},
		{"get_gitlab", "GET /api/gitlab", "blocked", nil, ""},
		{"link_gitlab", "PUT /api/gitlab", "blocked", reflect.TypeFor[linkGitlabRequest](), ""},
		{"replace_gitlab", "PUT /api/gitlab/{id}", "blocked", reflect.TypeFor[linkGitlabRequest](), ""},
		{"rename_gitlab", "PATCH /api/gitlab/{id}", "blocked", reflect.TypeFor[renameGitlabRequest](), ""},
		{"unlink_gitlab", "DELETE /api/gitlab/{id}", "blocked", nil, ""},
		{"check_gitlab", "POST /api/gitlab/{id}/check", "blocked", nil, ""},
		{"list_project_moves", "GET /api/project-moves", "allow", nil, ""},
		{"move_project", "POST /api/project-moves/{projectId}", "approval", nil, ""},
		{"recheck_project_move", "POST /api/project-move-checks/{projectId}", "approval", nil, ""},
		{"list_project_nodes", "GET /api/project-nodes", "allow", nil, ""},
		{"remember_project_node", "PUT /api/project-nodes", "allow", reflect.TypeFor[rememberProjectNodeRequest](), ""},
		{"list_project_favorites", "GET /api/project-favorites", "allow", nil, ""},
		{"set_project_favorite", "PUT /api/project-favorites/{projectId}", "allow", nil, ""},
		{"clear_project_favorite", "DELETE /api/project-favorites/{projectId}", "allow", nil, ""},
		{"project_denials", "GET /api/project-denials/{projectId}", "allow", nil, ""},
		{"get_project_config", "GET /api/project-config/{projectId}", "allow", nil, ""},
		{"get_docker_cache", "GET /api/docker-cache/{projectId}", "allow", nil, ""},
		{"rebuild_docker_cache", "POST /api/docker-cache-rebuild", "approval", reflect.TypeFor[dockerCacheActionRequest](), ""},
		{"delete_docker_cache", "POST /api/docker-cache-delete", "blocked", reflect.TypeFor[dockerCacheActionRequest](), ""},
		{"set_project_config", "PUT /api/project-config/{projectId}", "approval", reflect.TypeFor[putProjectConfigRequest](), ""},
		{"delete_project_config", "DELETE /api/project-config/{projectId}", "approval", reflect.TypeFor[deleteProjectConfigRequest](), ""},
		{"allow_project_hosts", "PUT /api/project-config/{projectId}/allow", "approval", reflect.TypeFor[appendProjectAllowRequest](), ""},
		{"get_adhoc_sandbox_config", "GET /api/adhoc-sandbox-config", "allow", nil, ""},
		{"set_adhoc_sandbox_config", "PUT /api/adhoc-sandbox-config", "approval", reflect.TypeFor[putAdhocSandboxConfigRequest](), ""},
		{"delete_adhoc_sandbox_config", "DELETE /api/adhoc-sandbox-config", "approval", reflect.TypeFor[deleteProjectConfigRequest](), ""},
		{"allow_adhoc_sandbox_hosts", "PUT /api/adhoc-sandbox-config/allow", "approval", reflect.TypeFor[appendProjectAllowRequest](), ""},
		{"get_config_schema", "GET /api/sandbox-config-schema", "allow", nil, ""},
		{"get_network_silence", "GET /api/network-silence", "blocked", nil, ""},
		{"add_network_silence", "PUT /api/network-silence", "blocked", reflect.TypeFor[networkSilenceRequest](), ""},
		{"remove_network_silence", "DELETE /api/network-silence", "blocked", reflect.TypeFor[networkSilenceRequest](), ""},
		{"get_project_silence", "GET /api/project-network-silence/{projectId}", "allow", nil, ""},
		{"get_settings", "GET /api/settings", "blocked", nil, ""},
		{"get_google", "GET /api/google", "blocked", nil, ""},
		{"set_google_client", "PUT /api/google/client", "blocked", reflect.TypeFor[configureGoogleRequest](), ""},
		{"disconnect_google", "DELETE /api/google", "blocked", nil, ""},
		{"authorize_google", "POST /api/google/authorize", "blocked", reflect.TypeFor[startGoogleRequest](), ""},
		{"complete_google_auth", "POST /api/google/complete", "blocked", reflect.TypeFor[completeGoogleRequest](), ""},
		{"check_google", "POST /api/google/check", "blocked", reflect.TypeFor[checkGoogleRequest](), ""},
		{"import_ssh_key", "POST /api/settings/ssh/keys", "blocked", reflect.TypeFor[importSSHKeyRequest](), ""},
		{"delete_ssh_key", "DELETE /api/settings/ssh/keys/{keyId}", "blocked", reflect.TypeFor[deleteSSHKeyRequest](), ""},
		{"update_ssh_settings", "PUT /api/settings/ssh", "blocked", reflect.TypeFor[updateSSHSettingsRequest](), ""},
		{"scan_ssh_host", "POST /api/settings/ssh/scan-host", "blocked", reflect.TypeFor[scanSSHHostRequest](), ""},
		{"get_fleet", "GET /api/fleet", "allow", nil, ""},
		{"import_fleet_credential", "POST /api/fleet/credentials", "blocked", reflect.TypeFor[importFleetCredentialRequest](), ""},
		{"generate_fleet_credential", "POST /api/fleet/credentials/generate", "blocked", reflect.TypeFor[generateFleetCredentialRequest](), ""},
		{"delete_fleet_credential", "DELETE /api/fleet/credentials/{credentialId}", "blocked", reflect.TypeFor[deleteFleetCredentialRequest](), ""},
		{"rename_fleet_credential", "PATCH /api/fleet/credentials/{credentialId}", "blocked", reflect.TypeFor[renameFleetCredentialRequest](), ""},
		{"create_fleet_machine", "POST /api/fleet/machines", "blocked", reflect.TypeFor[saveFleetMachineRequest](), ""},
		{"update_fleet_machine", "PUT /api/fleet/machines/{machineId}", "blocked", reflect.TypeFor[saveFleetMachineRequest](), ""},
		{"label_fleet_machine", "PATCH /api/fleet/machines/{machineId}", "allow", reflect.TypeFor[labelFleetMachineRequest](), ""},
		{"delete_fleet_machine", "DELETE /api/fleet/machines/{machineId}", "blocked", reflect.TypeFor[deleteFleetMachineRequest](), ""},
		{"get_topic_fleet", "GET /api/topics/{topicId}/fleet", "allow", nil, ""},
		{"set_topic_fleet", "PUT /api/topics/{topicId}/fleet/{machineId}", "approval", reflect.TypeFor[shareFleetMachineRequest](), ""},
		{"set_registry_credential", "PUT /api/settings/registries/{host}", "blocked", reflect.TypeFor[setRegistryCredentialRequest](), ""},
		{"clear_registry_credential", "DELETE /api/settings/registries/{host}", "blocked", nil, ""},
		{"set_sandbox_log_level", "PUT /api/settings/sandbox-log-level", "blocked", reflect.TypeFor[setSandboxLogLevelRequest](), ""},
		{"clear_sandbox_log_level", "DELETE /api/settings/sandbox-log-level", "blocked", nil, ""},
		{"set_preview_cap", "PUT /api/settings/preview-cap", "blocked", reflect.TypeFor[setPreviewCapRequest](), ""},
		{"clear_preview_cap", "DELETE /api/settings/preview-cap", "blocked", nil, ""},
		{"set_sandbox_instrumentation", "PUT /api/settings/sandbox-instrumentation", "blocked", reflect.TypeFor[setSandboxInstrumentationRequest](), ""},
		{"set_relay_settings", "PUT /api/settings/relay", "blocked", reflect.TypeFor[setRelaySettingsRequest](), ""},
		{"show_project_credential", "GET /api/project-credentials/{projectId}", "blocked", nil, ""},
		{"set_project_credential", "PUT /api/project-credentials/{projectId}", "blocked", reflect.TypeFor[setProjectCredentialRequest](), ""},
		{"clear_project_credential", "DELETE /api/project-credentials/{projectId}", "blocked", nil, ""},
		{"set_shells", "PUT /api/settings/shells", "blocked", reflect.TypeFor[protocol.ShellList](), ""},
		{"create_topic", "POST /api/topics", "approval", reflect.TypeFor[CreateTopicRequest](), ""},
		{"get_topic_vault", "GET /api/topics/{topicId}/vault", "allow", nil, ""},
		{"set_topic_vault", "PUT /api/topics/{topicId}/vault", "approval", reflect.TypeFor[replaceTopicVaultRequest](), ""},
		{"open_relay_lease", "POST /api/topics/{topicId}/relay-leases", "approval", reflect.TypeFor[openRelayLeaseRequest](), ""},
		{"retry_relay", "POST /api/topics/{topicId}/relay/retry", "approval", reflect.TypeFor[retryGuestRelayRequest](), ""},
		{"close_relay_lease", "DELETE /api/relay-leases/{id}", "approval", nil, ""},
		{"reset_topic", "POST /api/topics/{topicId}/reset", "approval", reflect.TypeFor[ResetTopicRequest](), ""},
		{"get_topic_lifecycle", "GET /api/topics/{topicId}/lifecycle", "allow", nil, ""},
		{"get_topic_claude_desktop", "GET /api/topics/{topicId}/claude-desktop", "allow", nil, ""},
		{"set_topic_claude_desktop", "PUT /api/topics/{topicId}/claude-desktop", "approval", reflect.TypeFor[setTopicClaudeDesktopRequest](), ""},
		{"get_topic_storage", "GET /api/topics/{topicId}/sandbox-storage", "allow", nil, ""},
		{"set_topic_storage", "PATCH /api/topics/{topicId}/sandbox-storage", "approval", reflect.TypeFor[store.SandboxStoragePatch](), ""},
		{"list_sandbox_images", "GET /api/sandbox/images", "allow", nil, ""},
		{"get_storage_defaults", "GET /api/settings/sandbox-storage", "blocked", nil, ""},
		{"set_storage_defaults", "PATCH /api/settings/sandbox-storage", "blocked", reflect.TypeFor[sandboxStorageDefaultsRequest](), ""},
		{"get_node_storage", "GET /api/nodes/{nodeId}/sandbox-storage", "allow", nil, ""},
		{"set_node_storage", "PATCH /api/nodes/{nodeId}/sandbox-storage", "blocked", reflect.TypeFor[nodeSandboxStorageRequest](), ""},
		{"get_topic_config_drift", "GET /api/topics/{topicId}/config-drift", "allow", nil, ""},
		{"get_topic_denials", "GET /api/topics/{topicId}/denials", "allow", nil, ""},
		{"get_topic_notices", "GET /api/topics/{topicId}/notices", "allow", nil, ""},
		{"get_node_notices", "GET /api/nodes/{nodeId}/notices", "allow", nil, ""},
		{"dismiss_notice", "POST /api/notices/{noticeId}/dismiss", "allow", nil, ""},
		{"rename_topic", "PATCH /api/topics/{id}", "allow", reflect.TypeFor[RenameTopicRequest](), ""},
		{"delete_topic", "DELETE /api/topics/{id}", "blocked", nil, ""},
		{"set_topic_status", "PUT /api/topic-views/{nodeId}/{topicId}", "approval", reflect.TypeFor[TopicViewRequest](), ""},
		{"dismiss_ending", "DELETE /api/ending/{nodeId}", "approval", nil, ""},
		{"delete_docker_data", "POST /api/topics/{topicId}/delete-docker-data", "blocked", reflect.TypeFor[sandboxStorageActionRequest](), ""},
		{"force_stop", "POST /api/topics/{topicId}/force-stop", "approval", reflect.TypeFor[sandboxStorageActionRequest](), ""},
		{"suspend", "POST /api/topics/{topicId}/suspend", "approval", reflect.TypeFor[sandboxStorageActionRequest](), ""},
	}
	tools := make([]mcp.Tool, 0, len(rows))
	for _, row := range rows {
		title := strings.ReplaceAll(row.name, "_", " ")
		title = strings.ToUpper(title[:1]) + title[1:]
		binding := mcp.Binding{Pattern: row.pattern, Body: row.body, Query: mcpQuery(row.query), CallerTopicDefault: true}
		tool := mcp.Tool{Name: row.name, Group: mcpGroup(row.pattern), Title: title, Description: title + ".", DefaultLevel: row.level}
		switch row.name {
		case "create_topic":
			tool.Description = "Create a sandboxed topic on the selected node. requestId is required; reuse it only to retry the same request. " +
				"For project topics, use the dir from probe_sandbox. Vault requires a project-backed sandbox and must match the integrations reported by probe_sandbox. " +
				"When sending vault, include enabled, profiles, registries and secrets; use empty arrays for unselected lists. " +
				"Use the Vault argument mapping in probe_sandbox. Provisioning fields such as the profile's gcp.create, gcp.bindings and terraform are ignored for approval. " +
				"Registries and secrets require a connected Google account in the hub. " +
				"fleet lists machine IDs from get_fleet that are linked to the selected node. " +
				"claudeDesktop defaults to true and opens the destinations Claude Desktop's Claude Code reaches; false closes them."
			tool.Info = "Creates sandboxed topics. Creation can enable MCP, open Claude Desktop's destinations and grant project Vault access. Fleet shares start with Require approval."
		case "probe_sandbox":
			tool.Description = "Probe a project's checkout and sandbox eligibility on the node selected by id. clone: true clones a missing checkout. " +
				"Use the returned dir for create_topic. " +
				"For create_topic's vault selection, use chosen integrations.profiles entries as {name, profile} pairs with the full profile objects. " +
				"Copy integrations.registries mappings whose hosts match the detected registryHosts. " +
				"For each chosen integrations.secrets entry, send only name, gcp and hosts (use [] for null hosts). " +
				"In all selections, replace null gcp.bindings and network.allow with []. " +
				"Set vault.enabled to true to enable profiles and secrets. Registries and secrets require a connected Google account in the hub."
		case "set_topic_vault":
			tool.Description = "Replace the topic's entire Vault selection. topicId defaults to the calling topic. " +
				"Use the revision from get_topic_vault, which returns grants, not a selection. " +
				"Build selection from the current non-retired grants you want to keep and any new items using the Vault argument mapping in probe_sandbox. " +
				"For carried-forward grants, use gcp with create: false and bindings: [], and terraform: {output: \"\"} for profiles and registries. " +
				"Use grant.network.allow for a profile's network.allow or a secret's hosts. " +
				"For a registry, include guest: false if the grant omits guest."
		case "set_topic_claude_desktop":
			tool.Description = "Open or close the destinations Claude Desktop's Claude Code reaches from the topic's sandbox. topicId defaults to the calling topic. A running sandbox applies the change at its next restart."
		case "list_sandbox_images":
			tool.Description = "List the selectable default sandbox image versions and the one `latest` currently resolves to."
		case "set_topic_status":
			tool.Description = "Archive, unarchive, stop or start a topic. stopped: false starts a stopped topic and restarts its sandbox. Omitted fields remain unchanged; topicId defaults to the calling topic."
		case "get_overview":
			tool.Description = "Read instance-wide topic and node metadata and current lifecycle state."
		case "get_docker_cache":
			tool.Description = "Read a project's Docker cache reports for every node, including disconnected nodes."
		case "rebuild_docker_cache":
			tool.Description = "Force a project's Docker cache to rebuild on one node."
		case "delete_docker_cache":
			tool.Description = "Delete a project's Docker cache on one node without deleting topic Docker data."
		}
		tool, err := mcp.Bind(tool, binding)
		if err != nil {
			return nil, fmt.Errorf("build MCP catalog: %w", err)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

// Query parameters are the real handler types, not string-only URL inputs.
func mcpQuery(names string) map[string]reflect.Type {
	query := make(map[string]reflect.Type)
	for _, name := range strings.Fields(names) {
		typ := reflect.TypeFor[string]()
		switch name {
		case "page", "version":
			typ = reflect.TypeFor[int]()
		case "projectId":
			typ = reflect.TypeFor[int64]()
		}
		query[name] = typ
	}
	return query
}

func mcpGroup(pattern string) string {
	_, path, _ := strings.Cut(pattern, " ")
	resource := strings.Split(strings.TrimPrefix(path, "/api/"), "/")[0]
	switch {
	case strings.HasPrefix(resource, "project") || strings.HasPrefix(resource, "docker-cache") || resource == "adhoc-sandbox-config":
		return "Projects"
	case resource == "topics" || resource == "topic-views":
		return "Topics"
	case resource == "ending":
		return "Topics"
	case resource == "settings" || resource == "network-silence":
		return "Settings"
	case resource == "fleet":
		return "Fleet"
	case resource == "github" || resource == "gitlab" || resource == "google":
		return "Accounts"
	case resource == "nodes" || resource == "enrollment-tokens":
		return "Nodes"
	default:
		return "Hub"
	}
}

// These routes cannot be enabled by an access override. Each exclusion names
// the operator-approved reason, rather than silently omitting a capability.
var mcpNotExposed = map[string]string{
	"POST /api/media-links":                                     "Short-lived bearer link for the operator's player",
	"GET /api/mcp/catalog":                                      "MCP access settings",
	"PUT /api/mcp/tools/{tool}":                                 "MCP access settings",
	"DELETE /api/mcp/tools/{tool}":                              "MCP access settings",
	"GET /api/topics/{topicId}/mcp":                             "MCP access settings",
	"PUT /api/topics/{topicId}/mcp":                             "MCP access settings",
	"PUT /api/topics/{topicId}/mcp/tools/{tool}":                "MCP access settings",
	"DELETE /api/topics/{topicId}/mcp/tools/{tool}":             "MCP access settings",
	"GET /api/mcp/approvals":                                    "MCP approval requests",
	"POST /api/mcp/approvals/{id}/decision":                     "MCP approval decisions",
	"GET /api/node-icons":                                       "UI icon inventory",
	"PUT /api/node-icons/{nodeId}":                              "UI icon customization",
	"DELETE /api/node-icons/{nodeId}":                           "UI icon customization",
	"GET /api/project-icons":                                    "UI icon inventory",
	"PUT /api/project-icons/{projectId}":                        "UI icon customization",
	"DELETE /api/project-icons/{projectId}":                     "UI icon customization",
	"POST /api/github/device/poll":                              "UI device-flow polling",
	"GET /api/browser-requests":                                 "Browser approval requests",
	"POST /api/browser-requests/{requestId}/handled":            "Browser approval decisions",
	"GET /api/fleet/requests":                                   "Fleet approval requests",
	"POST /api/fleet/requests/{requestId}/decision":             "Fleet approval decisions",
	"GET /api/topics/{topicId}/operations/{operationId}/output": "Streaming operation output",
	"GET /api/topics/{topicId}/stats":                           "Streaming topic statistics",
	"POST /api/topics/{topicId}/terminals":                      "Terminal process access",
	"GET /api/topics/{topicId}/terminals":                       "Terminal process access",
	"DELETE /api/topics/{topicId}/terminals/{terminalId}":       "Terminal process access",
	"POST /api/nodes/{id}/attach-ticket":                        "Shell attachment ticket",
	"GET /api/topics/{topicId}/sshd":                            "Shell access",
	"GET /api/topics/{topicId}/sshd/stream":                     "Shell access",
	"/api/nodes/{id}/{path...}":                                 "Generic node proxy bypasses tool access control",
}
