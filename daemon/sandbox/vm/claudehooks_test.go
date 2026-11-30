package vm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// nodeHookGroup is the matcher group the node writes for one hook event.
func nodeHookGroup(event string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": claudeInstructionHooks()[event]}}}
}

// runHookCommand runs a hook command the way Claude Code does, through a real
// shell, with an empty environment: no PATH and no DISTRIBUTED_* variable.
func runHookCommand(t *testing.T, command string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
	cmd.Env = []string{}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("hook command failed: %v", err)
	}
	return string(out)
}

// The text names the guest tools by absolute path and leaves no placeholder.
func TestAgentInstructionsNameTheGuestTools(t *testing.T) {
	text := agentInstructions()
	for _, want := range []string{"distributed-sbx sandbox topic", LayerFleet + " list", LayerVault + " list", "/opt/distributed/share/sandbox-builds.md"} {
		if !strings.Contains(text, want) {
			t.Errorf("the instructions lack %q", want)
		}
	}
	if strings.Contains(text, "{tool}") {
		t.Error("the instructions still hold the {tool} placeholder")
	}
	if strings.Count(text, "\n\n") != 3 {
		t.Errorf("the instructions are not four paragraphs:\n%s", text)
	}
}

// Run by a shell without PATH or environment, the SessionStart command prints
// the text as it is and the SubagentStart command prints it as
// additionalContext, single quotes and angle brackets included.
func TestClaudeInstructionHookCommandsPrintTheText(t *testing.T) {
	text := agentInstructions()
	if !strings.Contains(text, "'") {
		t.Fatal("the text holds no single quote; the quoting is not exercised")
	}
	commands := claudeInstructionHooks()

	if got := runHookCommand(t, commands["SessionStart"]); got != text+"\n" {
		t.Errorf("SessionStart printed %q, want the text and a newline", got)
	}

	var output struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(runHookCommand(t, commands["SubagentStart"])), &output); err != nil {
		t.Fatalf("SubagentStart did not print JSON: %v", err)
	}
	if output.HookSpecificOutput.HookEventName != "SubagentStart" || output.HookSpecificOutput.AdditionalContext != text {
		t.Errorf("SubagentStart printed %+v", output)
	}
}

// A document without hooks gets exactly the two node hooks.
func TestClaudeInstructionHooksAreWrittenIntoAFreshDocument(t *testing.T) {
	document := map[string]any{}
	mergeClaudeInstructionHooks(document)

	want := map[string]any{"hooks": map[string]any{
		"SessionStart":  []any{nodeHookGroup("SessionStart")},
		"SubagentStart": []any{nodeHookGroup("SubagentStart")},
	}}
	if !reflect.DeepEqual(document, want) {
		t.Fatalf("settings = %v", document)
	}
}

// The operator's own hooks, of the node's events and of others, and every
// other setting stay; a repeated write changes nothing.
func TestClaudeInstructionHooksKeepTheOperatorsHooks(t *testing.T) {
	ownSession := map[string]any{"matcher": "startup", "hooks": []any{map[string]any{"type": "command", "command": "printf '%s\\n' own"}}}
	ownTool := map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{"type": "command", "command": "true"}}}
	document := map[string]any{
		"model":       "kept",
		"permissions": map[string]any{"allow": []any{"Bash(ls)"}},
		"hooks": map[string]any{
			"SessionStart": []any{ownSession},
			"PreToolUse":   []any{ownTool},
		},
	}
	want := map[string]any{
		"model":       "kept",
		"permissions": map[string]any{"allow": []any{"Bash(ls)"}},
		"hooks": map[string]any{
			"SessionStart":  []any{ownSession, nodeHookGroup("SessionStart")},
			"SubagentStart": []any{nodeHookGroup("SubagentStart")},
			"PreToolUse":    []any{ownTool},
		},
	}
	for write := range 3 { // A restart must not add a second hook.
		mergeClaudeInstructionHooks(document)
		if !reflect.DeepEqual(document, want) {
			t.Fatalf("settings after write %d = %v", write+1, document)
		}
	}
}

// A hook an older node wrote with another text is replaced, also where the
// operator moved it into a matcher group beside a hook of their own.
func TestClaudeInstructionHooksReplaceAnOlderText(t *testing.T) {
	older := map[string]any{"type": "command", "command": claudeInstructionHookCommand("an older text")}
	own := map[string]any{"type": "command", "command": "true"}
	document := map[string]any{"hooks": map[string]any{
		"SessionStart":  []any{map[string]any{"hooks": []any{older}}},
		"SubagentStart": []any{map[string]any{"matcher": "Explore", "hooks": []any{own, older}}},
	}}
	mergeClaudeInstructionHooks(document)

	want := map[string]any{"hooks": map[string]any{
		"SessionStart":  []any{nodeHookGroup("SessionStart")},
		"SubagentStart": []any{map[string]any{"matcher": "Explore", "hooks": []any{own}}, nodeHookGroup("SubagentStart")},
	}}
	if !reflect.DeepEqual(document, want) {
		t.Fatalf("settings = %v", document)
	}
}

// Values of a shape Claude Code cannot read are replaced where the node writes
// and left where it does not.
func TestClaudeInstructionHooksReplaceWrongShapes(t *testing.T) {
	document := map[string]any{"hooks": "not an object"}
	mergeClaudeInstructionHooks(document)
	hooks, _ := document["hooks"].(map[string]any)
	if !reflect.DeepEqual(hooks["SessionStart"], []any{nodeHookGroup("SessionStart")}) {
		t.Fatalf("hooks = %v", document["hooks"])
	}

	document = map[string]any{"hooks": map[string]any{"SessionStart": "not a list", "SubagentStart": []any{"not a group", map[string]any{"hooks": "not a list"}}}}
	mergeClaudeInstructionHooks(document)
	want := map[string]any{"hooks": map[string]any{
		"SessionStart":  []any{nodeHookGroup("SessionStart")},
		"SubagentStart": []any{"not a group", map[string]any{"hooks": "not a list"}, nodeHookGroup("SubagentStart")},
	}}
	if !reflect.DeepEqual(document, want) {
		t.Fatalf("settings = %v", document)
	}
}

// With MCP off and no documents in the guest, ~/.claude/settings.json is still
// written, with the hooks and no allow rule, and ~/.claude.json is not created.
// With MCP on, the same document holds the hooks and the allow rule.
func TestClaudeSettingsGetTheHooksWhateverTheMCPSetting(t *testing.T) {
	guest := &hostSeedGuest{dir: t.TempDir()}
	settings := filepath.Join(guest.dir, ".claude", "settings.json")
	wantHooks := map[string]any{
		"SessionStart":  []any{nodeHookGroup("SessionStart")},
		"SubagentStart": []any{nodeHookGroup("SubagentStart")},
	}

	for range 2 { // Preparation, then restart.
		if err := configureClaudeCode(t.Context(), guest, false, nil); err != nil {
			t.Fatalf("MCP off: %v", err)
		}
	}
	document := readJSON(t, settings)
	if !reflect.DeepEqual(document, map[string]any{"hooks": wantHooks}) {
		t.Errorf("settings with MCP off = %v", document)
	}
	if _, err := os.Stat(filepath.Join(guest.dir, ".claude.json")); !os.IsNotExist(err) {
		t.Errorf("~/.claude.json was created with MCP off: %v", err)
	}

	if err := configureClaudeCode(t.Context(), guest, true, nil); err != nil {
		t.Fatalf("MCP on: %v", err)
	}
	document = readJSON(t, settings)
	want := map[string]any{"hooks": wantHooks, "permissions": map[string]any{"allow": []any{claudeHubMCPAllow}}}
	if !reflect.DeepEqual(document, want) {
		t.Errorf("settings with MCP on = %v", document)
	}
	guest.requireSmallCommandLines(t)
}
