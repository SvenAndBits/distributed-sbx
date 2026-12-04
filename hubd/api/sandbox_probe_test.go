package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/gitlab"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestMCPProbeSandboxMatchesOperatorRoute(t *testing.T) {
	t.Parallel()
	// The binding adds no new node transport; exercise both hub entrypoints
	// against the same loopback node.
	h := newHub(t, "")
	const project = "acme/shipping-api"
	projectID := h.projectID(t, project)
	caller := h.online("caller node", http.NotFoundHandler())
	h.sandboxedTopicOn(caller.record.ID, "top_probe", "MCP caller")
	if err := h.store.SetTopicMCPEnabled(t.Context(), "top_probe", true); err != nil {
		t.Fatal(err)
	}
	target := h.online("probe node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /sandbox-probes":
			var req struct {
				Project protocol.ProjectDescriptor `json:"project"`
				Clone   bool                       `json:"clone"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Project.Namespace != project || !req.Clone {
				t.Errorf("probe request = %+v, decode error: %v", req, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			write(t, w, map[string]any{"dir": "/srv/work", "capable": false, "eligible": false})
		case "GET /topics/probe/sandbox-file":
			write(t, w, protocol.SandboxFile{Present: false})
		default:
			http.NotFound(w, r)
		}
	}))
	reports := h.reports(caller.record.ID)
	var list struct {
		Tools []mcp.Tool `json:"tools"`
	}
	nodeCall(t, reports.URL, http.MethodGet, "/mcp/tools?topicId=top_probe", nil, http.StatusOK, &list)
	if !slices.ContainsFunc(list.Tools, func(tool mcp.Tool) bool { return tool.Name == "probe_sandbox" }) {
		t.Fatal("probe_sandbox was not listed")
	}

	var operator map[string]any
	h.call(http.MethodPost, "/api/nodes/"+target.record.ID+"/sandbox-probes", map[string]any{
		"projectId": projectID, "clone": true,
	}, http.StatusOK, &operator)
	if operator["dir"] != "/srv/work" || operator["capable"] != false {
		t.Fatalf("operator probe = %v", operator)
	}
	var result mcpTestResult
	nodeCall(t, reports.URL, http.MethodPost, "/mcp/calls", map[string]any{
		"topicId": "top_probe", "name": "probe_sandbox",
		"arguments": map[string]any{"id": target.record.ID, "projectId": projectID, "clone": true},
	}, http.StatusOK, &result)
	if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" {
		t.Fatalf("probe_sandbox result = %+v", result)
	}
	var agent map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].Text), &agent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(agent, operator) {
		t.Fatalf("probe_sandbox = %v, operator probe = %v", agent, operator)
	}
}

func TestProbeEligibleFromHubOnlyConfig(t *testing.T) {
	h := newHub(t, "")
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/payments-api")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.PutProjectConfig(t.Context(), h.projectID(t, "acme/payments-api"), store.ProjectConfig{YAML: "network:\n  allow: [example.com]\n"}); err != nil {
		t.Fatal(err)
	}
	var received *protocol.EffectiveSandboxConfig
	node := h.online("probe node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandbox-probes":
			var req struct {
				Project                protocol.ProjectDescriptor       `json:"project"`
				EffectiveSandboxConfig *protocol.EffectiveSandboxConfig `json:"effectiveSandboxConfig"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				return
			}
			if req.Project.Validate() != nil || req.Project.Provider != "github" || req.Project.Instance != api.GithubWeb || req.Project.Namespace != "acme/payments-api" {
				t.Errorf("probe project descriptor: %+v", req.Project)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.EffectiveSandboxConfig == nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"dir": "/srv/work", "capable": true, "eligible": false})
				return
			}
			received = req.EffectiveSandboxConfig
			_ = json.NewEncoder(w).Encode(map[string]any{"dir": "/srv/work", "capable": true, "eligible": true})
		case "/topics/probe/sandbox-file":
			if project := requestedProject(r); project.Validate() != nil || project.Provider != "github" || project.Instance != api.GithubWeb || project.Namespace != "acme/payments-api" {
				t.Errorf("repo fence missing: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: false})
		default:
			http.NotFound(w, r)
		}
	}))
	var answer struct {
		Eligible bool   `json:"eligible"`
		Dir      string `json:"dir"`
	}
	h.call(http.MethodPost, "/api/nodes/"+node.record.ID+"/sandbox-probes", map[string]any{"projectId": h.projectID(t, "acme/payments-api"), "clone": false}, http.StatusOK, &answer)
	if !answer.Eligible || answer.Dir != "/srv/work" || received == nil || received.RuntimeConfigHash == "" {
		t.Fatalf("hub-only probe: %+v stamp %+v", answer, received)
	}
}

func TestGitLabProbeSelectsProjectCatalogBeforeValidatingYAML(t *testing.T) {
	var upstream *httptest.Server
	upstream = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "account-only" || !strings.HasPrefix(r.URL.Path, "/deploy/api/v4/projects/") {
			t.Errorf("wrong provider metadata request: %s", r.URL.Path)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		write(t, w, gitlab.Project{ID: 7, PathWithNamespace: "Group/Sub/api", WebURL: upstream.URL + "/deploy/Group/Sub/api", HTTPURLToRepo: upstream.URL + "/deploy/Group/Sub/api.git", SSHURLToRepo: "git@ssh.example:Group/Sub/api.git"})
	}))
	t.Cleanup(upstream.Close)
	h := newHub(t, "")
	h.api.Client = upstream.Client()
	if _, err := h.store.SaveGitlab(t.Context(), 0, upstream.URL+"/deploy", "account-only", 1, "operator", "GitLab"); err != nil {
		t.Fatal(err)
	}
	project, err := h.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: upstream.URL + "/deploy", Namespace: "Group/Sub/api"})
	if err != nil {
		t.Fatal(err)
	}
	var probes atomic.Int32
	node := h.online("GitLab probe node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandbox-probes":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var req struct {
				Project                protocol.ProjectDescriptor       `json:"project"`
				Source                 *protocol.RepositorySource       `json:"source"`
				Clone                  bool                             `json:"clone"`
				EffectiveSandboxConfig *protocol.EffectiveSandboxConfig `json:"effectiveSandboxConfig"`
			}
			if err := json.Unmarshal(raw, &req); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if req.Project.Provider != project.Provider || req.Project.Instance != project.Instance || req.Project.Namespace != project.Namespace || req.Project.UpstreamID == nil || *req.Project.UpstreamID != 7 || req.Source == nil || req.Source.ValidateProject(req.Project) != nil || !req.Clone || strings.Contains(string(raw), "account-only") {
				t.Errorf("incorrect or credential-bearing probe: %s", raw)
			}
			probes.Add(1)
			if req.EffectiveSandboxConfig == nil {
				write(t, w, map[string]any{"dir": "/srv/gitlab", "capable": true, "eligible": false})
				return
			}
			if req.EffectiveSandboxConfig.RuntimeConfigHash == "" || !strings.Contains(string(req.EffectiveSandboxConfig.YAML), "gitlab") {
				t.Error("GitLab service was not composed")
			}
			write(t, w, map[string]any{"dir": "/srv/gitlab", "capable": true, "eligible": true})
		case "/topics/probe/sandbox-file":
			if selected := requestedProject(r); selected.Validate() != nil || selected.Provider != project.Provider || selected.Instance != project.Instance || selected.Namespace != project.Namespace {
				t.Errorf("file query lost selected deployment: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("upstreamId") != "7" {
				t.Errorf("file query lost newly verified GitLab project ID: %s", r.URL.RawQuery)
			}
			write(t, w, protocol.SandboxFile{Present: true, Bytes: []byte("network: {}\nsecrets:\n  services: [gitlab]\n")})
		default:
			http.NotFound(w, r)
		}
	}))
	var answer struct {
		Eligible bool   `json:"eligible"`
		Dir      string `json:"dir"`
	}
	h.call(http.MethodPost, "/api/nodes/"+node.record.ID+"/sandbox-probes", map[string]any{"projectId": project.ProjectID, "clone": true}, http.StatusOK, &answer)
	if !answer.Eligible || answer.Dir != "/srv/gitlab" || probes.Load() != 2 {
		t.Fatalf("GitLab-only probe did not compose its selected service: %+v, probes %d", answer, probes.Load())
	}
}

func TestProbeWithoutConfigPreservesNodeAnswer(t *testing.T) {
	h := newHub(t, "")
	node := h.online("probe node", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sandbox-probes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dir": "/srv/work", "capable": false, "eligible": false,
				"integrations":  map[string]any{"profiles": nil, "registries": nil, "secrets": nil},
				"registryHosts": nil, "registryDiscovery": nil,
			})
		case "/topics/probe/sandbox-file":
			_ = json.NewEncoder(w).Encode(protocol.SandboxFile{Present: false, HeadCommit: "committed-head"})
		default:
			http.NotFound(w, r)
		}
	}))
	var answer map[string]any
	h.call(http.MethodPost, "/api/nodes/"+node.record.ID+"/sandbox-probes", map[string]any{"projectId": h.projectID(t, "acme/payments-api"), "clone": true}, http.StatusOK, &answer)
	if _, ok := answer["eligible"]; !ok {
		t.Fatalf("probe lost eligibility: %+v", answer)
	}
	if _, ok := answer["integrations"]; !ok {
		t.Fatalf("probe lost integrations: %+v", answer)
	}
	if _, ok := answer["registryDiscovery"]; !ok {
		t.Fatalf("probe lost registry discovery: %+v", answer)
	}
}
