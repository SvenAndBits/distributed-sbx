package vm

import (
	"reflect"
	"testing"
)

const workDirSeed = "/root/topic"

func TestMergeClaudeConfigAnswersTheFirstRunQuestions(t *testing.T) {
	document := map[string]any{}
	mergeClaudeConfig(document, workDirSeed, "")

	if document["hasCompletedOnboarding"] != true {
		t.Errorf("hasCompletedOnboarding is %v, want true", document["hasCompletedOnboarding"])
	}
	// The theme a Claude Code run with no keystroke was given. A guest with no theme
	// may be a guest on the theme picker, which is the prompt this whole file
	// exists to keep nobody waiting on.
	if document["theme"] != "dark" {
		t.Errorf("theme is %v, want dark", document["theme"])
	}
	project := projectEntry(t, document, workDirSeed)
	if project["hasTrustDialogAccepted"] != true {
		t.Errorf("hasTrustDialogAccepted is %v, want true", project["hasTrustDialogAccepted"])
	}
	if project["hasCompletedProjectOnboarding"] != true {
		t.Errorf("hasCompletedProjectOnboarding is %v, want true", project["hasCompletedProjectOnboarding"])
	}
	// No declared key means no key question to answer, and an approval nobody
	// asked for would be an answer to a question about some other key.
	if _, ok := document["customApiKeyResponses"]; ok {
		t.Errorf("a project that declared no key got %v", document["customApiKeyResponses"])
	}
}

// The approval Claude Code records is the key's last twenty characters, which
// is the rule Claude Code applies when it records one.
func TestMergeClaudeConfigApprovesTheDeclaredKey(t *testing.T) {
	const key = "distributed-secret-0123456789abcdef0123"
	document := map[string]any{}
	mergeClaudeConfig(document, workDirSeed, key)

	responses, ok := document["customApiKeyResponses"].(map[string]any)
	if !ok {
		t.Fatalf("customApiKeyResponses is %#v", document["customApiKeyResponses"])
	}
	if want := []any{"0123456789abcdef0123"}; !reflect.DeepEqual(responses["approved"], want) {
		t.Errorf("approved is %#v, want %#v", responses["approved"], want)
	}
	// The fixture writes the empty rejected list beside the approval; a
	// document that answers the question with only half of what the one known
	// good document holds is a document nobody has run.
	if rejected, ok := responses["rejected"].([]any); !ok || len(rejected) != 0 {
		t.Errorf("rejected is %#v, want an empty list", responses["rejected"])
	}
}

// A key at or below the fragment's length is written whole rather than sliced
// into an empty string.
func TestMergeClaudeConfigApprovesAShortKeyWhole(t *testing.T) {
	const key = "short-key"
	document := map[string]any{}
	mergeClaudeConfig(document, workDirSeed, key)

	responses := document["customApiKeyResponses"].(map[string]any)
	if want := []any{key}; !reflect.DeepEqual(responses["approved"], want) {
		t.Errorf("approved is %#v, want %#v", responses["approved"], want)
	}
}

// The image may already ship a ~/.claude.json. Seeding is a merge: what was
// there is still there afterwards, including another directory's trust and an
// approval for another key.
func TestMergeClaudeConfigPreservesWhatTheImageShipped(t *testing.T) {
	document := map[string]any{
		"theme":                  "light",
		"hasCompletedOnboarding": false,
		"projects": map[string]any{
			"/root/other": map[string]any{"hasTrustDialogAccepted": true},
			workDirSeed:   map[string]any{"allowedTools": []any{"Bash"}},
		},
		"customApiKeyResponses": map[string]any{
			"approved": []any{"another-key-fragment"},
			"rejected": []any{},
		},
	}
	mergeClaudeConfig(document, workDirSeed, "distributed-secret-0123456789abcdef0123")

	// The seed's own theme does not overwrite one the image chose: it is
	// written to stop a picker appearing, not to decide how the guest looks.
	if document["theme"] != "light" {
		t.Errorf("theme is %v — the image's own choice was overwritten", document["theme"])
	}
	if document["hasCompletedOnboarding"] != true {
		t.Errorf("hasCompletedOnboarding is %v, want the seed's true", document["hasCompletedOnboarding"])
	}
	other := projectEntry(t, document, "/root/other")
	if other["hasTrustDialogAccepted"] != true {
		t.Errorf("another directory's trust entry reads %#v", other)
	}
	project := projectEntry(t, document, workDirSeed)
	if project["hasTrustDialogAccepted"] != true {
		t.Errorf("the clone's trust entry reads %#v", project)
	}
	if !reflect.DeepEqual(project["allowedTools"], []any{"Bash"}) {
		t.Errorf("the clone's own entry lost allowedTools: %#v", project)
	}
	responses := document["customApiKeyResponses"].(map[string]any)
	want := []any{"another-key-fragment", "0123456789abcdef0123"}
	if !reflect.DeepEqual(responses["approved"], want) {
		t.Errorf("approved is %#v, want %#v", responses["approved"], want)
	}
	if rejected, ok := responses["rejected"].([]any); !ok || len(rejected) != 0 {
		t.Errorf("rejected is %#v — an unrelated field was lost", responses["rejected"])
	}
}

// A value of the wrong shape is corrected rather than merged into: there is
// nothing to merge into a projects that is a string, and leaving it leaves a
// document Claude Code cannot read with the prompts still unanswered.
func TestMergeClaudeConfigCorrectsAMalformedDocument(t *testing.T) {
	document := map[string]any{
		"projects":              "not an object",
		"customApiKeyResponses": map[string]any{"approved": "not a list"},
	}
	mergeClaudeConfig(document, workDirSeed, "distributed-secret-0123456789abcdef0123")

	if project := projectEntry(t, document, workDirSeed); project["hasTrustDialogAccepted"] != true {
		t.Errorf("the clone's trust entry reads %#v", project)
	}
	responses := document["customApiKeyResponses"].(map[string]any)
	if want := []any{"0123456789abcdef0123"}; !reflect.DeepEqual(responses["approved"], want) {
		t.Errorf("approved is %#v, want %#v", responses["approved"], want)
	}
}

// Seeding twice — a topic prepared, reset and prepared again — leaves one
// approval rather than a growing list of the same fragment.
func TestMergeClaudeConfigIsIdempotent(t *testing.T) {
	const key = "distributed-secret-0123456789abcdef0123"
	document := map[string]any{}
	mergeClaudeConfig(document, workDirSeed, key)
	mergeClaudeConfig(document, workDirSeed, key)

	responses := document["customApiKeyResponses"].(map[string]any)
	if want := []any{"0123456789abcdef0123"}; !reflect.DeepEqual(responses["approved"], want) {
		t.Errorf("approved is %#v, want %#v", responses["approved"], want)
	}
	projects := document["projects"].(map[string]any)
	if len(projects) != 1 {
		t.Errorf("projects holds %d entries, want 1: %#v", len(projects), projects)
	}
}

func projectEntry(t *testing.T, document map[string]any, dir string) map[string]any {
	t.Helper()

	projects, ok := document["projects"].(map[string]any)
	if !ok {
		t.Fatalf("projects is %#v", document["projects"])
	}
	entry, ok := projects[dir].(map[string]any)
	if !ok {
		t.Fatalf("projects[%q] is %#v", dir, projects[dir])
	}
	return entry
}

// The hub MCP server goes into ~/.claude.json and its allow rule into
// ~/.claude/settings.json beside what a login wrote there, and both leave again
// when MCP is off.
func TestClaudeHubMCPMergesAndRemoves(t *testing.T) {
	config := map[string]any{"oauthAccount": "kept", "mcpServers": map[string]any{"other": map[string]any{"command": "other"}}}
	settings := map[string]any{"model": "kept", "permissions": map[string]any{"allow": []any{"Bash(ls)"}, "deny": []any{"Read(.env)"}}}
	for range 2 { // A refresh must not add a second rule.
		mergeClaudeHubMCPServer(config, true)
		mergeClaudeHubMCPAllow(settings, true)
	}
	wantServers := map[string]any{
		"other":           map[string]any{"command": "other"},
		"distributed-hub": map[string]any{"type": "stdio", "command": LayerMCP, "args": []any{}},
	}
	if config["oauthAccount"] != "kept" || !reflect.DeepEqual(config["mcpServers"], wantServers) {
		t.Fatalf("~/.claude.json = %v", config)
	}
	wantPermissions := map[string]any{"allow": []any{"Bash(ls)", "mcp__distributed-hub"}, "deny": []any{"Read(.env)"}}
	if settings["model"] != "kept" || !reflect.DeepEqual(settings["permissions"], wantPermissions) {
		t.Fatalf("~/.claude/settings.json = %v", settings)
	}

	mergeClaudeHubMCPServer(config, false)
	mergeClaudeHubMCPAllow(settings, false)
	if want := (map[string]any{"other": map[string]any{"command": "other"}}); config["oauthAccount"] != "kept" || !reflect.DeepEqual(config["mcpServers"], want) {
		t.Fatalf("~/.claude.json after disable = %v", config)
	}
	if want := (map[string]any{"allow": []any{"Bash(ls)"}, "deny": []any{"Read(.env)"}}); settings["model"] != "kept" || !reflect.DeepEqual(settings["permissions"], want) {
		t.Fatalf("~/.claude/settings.json after disable = %v", settings)
	}

	// Disabling on documents that never had MCP adds nothing.
	empty, emptySettings := map[string]any{}, map[string]any{}
	mergeClaudeHubMCPServer(empty, false)
	mergeClaudeHubMCPAllow(emptySettings, false)
	if len(empty) != 0 || len(emptySettings) != 0 {
		t.Fatalf("disable wrote %v and %v", empty, emptySettings)
	}
}
