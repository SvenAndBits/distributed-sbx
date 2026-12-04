//go:build sandboxvm

package smoke

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/pty"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
)

const mcpSmokePollInterval = 25 * time.Millisecond

// assertSnapshotMCP reuses the already-running VM and its production-minted
// topic credential. No credential is read back to the host or passed in argv.
func assertSnapshotMCP(t *testing.T, ctx context.Context, hub *sshproof.Hub, source *snapshotSource, manager *snapshotManager, topic string, process *pty.Process) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, terminalWait)
	defer cancel()
	hub.Request(t, ctx, http.MethodPut, "/api/topics/"+topic+"/mcp", []byte(`{"enabled":true}`), http.StatusNoContent)
	hub.Request(t, ctx, http.MethodPut, "/api/topics/"+topic+"/mcp/tools/rename_topic", []byte(`{"level":"approval"}`), http.StatusNoContent)
	guest, err := manager.Sandbox(topic, 1)
	if err != nil {
		t.Fatal(err)
	}
	start := func(tag, tool string, args map[string]string) string {
		t.Helper()
		call, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": tool, "arguments": args},
		})
		if err != nil {
			t.Fatal(err)
		}
		file := "/tmp/distributed-mcp-smoke-" + tag + ".json"
		initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"sandbox-smoke","version":"test"}}}`
		notification := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
		// Keep stdin open until the response: EOF is a cancelled MCP transport,
		// not an instruction to finish queued calls after the caller disconnects.
		command := strings.Join([]string{
			`test -n "${DISTRIBUTED_MCP_TOKEN-}"`,
			`coproc mcp_smoke { ` + vm.LayerMCP + `; }`,
			`mcp_in=${mcp_smoke[1]}; mcp_out=${mcp_smoke[0]}; mcp_pid=$mcp_smoke_PID`,
			`: > ` + file,
			`printf '%s\n' ` + shellQuote(initialize) + " " + shellQuote(notification) + " " + shellQuote(string(call)) + ` >&"$mcp_in"`,
			`while IFS= read -r mcp_line <&"$mcp_out"; do printf '%s\n' "$mcp_line" >> ` + file + `; case "$mcp_line" in *'"id":2,'*) break;; esac; done`,
			`exec {mcp_out}<&-`,
			`exec {mcp_in}>&-`,
			`wait "$mcp_pid"`,
			`callback mcp-` + tag,
		}, "; ")
		writeSnapshotCommand(t, process, command)
		return file
	}
	finish := func(tag, file string, wantError bool, want string) string {
		t.Helper()
		awaitSnapshotProof(t, ctx, source, "mcp-"+tag, process)
		output, err := guest.FS().ReadString(ctx, file)
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(strings.NewReader(output))
		initialized, called := false, false
		var text string
		for {
			var response struct {
				ID     int `json:"id"`
				Result struct {
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
					IsError bool `json:"isError"`
				} `json:"result"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := decoder.Decode(&response); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("MCP %s output: %v: %s", tag, err, output)
			}
			if response.ID == 1 {
				if response.Error != nil {
					t.Fatalf("MCP initialize: %s", response.Error.Message)
				}
				initialized = true
				continue
			}
			if response.ID != 2 || called {
				t.Fatalf("unexpected MCP response ID %d", response.ID)
			}
			called = true
			failed := response.Result.IsError
			if response.Error != nil {
				failed, text = true, response.Error.Message
			} else {
				for _, content := range response.Result.Content {
					if content.Type != "text" {
						t.Fatalf("MCP content type = %q", content.Type)
					}
					text += content.Text
				}
			}
			if failed != wantError || !strings.Contains(text, want) {
				t.Fatalf("MCP %s error = %v, text %q; want error %v and %q", tag, failed, text, wantError, want)
			}
		}
		if !initialized || !called {
			t.Fatalf("MCP %s missing initialize or call response: %s", tag, output)
		}
		return text
	}
	file := start("allow", "get_hub", map[string]string{})
	if text := finish("allow", file, false, ""); !json.Valid([]byte(text)) {
		t.Fatalf("Allow tool returned non-JSON hub data: %q", text)
	}
	file = start("approval", "rename_topic", map[string]string{"name": "MCP approved topic"})
	ticker := time.NewTicker(mcpSmokePollInterval)
	defer ticker.Stop()
	var pendingID string
	for pendingID == "" {
		var listed struct {
			Approvals []struct {
				ID      string `json:"id"`
				TopicID string `json:"topicId"`
				Tool    string `json:"tool"`
			} `json:"approvals"`
		}
		if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/mcp/approvals", nil, http.StatusOK), &listed); err != nil {
			t.Fatal(err)
		}
		for _, approval := range listed.Approvals {
			if approval.TopicID == topic && approval.Tool == "rename_topic" {
				pendingID = approval.ID
			}
		}
		if pendingID == "" {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatal("guest MCP call did not reach hub approval:", ctx.Err())
			}
		}
	}
	hub.Request(t, ctx, http.MethodPost, "/api/mcp/approvals/"+pendingID+"/decision", []byte(`{"decision":"once"}`), http.StatusNoContent)
	finish("approval", file, false, "")
	changed, found, err := hub.Store.FindTopic(ctx, topic)
	if err != nil || !found || changed.Name != "MCP approved topic" {
		t.Fatalf("approved guest call did not rename topic: %+v, found %v, error %v", changed, found, err)
	}
	file = start("blocked", "delete_topic", map[string]string{})
	finish("blocked", file, true, "blocked")
	if _, found, err := hub.Store.FindTopic(ctx, topic); err != nil || !found {
		t.Fatalf("blocked guest call removed topic: found %v, error %v", found, err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/topics/"+topic+"/mcp", []byte(`{"enabled":false}`), http.StatusNoContent)
	file = start("disabled", "get_hub", map[string]string{})
	finish("disabled", file, true, "disabled")
	t.Logf("MCP guest binary → node → tunnel → hubd: Allow, Once, Blocked and disabled topic verified (%s)", topic)
}
