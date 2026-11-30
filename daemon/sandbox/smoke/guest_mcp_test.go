//go:build sandboxvm

package smoke

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/vm"
)

// The guest-wide harness documents the hub MCP server is written into, and one
// unrelated key per document that a login or the image put there first.
var guestMCPDocuments = []struct {
	path, key string
	value     any
}{
	{"$HOME/.claude.json", "autoUpdates", false},
	{"$HOME/.claude/settings.json", "env", map[string]any{"DISTRIBUTED_SMOKE_KEEP": "1"}},
	{"$HOME/.config/opencode/opencode.json", "$schema", "https://opencode.ai/config.json"},
}

// seedGuestMCPDocuments adds the unrelated keys before preparation, merged into
// whatever the image already ships in those documents.
func seedGuestMCPDocuments(t *testing.T, s *smoke) {
	t.Helper()
	for _, document := range guestMCPDocuments {
		content := readGuestJSON(t, s, document.path)
		content[document.key] = document.value
		encoded, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		s.must(t, `mkdir -p "$(dirname "`+document.path+`")" && printf %s `+base64.StdEncoding.EncodeToString(encoded)+` | base64 -d > "`+document.path+`"`)
	}
}

// readGuestJSON reads one guest JSON document, or an empty one when absent.
func readGuestJSON(t *testing.T, s *smoke, path string) map[string]any {
	t.Helper()
	body := s.must(t, `if [ -e "`+path+`" ]; then cat "`+path+`"; else printf '{}'; fi`)
	content := map[string]any{}
	if err := json.Unmarshal([]byte(body), &content); err != nil {
		t.Fatalf("%s is not a JSON object: %v, %q", path, err, body)
	}
	return content
}

// stepGuestMCPConfig checks what a hand-started Claude Code or OpenCode finds:
// after a preparation with MCP on, the hub MCP server and its pre-allow in the
// guest-wide documents beside the keys that were there before; after a refresh
// with MCP off, neither, and the other keys still there. Claude Code's agent
// instruction hooks are there in both cases.
func stepGuestMCPConfig(t *testing.T, s *smoke) {
	requireGuestMCP(t, s, true)
	if err := vm.RefreshGuestHarness(s.ctx, s.sandbox(t), s.cfg, vm.OpenCodeWork(s.cfg.Harnesses, nil), false, nil); err != nil {
		t.Fatal(err)
	}
	requireGuestMCP(t, s, false)
}

func requireGuestMCP(t *testing.T, s *smoke, enabled bool) {
	t.Helper()
	documents := map[string]map[string]any{}
	for _, document := range guestMCPDocuments {
		content := readGuestJSON(t, s, document.path)
		if !reflect.DeepEqual(content[document.key], document.value) {
			t.Errorf("%s lost %s: %v", document.path, document.key, content[document.key])
		}
		documents[document.path] = content
	}

	claudeServers, _ := documents["$HOME/.claude.json"]["mcpServers"].(map[string]any)
	claudeServer, _ := claudeServers["distributed-hub"].(map[string]any)
	if enabled != (claudeServer != nil) || enabled && (claudeServer["command"] != vm.LayerMCP || claudeServer["type"] != "stdio") {
		t.Errorf("~/.claude.json mcpServers = %v, want distributed-hub registered: %t", claudeServers, enabled)
	}
	permissions, _ := documents["$HOME/.claude/settings.json"]["permissions"].(map[string]any)
	allow, _ := permissions["allow"].([]any)
	if slices.Contains(allow, any("mcp__distributed-hub")) != enabled {
		t.Errorf("~/.claude/settings.json permissions = %v, want mcp__distributed-hub allowed: %t", permissions, enabled)
	}
	// The agent instruction hooks are written whatever the MCP setting.
	hooks, _ := documents["$HOME/.claude/settings.json"]["hooks"].(map[string]any)
	for _, event := range []string{"SessionStart", "SubagentStart"} {
		encoded, err := json.Marshal(hooks[event])
		if err != nil {
			t.Fatal(err)
		}
		if groups, _ := hooks[event].([]any); len(groups) != 1 || !strings.Contains(string(encoded), vm.LayerFleet+" list") {
			t.Errorf("~/.claude/settings.json hooks.%s = %s, want one hook naming %s list", event, encoded, vm.LayerFleet)
		}
	}

	openCode := documents["$HOME/.config/opencode/opencode.json"]
	mcp, _ := openCode["mcp"].(map[string]any)
	servers, _ := mcp["servers"].(map[string]any)
	server, _ := servers["distributed-hub"].(map[string]any)
	if enabled != (server != nil) || enabled && (server["codemode"] != false || !reflect.DeepEqual(server["command"], []any{vm.LayerMCP})) {
		t.Errorf("opencode.json mcp = %v, want distributed-hub registered with codemode false: %t", mcp, enabled)
	}
	rules, _ := openCode["permissions"].([]any)
	allowed := slices.ContainsFunc(rules, func(rule any) bool {
		entry, _ := rule.(map[string]any)
		return entry["action"] == "distributed-hub_*" && entry["effect"] == "allow"
	})
	if allowed != enabled {
		t.Errorf("opencode.json permissions = %v, want distributed-hub_* allowed: %t", rules, enabled)
	}
}
