package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
)

func catalogTool(t *testing.T, name string) mcp.Tool {
	t.Helper()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("missing tool %s", name)
	return mcp.Tool{}
}

func TestMCPAdhocSandboxConfigBindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pattern, level, arguments string
	}{
		{"get_adhoc_sandbox_config", "GET /api/adhoc-sandbox-config", "allow", `{}`},
		{"set_adhoc_sandbox_config", "PUT /api/adhoc-sandbox-config", "approval", `{"yaml":"network: {}","generation":0}`},
		{"delete_adhoc_sandbox_config", "DELETE /api/adhoc-sandbox-config", "approval", `{"generation":0}`},
		{"allow_adhoc_sandbox_hosts", "PUT /api/adhoc-sandbox-config/allow", "approval", `{"hosts":["example.com"]}`},
	} {
		tool := catalogTool(t, tc.name)
		if tool.Group != "Projects" || tool.DefaultLevel != tc.level || tool.Binding.Pattern != tc.pattern {
			t.Fatalf("ad-hoc config binding = %+v", tool)
		}
		req, err := tool.Request(t.Context(), json.RawMessage(tc.arguments), "caller")
		if err != nil {
			t.Fatal(err)
		}
		if req.Method+" "+req.URL.Path != tc.pattern {
			t.Fatalf("%s request = %s %s", tc.name, req.Method, req.URL.Path)
		}
		if req.Method != http.MethodGet {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got, want map[string]json.RawMessage
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.arguments), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s body = %s; want %s", tc.name, body, tc.arguments)
			}
		}
	}
}

func TestMCPCatalogCoversEveryOperatorRoute(t *testing.T) {
	t.Parallel()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	routes := (&API{}).OperatorRoutes()
	actual := make(map[string]bool, len(routes))
	for _, route := range routes {
		actual[route.Pattern] = true
	}
	bound := make(map[string]string, len(tools))
	names := make(map[string]bool, len(tools))
	validName := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	for _, tool := range tools {
		if !validName.MatchString(tool.Name) || len("mcp__distributed-hub__"+tool.Name) > 64 || len("distributed-hub_"+tool.Name) > 64 {
			t.Errorf("invalid harness tool name %q", tool.Name)
		}
		if names[tool.Name] {
			t.Errorf("duplicate tool %s", tool.Name)
		}
		names[tool.Name] = true
		if previous := bound[tool.Binding.Pattern]; previous != "" {
			t.Errorf("route %s bound by %s and %s", tool.Binding.Pattern, previous, tool.Name)
		}
		bound[tool.Binding.Pattern] = tool.Name
		if !actual[tool.Binding.Pattern] {
			t.Errorf("tool %s binds absent route %s", tool.Name, tool.Binding.Pattern)
		}
		if tool.Group == "" || tool.Title == "" || tool.Description == "" || tool.InputSchema == nil {
			t.Errorf("missing metadata: %+v", tool)
		}
		if tool.DefaultLevel != "allow" && tool.DefaultLevel != "approval" && tool.DefaultLevel != "blocked" {
			t.Errorf("invalid default %s", tool.Name)
		}
	}
	for pattern := range actual {
		_, exposed := bound[pattern]
		reason, excluded := mcpNotExposed[pattern]
		if exposed == excluded {
			t.Errorf("route %s must be either bound or excluded", pattern)
		}
		if excluded && strings.TrimSpace(reason) == "" {
			t.Errorf("route %s has no exclusion reason", pattern)
		}
	}
	for pattern := range mcpNotExposed {
		if !actual[pattern] {
			t.Errorf("exclusion names absent route %s", pattern)
		}
	}
}

func TestMCPPreviewCapBindings(t *testing.T) {
	t.Parallel()
	for name, method := range map[string]string{"set_preview_cap": http.MethodPut, "clear_preview_cap": http.MethodDelete} {
		tool := catalogTool(t, name)
		if tool.DefaultLevel != "blocked" || tool.Binding.Pattern != method+" /api/settings/preview-cap" {
			t.Fatalf("preview cap binding = %+v", tool)
		}
		args := json.RawMessage(`{}`)
		if method == http.MethodPut {
			args = json.RawMessage(`{"cap":67108864}`)
		}
		req, err := tool.Request(t.Context(), args, "caller")
		if err != nil {
			t.Fatal(err)
		}
		if req.Method != method || req.URL.Path != "/api/settings/preview-cap" {
			t.Fatalf("request = %s %s", req.Method, req.URL.Path)
		}
		if method == http.MethodPut {
			var body setPreviewCapRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Cap != 64<<20 {
				t.Fatalf("request cap = %d", body.Cap)
			}
		}
	}
}

func TestMCPNodeFileDetailsBinding(t *testing.T) {
	t.Parallel()
	tool := catalogTool(t, "get_node_file_details")
	if tool.DefaultLevel != "allow" || tool.Binding.Pattern != "GET /api/nodes/{id}/file-details" {
		t.Fatalf("node file details binding = %+v", tool)
	}
	req, err := tool.Request(t.Context(), json.RawMessage(`{"id":"node_other","root":"/work","path":"/work/movie.mp4","topic":"topic_other"}`), "caller")
	if err != nil {
		t.Fatal(err)
	}
	q := req.URL.Query()
	if req.URL.Path != "/api/nodes/node_other/file-details" || q.Get("root") != "/work" || q.Get("path") != "/work/movie.mp4" || q.Get("topic") != "topic_other" || q.Has("sandboxed") || q.Has("cap") {
		t.Fatalf("node file details request = %s", req.URL)
	}
}

func TestMCPProbeSandboxBinding(t *testing.T) {
	t.Parallel()
	tool := catalogTool(t, "probe_sandbox")
	if tool.Group != "Nodes" || tool.DefaultLevel != "allow" || tool.Binding.Pattern != "POST /api/nodes/{id}/sandbox-probes" {
		t.Fatalf("probe sandbox binding = %+v", tool)
	}
}

func TestMCPCatalogCreateTopicSchema(t *testing.T) {
	t.Parallel()
	tool := catalogTool(t, "create_topic")
	required, _ := tool.InputSchema["required"].([]string)
	want := []string{"name", "nodeId", "projectId", "requestId"}
	if got := slices.Sorted(slices.Values(required)); !slices.Equal(got, want) {
		t.Fatalf("create_topic required fields = %v, want %v", got, want)
	}
	properties := tool.InputSchema["properties"].(map[string]any)
	for _, name := range []string{"fleet", "vault", "mcp", "mcpOverrides", "claudeDesktop"} {
		if _, ok := properties[name]; !ok {
			t.Errorf("create_topic does not advertise %s", name)
		}
	}
	if _, ok := properties["sandboxed"]; ok {
		t.Error("create_topic still advertises a placement")
	}
}

func TestMCPCatalogVaultSelectionSchema(t *testing.T) {
	t.Parallel()
	for name, field := range map[string]string{"create_topic": "vault", "set_topic_vault": "selection"} {
		t.Run(name, func(t *testing.T) {
			property := func(schema map[string]any, key string) map[string]any {
				t.Helper()
				properties, _ := schema["properties"].(map[string]any)
				value, ok := properties[key].(map[string]any)
				if !ok {
					t.Fatalf("missing %q in schema %v", key, schema)
				}
				return value
			}
			item := func(schema map[string]any) map[string]any {
				t.Helper()
				value, ok := schema["items"].(map[string]any)
				if !ok || schema["type"] != "array" {
					t.Fatalf("expected array schema, got %v", schema)
				}
				return value
			}
			selection := property(catalogTool(t, name).InputSchema, field)
			profile := property(item(property(selection, "profiles")), "profile")
			registry := item(property(selection, "registries"))
			if required, _ := registry["required"].([]string); !slices.Contains(required, "guest") {
				t.Errorf("registry required fields = %v, want guest included", required)
			}
			secret := item(property(selection, "secrets"))
			if required, _ := secret["required"].([]string); !slices.Equal(required, []string{"name", "gcp", "hosts"}) {
				t.Errorf("secret required fields = %v", required)
			}
			if _, advertised := secret["properties"].(map[string]any)["terraform"]; advertised {
				t.Error("a secret selection must omit the probe's terraform field")
			}
			item(property(secret, "hosts"))
			item(property(property(profile, "network"), "allow"))
			for _, entry := range []map[string]any{profile, registry, secret} {
				binding := item(property(property(entry, "gcp"), "bindings"))
				// The probe includes only the scope fields used by the IAM
				// binding. Those fields must remain individually optional.
				if required, _ := binding["required"].([]string); !slices.Equal(required, []string{"role"}) {
					t.Errorf("IAM binding required fields = %v, want only role", required)
				}
			}
		})
	}
}

func TestMCPCatalogUsesHandlerBodyTypes(t *testing.T) {
	t.Parallel()
	for name, typ := range map[string]reflect.Type{
		"create_topic":             reflect.TypeFor[CreateTopicRequest](),
		"set_topic_status":         reflect.TypeFor[TopicViewRequest](),
		"set_topic_claude_desktop": reflect.TypeFor[setTopicClaudeDesktopRequest](),
		"remember_project_node":    reflect.TypeFor[rememberProjectNodeRequest](),
		"probe_sandbox":            reflect.TypeFor[sandboxProbeRequest](),
		"rename_fleet_credential":  reflect.TypeFor[renameFleetCredentialRequest](),
		"label_fleet_machine":      reflect.TypeFor[labelFleetMachineRequest](),
		"rebuild_docker_cache":     reflect.TypeFor[dockerCacheActionRequest](),
		"delete_docker_cache":      reflect.TypeFor[dockerCacheActionRequest](),
	} {
		tool := catalogTool(t, name)
		if tool.Binding.Body != typ {
			t.Errorf("%s body = %v, want %v", name, tool.Binding.Body, typ)
		}
		schema, err := mcp.Schema(typ)
		if err != nil {
			t.Fatal(err)
		}
		for field, property := range schema["properties"].(map[string]any) {
			if !reflect.DeepEqual(tool.InputSchema["properties"].(map[string]any)[field], property) {
				t.Errorf("%s field %s differs from handler", name, field)
			}
		}
	}
}

func TestMCPRenameFleetCredentialBinding(t *testing.T) {
	t.Parallel()
	tool := catalogTool(t, "rename_fleet_credential")
	if tool.DefaultLevel != "blocked" || tool.Binding.Pattern != "PATCH /api/fleet/credentials/{credentialId}" {
		t.Fatalf("binding: %+v", tool)
	}
	req, err := tool.Request(t.Context(), json.RawMessage(`{"credentialId":"key-id","revision":9,"label":"Renamed"}`), "caller")
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPatch || req.URL.EscapedPath() != "/api/fleet/credentials/key-id" {
		t.Fatalf("request: %s %s", req.Method, req.URL)
	}
	var body renameFleetCredentialRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Revision == nil || *body.Revision != 9 || body.Label != "Renamed" {
		t.Fatalf("body: %+v", body)
	}
}

func TestMCPCatalogCallsRealOperatorHandlerOverHTTP(t *testing.T) {
	t.Parallel()
	// Catalog mapping adds no process boundary; the node/tunnel/router end-to-end
	// test belongs to the transport tasks, not this inventory test.
	api := &API{Version: "catalog-test"}
	server := httptest.NewServer(api.OperatorHandler())
	t.Cleanup(server.Close)
	tool := catalogTool(t, "get_hub")
	req, err := tool.Request(context.Background(), json.RawMessage(`{}`), "caller")
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Scheme = "http"
	req.URL.Host = strings.TrimPrefix(server.URL, "http://")
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"version":"catalog-test"`) {
		t.Fatalf("response = %d %s", response.StatusCode, raw)
	}
}

func TestMCPCatalogApprovedDefaults(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"label_fleet_machine": "allow", "get_fleet": "allow", "update_fleet_machine": "blocked",
		"get_overview": "allow", "rename_topic": "allow", "list_projects": "allow", "list_repositories": "allow",
		"create_topic":    "approval",
		"set_topic_vault": "approval", "set_topic_fleet": "approval",
		"delete_topic": "blocked", "delete_node": "blocked", "delete_docker_data": "blocked", "create_enrollment_token": "blocked", "get_settings": "blocked", "get_github": "blocked",
	} {
		if tool := catalogTool(t, name); tool.DefaultLevel != want {
			t.Errorf("%s default = %s, want %s", name, tool.DefaultLevel, want)
		}
	}
}

func TestMCPDockerCacheBindings(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct {
		pattern string
		level   string
	}{
		"get_docker_cache":     {"GET /api/docker-cache/{projectId}", "allow"},
		"rebuild_docker_cache": {"POST /api/docker-cache-rebuild", "approval"},
		"delete_docker_cache":  {"POST /api/docker-cache-delete", "blocked"},
	} {
		tool := catalogTool(t, name)
		if tool.Binding.Pattern != want.pattern || tool.DefaultLevel != want.level || tool.Group != "Projects" {
			t.Fatalf("%s binding = %+v", name, tool)
		}
		args := json.RawMessage(`{"projectId":42,"nodeId":"other-node"}`)
		if name == "get_docker_cache" {
			args = json.RawMessage(`{"projectId":"42"}`)
		} else {
			if required, ok := tool.InputSchema["required"].([]string); !ok || !reflect.DeepEqual(required, []string{"projectId", "nodeId"}) {
				t.Fatalf("%s required = %v", name, tool.InputSchema["required"])
			}
		}
		req, err := tool.Request(t.Context(), args, "unrelated-topic")
		if err != nil {
			t.Fatal(err)
		}
		if name == "get_docker_cache" {
			if req.URL.Path != "/api/docker-cache/42" {
				t.Fatalf("get path = %s", req.URL.Path)
			}
			continue
		}
		var body dockerCacheActionRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.ProjectID != 42 || body.NodeID != "other-node" {
			t.Fatalf("%s changed target: %+v", name, body)
		}
	}
}

func TestMCPCatalogViewRequestsPreserveAbsentAndNull(t *testing.T) {
	t.Parallel()
	tool := catalogTool(t, "set_topic_status")
	req, err := tool.Request(context.Background(), json.RawMessage(`{"nodeId":"node","archived":null,"stopped":false}`), "caller")
	if err != nil {
		t.Fatal(err)
	}
	var body TopicViewRequest
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if string(body.Archived) != "null" || string(body.Stopped) != "false" {
		t.Fatalf("body = %+v", body)
	}
}

func TestMCPCatalogDefaultsTopicSelectorsAndKeepsExplicitTargets(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"rename_topic", "delete_topic"} {
		tool := catalogTool(t, name)
		key := "id"
		for _, target := range []string{"", "other-topic"} {
			args := map[string]any{}
			if target != "" {
				args[key] = target
			}
			raw, _ := json.Marshal(args)
			req, err := tool.Request(context.Background(), raw, "caller-topic")
			if err != nil {
				t.Fatal(err)
			}
			want := target
			if want == "" {
				want = "caller-topic"
			}
			if !strings.Contains(req.URL.Path, "/topics/"+want) {
				t.Errorf("%s target = %s", name, req.URL)
			}
		}
	}
}

func TestMCPCatalogOmitsTopicLinks(t *testing.T) {
	t.Parallel()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "get_topic_links" || tool.Name == "link_topics" || tool.Name == "unlink_topics" {
			t.Errorf("catalog still offers %s", tool.Name)
		}
	}
}

func TestMCPCatalogProjectSelectorsUseLocalIDs(t *testing.T) {
	t.Parallel()
	for name, pattern := range map[string]string{
		"list_projects":           "GET /api/projects",
		"list_repositories":       "GET /api/repositories",
		"move_project":            "POST /api/project-moves/{projectId}",
		"recheck_project_move":    "POST /api/project-move-checks/{projectId}",
		"set_project_favorite":    "PUT /api/project-favorites/{projectId}",
		"get_project_config":      "GET /api/project-config/{projectId}",
		"show_project_credential": "GET /api/project-credentials/{projectId}",
	} {
		tool := catalogTool(t, name)
		if tool.Binding.Pattern != pattern {
			t.Errorf("%s pattern = %s, want %s", name, tool.Binding.Pattern, pattern)
		}
		if strings.Contains(pattern, "{projectId}") {
			req, err := tool.Request(t.Context(), json.RawMessage(`{"projectId":"42"}`), "caller")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(req.URL.Path, "{") || !strings.HasSuffix(req.URL.Path, "/42") && !strings.Contains(req.URL.Path, "/42/") {
				t.Errorf("%s URL = %s", name, req.URL)
			}
		}
	}
}

func TestMCPCatalogOmitsArchives(t *testing.T) {
	t.Parallel()
	tools, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	removed := map[string]bool{
		"list_archives": true, "search_archives": true, "reindex_archives": true, "get_archive": true,
		"read_archive_records": true, "read_archive_transcript": true, "continue_archive": true,
		"delete_archive": true, "set_archive_grace_minutes": true, "get_topic_archive": true,
		"retry_topic_archive": true, "capture_session_archive": true, "restore_archive": true,
	}
	for _, tool := range tools {
		if removed[tool.Name] || strings.Contains(tool.Binding.Pattern, "archive") {
			t.Errorf("catalog still offers %s (%s)", tool.Name, tool.Binding.Pattern)
		}
	}
	for pattern := range mcpNotExposed {
		if strings.Contains(pattern, "archive") {
			t.Errorf("mcpNotExposed still lists %s", pattern)
		}
	}
}
