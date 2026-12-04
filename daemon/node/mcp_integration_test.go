package node_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

// This test lives beside the node only to use its test-only preparation mint.
// All HTTP handlers, SQLite and both ends of the reverse tunnel are real. VM
// preparation and guest process delivery belong to sandbox-smoke, not this test.
func TestMCPGuestRoutesReachHubOverRealTunnel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := storetest.Open(t)
	grant, err := db.CreateEnrollmentToken(ctx, store.TokenGrant{})
	if err != nil {
		t.Fatal(err)
	}
	enrolled, err := db.Enroll(ctx, grant.Token, protocol.EnrollRequest{Name: "MCP node"})
	if err != nil {
		t.Fatal(err)
	}
	const topic = "top_mcp_tunnel"
	if _, err := db.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: enrolled.Node.ID, Name: "Before", Dir: "/work", NameSource: store.NameUser}, "op_mcp", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetTopicMCPEnabled(ctx, topic, true); err != nil {
		t.Fatal(err)
	}
	gate, err := auth.New(db, auth.Config{})
	if err != nil {
		t.Fatal(err)
	}
	hub := &api.API{Store: db, Auth: gate}
	defer hub.Stop()
	operator := httptest.NewServer(hub.Handler())
	defer operator.Close()
	operatorToken, err := db.CreateOperatorSession(ctx, auth.SessionLifetime)
	if err != nil {
		t.Fatal(err)
	}
	n, bearer, retire := node.MCPTestPreparation(topic)
	guest := httptest.NewServer((&httpapi.Server{Node: n}).GuestHandler())
	defer guest.Close()
	listener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	reports := hub.Reports()
	hubHTTP := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reports.ServeHTTP(w, r.WithContext(nodes.Reported(r.Context(), enrolled.Node.ID)))
	})}
	defer func() { _ = hubHTTP.Close() }()
	go func() { _ = hubHTTP.Serve(listener.Streams()) }()
	up, stopTunnel := startControlTunnel(t, ctx, listener, guest.Listener.Addr().String())
	defer stopTunnel()
	n.UseMCP(hublink.NewControl(up).MCP)
	call := func(ctx context.Context, method, path string, body []byte, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, guest.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := guest.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %s %s", method, path, resp.Status, data)
		}
		return data
	}
	binary := filepath.Join(t.TempDir(), "distributed-mcp")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../cmd/distributed-mcp")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build distributed-mcp: %v\n%s", err, output)
	}
	process := exec.CommandContext(ctx, binary)
	process.Env = append(os.Environ(), "DISTRIBUTED_ENDPOINT="+guest.URL, "DISTRIBUTED_MCP_TOKEN="+bearer)
	stdin, err := process.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	process.Stderr = &stderr
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(stdout)
	readRPC := func() []byte {
		t.Helper()
		var response struct {
			Result json.RawMessage
			Error  json.RawMessage
		}
		if err := decoder.Decode(&response); err != nil {
			t.Fatal(err)
		}
		if len(response.Error) > 0 {
			t.Fatalf("MCP JSON-RPC error: %s", response.Error)
		}
		return response.Result
	}
	rpc := func(request string) []byte {
		t.Helper()
		if _, err := fmt.Fprintln(stdin, request); err != nil {
			t.Fatal(err)
		}
		return readRPC()
	}
	rpc(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	list := rpc(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if !strings.Contains(string(list), `"rename_topic"`) || strings.Contains(string(list), `"delete_topic"`) {
		t.Fatalf("tool list: %s", list)
	}
	result := rpc(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"rename_topic","arguments":{"name":"After"}}}`)
	if strings.Contains(string(result), `"isError":true`) {
		t.Fatalf("rename: %s", result)
	}
	changed, found, err := db.FindTopic(ctx, topic)
	if err != nil || !found || changed.Name != "After" {
		t.Fatalf("topic=%+v found=%v err=%v", changed, found, err)
	}
	blocked := call(ctx, "POST", "/mcp/calls", []byte(`{"name":"delete_topic","arguments":{}}`), http.StatusOK)
	if !strings.Contains(string(blocked), `"isError":true`) || !strings.Contains(string(blocked), "blocked") {
		t.Fatalf("blocked: %s", blocked)
	}
	// A held call must survive all three HTTP hops and execute only after Once.
	if err := db.SetMCPTopicOverride(ctx, topic, "rename_topic", "approval"); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"rename_topic","arguments":{"name":"Approved"}}}`); err != nil {
		t.Fatal(err)
	}
	const approvalPollInterval = 10 * time.Millisecond
	ticker := time.NewTicker(approvalPollInterval)
	defer ticker.Stop()
	pendingApproval := func() string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", operator.URL+"/api/mcp/approvals", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+operatorToken)
		resp, err := operator.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var pending struct {
			Approvals []struct{ ID string } `json:"approvals"`
		}
		err = json.NewDecoder(resp.Body).Decode(&pending)
		_ = resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("approvals: %s %v", resp.Status, err)
		}
		if len(pending.Approvals) > 0 {
			return pending.Approvals[0].ID
		}
		return ""
	}
	waitApproval := func(present bool) string {
		t.Helper()
		for {
			id := pendingApproval()
			if (id != "") == present {
				return id
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("approval presence did not become %v", present)
			}
		}
	}
	approvalID := waitApproval(true)
	before, _, err := db.FindTopic(ctx, topic)
	if err != nil || before.Name != "After" {
		t.Fatal("held call executed before approval")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", operator.URL+"/api/mcp/approvals/"+approvalID+"/decision", strings.NewReader(`{"decision":"once"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+operatorToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := operator.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("decision: %s", resp.Status)
	}
	if result := readRPC(); strings.Contains(string(result), `"isError":true`) {
		t.Fatalf("approved: %s", result)
	}
	after, _, err := db.FindTopic(ctx, topic)
	if err != nil || after.Name != "Approved" {
		t.Fatalf("approved topic=%+v err=%v", after, err)
	}
	if _, err := fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"rename_topic","arguments":{"name":"Cancelled"}}}`); err != nil {
		t.Fatal(err)
	}
	waitApproval(true)
	cancelled := rpc(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":5}}`)
	if !strings.Contains(string(cancelled), `"isError":true`) {
		t.Fatalf("cancelled call=%s", cancelled)
	}
	waitApproval(false)
	unchanged, _, err := db.FindTopic(ctx, topic)
	if err != nil || unchanged.Name != "Approved" {
		t.Fatal("cancelled call executed")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := process.Wait(); err != nil {
		t.Fatalf("distributed-mcp: %v\n%s", err, &stderr)
	}
	if err := db.SetTopicMCPEnabled(ctx, topic, false); err != nil {
		t.Fatal(err)
	}
	if data := call(ctx, "GET", "/mcp/tools", nil, http.StatusBadGateway); !strings.Contains(string(data), "disabled") {
		t.Fatalf("disabled: %s", data)
	}
	retire()
	call(ctx, "GET", "/mcp/tools", nil, http.StatusUnauthorized)
}
