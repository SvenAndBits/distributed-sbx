package vm

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// nodeHookGroup is the matcher group the node writes for one hook event.
func nodeHookGroup(event string) map[string]any {
	return map[string]any{"hooks": []any{map[string]any{"type": "command", "command": claudeInstructionHooks()[event]}}}
}

// runHookCommand runs a hook command the way Claude Code does, through a real
// shell, with an empty environment, so the command cannot depend on PATH.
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

// Handlers the node did not write are kept in the events it manages, in their
// groups and order: a handler without a command, an entry that is not an
// object, and a group of several operator handlers.
func TestClaudeInstructionHooksKeepForeignHandlers(t *testing.T) {
	groups := func() []any {
		return []any{
			map[string]any{"hooks": []any{map[string]any{"type": "prompt", "prompt": "own"}}},
			map[string]any{"hooks": []any{"not an object", 7.0, nil}},
			map[string]any{"matcher": "startup", "hooks": []any{
				map[string]any{"type": "command", "command": "true"},
				map[string]any{"type": "command", "command": "printf own", "timeout": 5.0},
			}},
		}
	}
	document := map[string]any{"hooks": map[string]any{"SessionStart": groups(), "SubagentStart": groups()}}
	want := map[string]any{"hooks": map[string]any{
		"SessionStart":  append(groups(), nodeHookGroup("SessionStart")),
		"SubagentStart": append(groups(), nodeHookGroup("SubagentStart")),
	}}
	for write := range 2 {
		mergeClaudeInstructionHooks(document)
		if !reflect.DeepEqual(document, want) {
			t.Fatalf("settings after write %d = %v", write+1, document)
		}
	}
}

// With MCP off, an existing settings file keeps the operator's content and
// gets the hooks.
func TestClaudeSettingsKeepOperatorContentWithMCPOff(t *testing.T) {
	guest := &hostSeedGuest{dir: t.TempDir()}
	settings := filepath.Join(guest.dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	const existing = `{"model":"kept","disableAllHooks":true,"permissions":{"allow":["Bash(ls)"]},` +
		`"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"true"}]}]}}`
	if err := os.WriteFile(settings, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := configureClaudeCode(t.Context(), guest, false, nil); err != nil {
		t.Fatalf("MCP off: %v", err)
	}

	want := map[string]any{
		"model":           "kept",
		"disableAllHooks": true,
		"permissions":     map[string]any{"allow": []any{"Bash(ls)"}},
		"hooks": map[string]any{
			"PreToolUse":    []any{map[string]any{"matcher": "Bash", "hooks": []any{map[string]any{"type": "command", "command": "true"}}}},
			"SessionStart":  []any{nodeHookGroup("SessionStart")},
			"SubagentStart": []any{nodeHookGroup("SubagentStart")},
		},
	}
	if document := readJSON(t, settings); !reflect.DeepEqual(document, want) {
		t.Errorf("settings = %v", document)
	}
}

// With MCP off, an empty settings file is written anew without a notice, as
// with MCP on.
func TestEmptyClaudeSettingsGetTheHooksWithMCPOff(t *testing.T) {
	for name, content := range map[string]string{"empty": "", "whitespace": " \n\t\n"} {
		t.Run(name, func(t *testing.T) {
			guest := &hostSeedGuest{dir: t.TempDir()}
			settings := filepath.Join(guest.dir, ".claude", "settings.json")
			if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(settings, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			notices := &recordedNotices{}

			if err := configureClaudeCode(t.Context(), guest, false, notices.report); err != nil {
				t.Fatalf("MCP off: %v", err)
			}

			want := map[string]any{"hooks": map[string]any{
				"SessionStart":  []any{nodeHookGroup("SessionStart")},
				"SubagentStart": []any{nodeHookGroup("SubagentStart")},
			}}
			if document := readJSON(t, settings); !reflect.DeepEqual(document, want) {
				t.Errorf("settings = %v", document)
			}
			moved, err := filepath.Glob(settings + ".malformed-*")
			if err != nil || len(moved) != 0 {
				t.Errorf("an empty file was moved aside: %v (%v)", moved, err)
			}
			if len(notices.progress) != 0 {
				t.Errorf("an empty file produced reports: %+v", notices.progress)
			}
		})
	}
}

// With MCP off, a malformed settings file is moved aside and reported, and a
// new one with the hooks is written, as with MCP on.
func TestMalformedClaudeSettingsIsMovedAsideWithMCPOff(t *testing.T) {
	guest := &hostSeedGuest{dir: t.TempDir()}
	settings := filepath.Join(guest.dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	const malformed = `{"hooks": {"SessionStart": [`
	if err := os.WriteFile(settings, []byte(malformed), 0o600); err != nil {
		t.Fatal(err)
	}
	notices := &recordedNotices{}

	if err := configureClaudeCode(t.Context(), guest, false, notices.report); err != nil {
		t.Fatalf("MCP off: %v", err)
	}

	moved, err := filepath.Glob(settings + ".malformed-*")
	if err != nil || len(moved) != 1 {
		t.Fatalf("moved-aside files: %v (%v), want one", moved, err)
	}
	if !regexp.MustCompile(`\.malformed-\d{8}T\d{6}Z$`).MatchString(moved[0]) {
		t.Errorf("moved-aside name %s is not timestamped in UTC", moved[0])
	}
	if kept, err := os.ReadFile(moved[0]); err != nil || string(kept) != malformed {
		t.Errorf("moved-aside file holds %q (%v), want the malformed original", kept, err)
	}
	want := map[string]any{"hooks": map[string]any{
		"SessionStart":  []any{nodeHookGroup("SessionStart")},
		"SubagentStart": []any{nodeHookGroup("SubagentStart")},
	}}
	if document := readJSON(t, settings); !reflect.DeepEqual(document, want) {
		t.Errorf("settings = %v", document)
	}
	if len(notices.progress) != 1 || notices.progress[0].Notice == nil || notices.progress[0].Notice.Key != "malformed:"+claudeSettingsPath {
		t.Fatalf("reports are %+v, want one notice for %s", notices.progress, claudeSettingsPath)
	}

	if err := configureClaudeCode(t.Context(), guest, false, notices.report); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if again, _ := filepath.Glob(settings + ".malformed-*"); len(again) != 1 || len(notices.progress) != 1 {
		t.Errorf("a valid file was moved aside again: %v, reports %+v", again, notices.progress)
	}
}
