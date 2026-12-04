package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
)

func TestMCPApprovalArgumentProjection(t *testing.T) {
	t.Parallel()
	catalog, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]string{
		"link_gitlab":    `{"instance":"https://gitlab.example","name":"Work","token":"fixture-secret"}`,
		"replace_gitlab": `{"id":"1","instance":"https://gitlab.example","name":"Work","token":"fixture-secret"}`,
	} {
		t.Run(name, func(t *testing.T) {
			var selected mcp.Tool
			for _, tool := range catalog {
				if tool.Name == name {
					selected = tool
				}
			}
			if selected.DefaultLevel != "blocked" {
				t.Fatalf("default changed or tool missing: %+v", selected)
			}
			request, err := selected.Request(t.Context(), json.RawMessage(args), "tpc_mcp")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = request.Body.Close() }()
			projected, err := mcpApprovalArguments(selected, json.RawMessage(args))
			if err != nil {
				t.Fatal(err)
			}
			var original, display map[string]json.RawMessage
			if err := json.Unmarshal([]byte(args), &original); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(projected, &display); err != nil {
				t.Fatal(err)
			}
			original["token"] = json.RawMessage(`"[redacted]"`)
			if !reflect.DeepEqual(original, display) || strings.Contains(string(projected), "fixture-secret") {
				t.Fatalf("projection = %s", projected)
			}
			body, err := io.ReadAll(request.Body)
			if err != nil || !strings.Contains(string(body), `"token":"fixture-secret"`) {
				t.Fatalf("executable body = %s, %v", body, err)
			}
			f := newMCPApprovalFixture(t)
			if err := f.a.Store.SetMCPTopicOverride(t.Context(), "tpc_mcp", name, "approval"); err != nil {
				t.Fatal(err)
			}
			_, done, _ := startHeldMCPCall(t, f, name, json.RawMessage(args))
			select {
			case <-f.ready:
			case result := <-done:
				t.Fatalf("returned before review: %+v", result)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			var raw json.RawMessage
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &raw)
			if bytes.Contains(raw, []byte("fixture-secret")) {
				t.Fatalf("pending response leaks credential: %s", raw)
			}
			var listed struct {
				Approvals []mcpApproval `json:"approvals"`
			}
			if err := json.Unmarshal(raw, &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed.Approvals) != 1 || !bytes.Equal(listed.Approvals[0].Arguments, projected) {
				t.Fatalf("pending projection = %+v", listed)
			}
			f.request(t, "POST", "/api/mcp/approvals/"+listed.Approvals[0].ID+"/decision", map[string]string{"decision": "deny"}, http.StatusNoContent, nil)
			select {
			case result := <-done:
				if result.err != nil || !result.result.IsError {
					t.Fatalf("denied result = %+v", result)
				}
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
		})
	}
}

func TestMCPApprovalProjectionRejectsUnsafeInput(t *testing.T) {
	t.Parallel()
	tool := mcp.Tool{Binding: mcp.Binding{Body: reflect.TypeFor[linkGitlabRequest]()}}
	for _, args := range []string{`null`, `[]`, `{"token":`} {
		if projected, err := mcpApprovalArguments(tool, json.RawMessage(args)); err == nil || projected != nil {
			t.Fatalf("unsafe projection = %s, %v", projected, err)
		}
	}
	tool.Binding.Body = reflect.TypeFor[*linkGitlabRequest]()
	if projected, err := mcpApprovalArguments(tool, json.RawMessage(`{"token":"fixture-secret"}`)); err == nil || projected != nil {
		t.Fatalf("unsupported binding projection = %s, %v", projected, err)
	}
}

func TestMCPCredentialApprovalDispatch(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"once", "always", "deny", "cancel", "expire"} {
		t.Run(decision, func(t *testing.T) {
			const secret = "glpat-fixture-original-\"-\\"
			received := make(chan string, 1)
			upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- r.Header.Get("PRIVATE-TOKEN")
				_, _ = w.Write([]byte(`{"id":42,"username":"operator"}`))
			}))
			t.Cleanup(upstream.Close)
			f := newMCPApprovalFixture(t)
			f.a.Client = upstream.Client()
			args, err := json.Marshal(linkGitlabRequest{Name: "Work", Instance: upstream.URL, Token: secret})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.a.Store.SetMCPTopicOverride(t.Context(), "tpc_mcp", "link_gitlab", "approval"); err != nil {
				t.Fatal(err)
			}
			cancel, done, finished := startHeldMCPCall(t, f, "link_gitlab", args)
			var ticks chan time.Time
			select {
			case ticks = <-f.ready:
			case result := <-done:
				t.Fatalf("returned before approval: %+v", result)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			var listed struct {
				Approvals []mcpApproval `json:"approvals"`
			}
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 1 {
				t.Fatalf("pending = %+v", listed)
			}
			var display linkGitlabRequest
			if err := json.Unmarshal(listed.Approvals[0].Arguments, &display); err != nil {
				t.Fatal(err)
			}
			if display.Token != "[redacted]" || display.Instance != upstream.URL || display.Name != "Work" {
				t.Fatalf("review = %+v", display)
			}
			if links, err := f.a.Store.GitlabLinks(t.Context()); err != nil || len(links) != 0 {
				t.Fatalf("pending call dispatched: %+v, %v", links, err)
			}
			id := listed.Approvals[0].ID
			switch decision {
			case "cancel":
				cancel()
			case "expire":
				ticks <- f.a.now().Add(mcpApprovalLifetime)
			default:
				f.request(t, "POST", "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": decision}, http.StatusNoContent, nil)
			}
			select {
			case result := <-done:
				if decision == "cancel" {
					if result.err == nil {
						t.Fatal("cancellation succeeded")
					}
				} else if result.err != nil || result.status != http.StatusOK || result.result.IsError != (decision != "once" && decision != "always") {
					t.Fatalf("held result = %+v", result)
				}
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			select {
			case <-finished:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			f.request(t, "POST", "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": "always"}, http.StatusConflict, nil)
			links, err := f.a.Store.GitlabLinks(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if decision == "once" || decision == "always" {
				if len(links) != 1 {
					t.Fatalf("approved call not stored: %+v", links)
				}
				if got := <-received; got != secret {
					t.Fatalf("GitLab received %q, want the original credential", got)
				}
				stored, err := f.a.Store.GitlabCredential(t.Context(), links[0].ID)
				if err != nil || stored.Token != secret {
					t.Fatalf("approved original not stored: %v", err)
				}
			} else {
				if len(links) != 0 {
					t.Fatalf("refused call dispatched: %+v", links)
				}
				select {
				case got := <-received:
					t.Fatalf("refused call reached GitLab with %q", got)
				default:
				}
			}
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 0 {
				t.Fatal("finished call remains pending")
			}
		})
	}
}

type heldMCPResult struct {
	status int
	result mcpResult
	err    error
}

func startHeldMCPCall(t *testing.T, f *mcpApprovalFixture, tool string, args json.RawMessage) (context.CancelFunc, <-chan heldMCPResult, <-chan struct{}) {
	t.Helper()
	topic, found, err := f.a.Store.FindTopic(t.Context(), "tpc_mcp")
	if err != nil || !found {
		t.Fatalf("calling topic: found %v, error %v", found, err)
	}
	if err := f.a.Store.SetTopicMCPEnabled(t.Context(), topic.ID, true); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	handler := f.a.Reports()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		handler.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), topic.NodeID)))
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	body, err := json.Marshal(mcpCallRequest{TopicID: topic.ID, Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/mcp/calls", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan heldMCPResult, 1)
	go func() {
		response, err := server.Client().Do(request)
		if err != nil {
			done <- heldMCPResult{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		var result mcpResult
		err = json.NewDecoder(response.Body).Decode(&result)
		done <- heldMCPResult{status: response.StatusCode, result: result, err: err}
	}()
	return cancel, done, finished
}

func TestMCPHeldCallApprovalDispatchAndRevocation(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"once", "always", "deny", "expire", "cancel", "disable", "block"} {
		t.Run(decision, func(t *testing.T) {
			f := newMCPApprovalFixture(t)
			if err := f.a.Store.SetMCPTopicOverride(t.Context(), "tpc_mcp", "rename_topic", "approval"); err != nil {
				t.Fatal(err)
			}
			cancel, done, finished := startHeldMCPCall(t, f, "rename_topic", json.RawMessage(`{"name":"Approved name"}`))
			var ticks chan time.Time
			select {
			case ticks = <-f.ready:
			case result := <-done:
				t.Fatalf("call returned before approval: %+v", result)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			var listed struct {
				Approvals []mcpApproval `json:"approvals"`
			}
			f.request(t, http.MethodGet, "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 1 || listed.Approvals[0].Target == nil || listed.Approvals[0].Target.TopicID != "tpc_mcp" {
				t.Fatalf("resolved approval target = %+v", listed.Approvals)
			}
			id := listed.Approvals[0].ID
			switch decision {
			case "cancel":
				cancel()
			case "expire":
				ticks <- f.a.now().Add(mcpApprovalLifetime)
			case "disable":
				if err := f.a.Store.SetTopicMCPEnabled(t.Context(), "tpc_mcp", false); err != nil {
					t.Fatal(err)
				}
				f.request(t, http.MethodPost, "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": "once"}, http.StatusNoContent, nil)
			case "block":
				if err := f.a.Store.SetMCPTopicOverride(t.Context(), "tpc_mcp", "rename_topic", "blocked"); err != nil {
					t.Fatal(err)
				}
				f.request(t, http.MethodPost, "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": "once"}, http.StatusNoContent, nil)
			default:
				f.request(t, http.MethodPost, "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": decision}, http.StatusNoContent, nil)
			}
			var result heldMCPResult
			select {
			case result = <-done:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			if decision == "cancel" {
				if result.err == nil {
					t.Fatal("cancelled HTTP call returned no error")
				}
			} else if result.err != nil || result.status != http.StatusOK || result.result.IsError != (decision != "once" && decision != "always") {
				t.Fatalf("held result = %+v", result)
			}
			select {
			case <-finished:
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			}
			f.request(t, http.MethodPost, "/api/mcp/approvals/"+id+"/decision", map[string]string{"decision": "always"}, http.StatusConflict, nil)
			topic, found, err := f.a.Store.FindTopic(t.Context(), "tpc_mcp")
			if err != nil || !found {
				t.Fatalf("calling topic after call: found %v, error %v", found, err)
			}
			want := "MCP caller"
			if decision == "once" || decision == "always" {
				want = "Approved name"
			}
			if topic.Name != want {
				t.Fatalf("topic name = %q, want %q", topic.Name, want)
			}
			if decision == "always" {
				overrides, err := f.a.Store.MCPTopicOverrides(t.Context(), "tpc_mcp")
				if err != nil || overrides["rename_topic"] != "" {
					// Allow is this tool's inherited baseline, so Always removes the
					// approval override instead of persisting a redundant row.
					t.Fatalf("Always overrides = %v, error %v", overrides, err)
				}
			}
		})
	}
}
