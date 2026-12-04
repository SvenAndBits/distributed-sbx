package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/mcp"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestMCPApprovalProjectionPreservesOmittedCredentials(t *testing.T) {
	t.Parallel()
	// A request may omit its credential field; the projection adds none.
	tool := mcp.Tool{Binding: mcp.Binding{Body: reflect.TypeFor[linkGitlabRequest]()}}
	args := json.RawMessage(`{"id":"1","instance":"https://gitlab.example","name":"Work"}`)
	projected, err := mcpApprovalArguments(tool, args)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(projected, args) {
		t.Fatalf("omitted credential changed: %s", projected)
	}
	// Untagged bindings keep every supplied argument, including credential-like
	// text: the policy uses declarations, not name or value heuristics.
	plain := json.RawMessage(`{"name":"token=visible"}`)
	projected, err = mcpApprovalArguments(mcp.Tool{}, plain)
	if err != nil || !bytes.Equal(projected, plain) {
		t.Fatalf("ordinary projection = %s, %v", projected, err)
	}
}

type mcpApprovalFixture struct {
	a      *API
	server *httptest.Server
	ready  chan chan time.Time
	now    atomic.Pointer[time.Time]
	tool   string
}

func newMCPApprovalFixture(t *testing.T) *mcpApprovalFixture {
	t.Helper()
	h := newInternalHub(t)
	if _, err := createTestTopic(t.Context(), h.api.Store, store.Topic{ID: "tpc_mcp", NodeID: h.mine, Name: "MCP caller"}); err != nil {
		t.Fatal(err)
	}
	if _, err := createTestTopic(t.Context(), h.api.Store, store.Topic{ID: "tpc_other", NodeID: h.mine, Name: "Other caller"}); err != nil {
		t.Fatal(err)
	}
	catalog, err := mcpCatalog()
	if err != nil {
		t.Fatal(err)
	}
	f := &mcpApprovalFixture{a: h.api, ready: make(chan chan time.Time, maxMCPApprovalsPerTopic+1)}
	for _, tool := range catalog {
		if tool.DefaultLevel == "approval" {
			f.tool = tool.Name
			break
		}
	}
	if f.tool == "" {
		t.Fatal("catalog has no approval tool")
	}
	start := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	f.now.Store(&start)
	f.a.Now = func() time.Time { return *f.now.Load() }
	f.a.mcpApprovalTimer = func(d time.Duration) (<-chan time.Time, func()) {
		if d != mcpApprovalLifetime {
			panic("unexpected MCP approval lifetime")
		}
		ticks := make(chan time.Time, 1)
		f.ready <- ticks
		return ticks, func() {}
	}
	// Exercise the production inner operator mux over real loopback HTTP. Login
	// middleware is covered by the public settings tests and API auth suite.
	f.server = httptest.NewServer(f.a.OperatorHandler())
	t.Cleanup(f.server.Close)
	return f
}

func (f *mcpApprovalFixture) request(t *testing.T, method, path string, body any, status int, into any) {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	response, err := f.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != status {
		t.Fatalf("%s %s = %d: %s", method, path, response.StatusCode, raw)
	}
	if into != nil {
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *mcpApprovalFixture) start(t *testing.T, id, topic string) (context.CancelFunc, <-chan error, chan time.Time) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- f.a.awaitMCPApproval(ctx, mcpApproval{
			ID: id, TopicID: topic, Tool: f.tool,
			Arguments: json.RawMessage(`{"topicId":"tpc_mine"}`),
			Target:    &mcpApprovalTarget{TopicID: "tpc_mine"},
		})
	}()
	select {
	case ticks := <-f.ready:
		return cancel, done, ticks
	case err := <-done:
		t.Fatalf("approval failed before pending: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("approval did not become pending")
	}
	return cancel, done, nil
}

func approvalResult(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("approval did not finish")
		return nil
	}
}

func TestMCPApprovalDecisions(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"once", "always", "deny"} {
		t.Run(decision, func(t *testing.T) {
			f := newMCPApprovalFixture(t)
			_, done, _ := f.start(t, "pending", "tpc_mcp")
			var listed struct {
				Approvals []mcpApproval `json:"approvals"`
			}
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 1 {
				t.Fatalf("pending = %+v", listed)
			}
			approval := listed.Approvals[0]
			if approval.TopicName != "MCP caller" || approval.Tool != f.tool || approval.Target.TopicID != "tpc_mine" || string(approval.Arguments) != `{"topicId":"tpc_mine"}` || !approval.ExpiresAt.Equal(f.a.now().Add(5*time.Minute)) {
				t.Fatalf("review fields = %+v", approval)
			}
			f.request(t, "POST", "/api/mcp/approvals/pending/decision", map[string]string{"decision": decision}, http.StatusNoContent, nil)
			err := approvalResult(t, done)
			if decision == "deny" && !errors.Is(err, errMCPApprovalDenied) || decision != "deny" && err != nil {
				t.Fatalf("decision %s: %v", decision, err)
			}
			overrides, err := f.a.Store.MCPTopicOverrides(t.Context(), "tpc_mcp")
			if err != nil {
				t.Fatal(err)
			}
			if decision == "always" && overrides[f.tool] != "allow" || decision != "always" && len(overrides) != 0 {
				t.Fatalf("overrides after %s = %v", decision, overrides)
			}
			f.request(t, "POST", "/api/mcp/approvals/pending/decision", map[string]string{"decision": "once"}, http.StatusConflict, nil)
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 0 {
				t.Fatalf("decided call still pending: %+v", listed)
			}
		})
	}
}

func TestMCPApprovalCancellationAndExpiry(t *testing.T) {
	t.Parallel()
	for _, cancelCall := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelCall), func(t *testing.T) {
			f := newMCPApprovalFixture(t)
			cancel, done, ticks := f.start(t, "pending", "tpc_mcp")
			want := errMCPApprovalExpired
			if cancelCall {
				cancel()
				want = context.Canceled
			} else {
				now := f.a.now().Add(mcpApprovalLifetime)
				f.now.Store(&now)
				ticks <- now
			}
			if err := approvalResult(t, done); !errors.Is(err, want) {
				t.Fatalf("held result = %v, want %v", err, want)
			}
			f.request(t, "POST", "/api/mcp/approvals/pending/decision", map[string]string{"decision": "always"}, http.StatusConflict, nil)
			overrides, err := f.a.Store.MCPTopicOverrides(t.Context(), "tpc_mcp")
			if err != nil || len(overrides) != 0 {
				t.Fatalf("late decision persisted: %v, %v", overrides, err)
			}
			var listed struct {
				Approvals []mcpApproval `json:"approvals"`
			}
			f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
			if len(listed.Approvals) != 0 {
				t.Fatal("cancelled/expired approval still listed")
			}
		})
	}
}

func TestMCPApprovalCapIsPerTopic(t *testing.T) {
	t.Parallel()
	f := newMCPApprovalFixture(t)
	for i := range maxMCPApprovalsPerTopic {
		cancel, done, _ := f.start(t, fmt.Sprintf("pending-%d", i), "tpc_mcp")
		defer func() { cancel(); _ = approvalResult(t, done) }()
	}
	if err := f.a.awaitMCPApproval(t.Context(), mcpApproval{TopicID: "tpc_mcp", Tool: f.tool}); err == nil || !strings.Contains(err.Error(), fmt.Sprint(maxMCPApprovalsPerTopic)) {
		t.Fatalf("cap = %v", err)
	}
	cancel, done, _ := f.start(t, "other", "tpc_other")
	cancel()
	if err := approvalResult(t, done); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestMCPApprovalRejectsExpiredDecisionBeforeTimerFires(t *testing.T) {
	t.Parallel()
	f := newMCPApprovalFixture(t)
	_, done, ticks := f.start(t, "pending", "tpc_mcp")
	now := f.a.now().Add(mcpApprovalLifetime)
	f.now.Store(&now)
	f.request(t, "POST", "/api/mcp/approvals/pending/decision", map[string]string{"decision": "once"}, http.StatusConflict, nil)
	ticks <- now
	if err := approvalResult(t, done); !errors.Is(err, errMCPApprovalExpired) {
		t.Fatal(err)
	}
}

func TestMCPCancelledHTTPApprovalCannotRunAfterLateAlways(t *testing.T) {
	t.Parallel()
	f := newMCPApprovalFixture(t)
	finished := make(chan error, 1)
	var dispatched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		err := f.a.awaitMCPApproval(r.Context(), mcpApproval{ID: "held-http", TopicID: "tpc_mcp", Tool: f.tool, Arguments: json.RawMessage(`{}`)})
		if err == nil {
			dispatched.Add(1)
		}
		finished <- err
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, bytes.NewReader([]byte(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	clientDone := make(chan error, 1)
	go func() {
		response, err := server.Client().Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		clientDone <- err
	}()
	select {
	case <-f.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("HTTP approval did not become pending")
	}
	var listed struct {
		Approvals []mcpApproval `json:"approvals"`
	}
	f.request(t, "GET", "/api/mcp/approvals", nil, http.StatusOK, &listed)
	if len(listed.Approvals) != 1 || listed.Approvals[0].ID != "held-http" {
		t.Fatalf("pending = %+v", listed)
	}
	cancel()
	if err := approvalResult(t, finished); !errors.Is(err, context.Canceled) {
		t.Fatalf("server cancellation = %v", err)
	}
	if err := approvalResult(t, clientDone); !errors.Is(err, context.Canceled) {
		t.Fatalf("client cancellation = %v", err)
	}
	f.request(t, "POST", "/api/mcp/approvals/held-http/decision", map[string]string{"decision": "always"}, http.StatusConflict, nil)
	if dispatched.Load() != 0 {
		t.Fatal("cancelled call dispatched")
	}
	overrides, err := f.a.Store.MCPTopicOverrides(t.Context(), "tpc_mcp")
	if err != nil || len(overrides) != 0 {
		t.Fatalf("late Always persisted: %v, %v", overrides, err)
	}
}
