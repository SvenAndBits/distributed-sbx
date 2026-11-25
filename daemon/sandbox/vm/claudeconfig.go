package vm

// Claude Code's first-run questions, answered before anybody is there to answer
// them. The harness keeps that state in one JSON document in the home
// directory, and a guest is a machine nobody has ever run it on: onboarding is
// unanswered, the freshly cloned directory is untrusted, and a declared
// ANTHROPIC_API_KEY raises "custom API key detected — use it?" with *No* as the
// default. An operator can click through all three on a real terminal; an
// unattended session cannot, and sits on a prompt forever while looking like a
// harness that started.
//
// The packaged smoke (`make e2e-sandbox-package`) prepares the release's Claude
// Code image, sends no setup keystrokes, and has a real harness answer one. A
// renamed field or a new prompt leaves that session unable to answer and fails
// the run.

// mergeClaudeConfig writes the answers into an already-read document, in place,
// leaving everything else in it alone: a base image may ship a ~/.claude.json
// of its own, and this is a seed rather than a replacement.
//
// workDir is the clone, and trust is recorded per directory. A topic terminal
// opens there: the hub sends the topic's host checkout, the node takes its base
// name, and the wrapper roots that in the guest's home — the same rooting
// Prepare gives WorkDir, so the two are the same directory by construction.
// That agreement is asserted rather than left to this comment, by the smoke's
// wrapper-tty step (daemon/sandbox/smoke). Claude Code started from somewhere
// below the clone is asked the trust question again, and has to be answered by
// hand.
//
// The four fields written are the four a real Claude Code was first run with
// and no keystroke available, and `theme` is among them for the reason the
// others are: that document is the only one proven that way. Which of them
// gate which prompt is not known here, and a guest that hangs on the theme
// picker fails exactly the way this exists to prevent — so a theme the operator
// did not choose is the cheaper mistake. It is written only when the document
// has none, so an image that ships a theme keeps it.
//
// apiKey is the value of ANTHROPIC_API_KEY out of the topic's declared
// environment, empty when the project declared none. Declared as a secret it is
// the wire-substitution placeholder (`distributed-secret-<hex>`) and the real
// key stays host-side; declared as a plain `env.vars` entry or in an env file it
// is whatever the project wrote, which that guest's environment already holds in
// full. Approving either is right for the same reason: what is recorded is a
// fragment of the exact string Claude Code will find in its own environment and
// ask about, and nothing here is compared against a key held anywhere else.
func mergeClaudeConfig(document map[string]any, workDir, apiKey string) {
	document["hasCompletedOnboarding"] = true
	if _, ok := document["theme"]; !ok {
		document["theme"] = "dark"
	}

	// Every type assertion here decides the same thing the same way: a value of
	// the wrong shape is replaced rather than merged into. Nothing can be
	// merged into it — a `projects` that is a string has no entry to add, and
	// an `approved` that is an object has nothing to append to — and leaving it
	// is leaving a document Claude Code cannot read either, with the prompts
	// unanswered. Nothing writes those fields but Claude Code and this, so the
	// case is an image that shipped a corrupt file, and correcting exactly the
	// fields this owns is the most that can be done for it.
	projects, ok := document["projects"].(map[string]any)
	if !ok {
		projects = map[string]any{}
		document["projects"] = projects
	}
	project, ok := projects[workDir].(map[string]any)
	if !ok {
		project = map[string]any{}
		projects[workDir] = project
	}
	project["hasTrustDialogAccepted"] = true
	project["hasCompletedProjectOnboarding"] = true

	if apiKey == "" {
		return
	}
	responses, ok := document["customApiKeyResponses"].(map[string]any)
	if !ok {
		responses = map[string]any{}
		document["customApiKeyResponses"] = responses
	}
	if _, ok := responses["rejected"].([]any); !ok {
		responses["rejected"] = []any{}
	}
	approved, _ := responses["approved"].([]any)
	fragment := keyFragment(apiKey)
	for _, existing := range approved {
		if existing == fragment {
			return
		}
	}
	responses["approved"] = append(approved, fragment)
}

// keyFragment is how Claude Code names an approved key in that document: its
// last twenty characters, so the key itself is never written down. Bytes rather
// than runes is the same answer here — the placeholder, and every Anthropic
// key, is ASCII.
func keyFragment(key string) string {
	if len(key) <= 20 {
		return key
	}
	return key[len(key)-20:]
}

// hubMCPServer is the hub MCP server's name in every harness configuration.
// Claude Code names its tools mcp__distributed-hub__<tool>; OpenCode names them
// distributed-hub_<tool>.
const hubMCPServer = "distributed-hub"

// claudeHubMCPAllow pre-allows every tool of the hub MCP server: hubd's access
// level is the only gate (ADR 0009).
const claudeHubMCPAllow = "mcp__" + hubMCPServer

// mergeClaudeHubMCPServer registers the hub MCP server as a user-scope server
// in ~/.claude.json when enabled and removes it otherwise. The entry holds no
// credential: distributed-mcp reads the endpoint and the topic credential from
// the terminal environment (ADR 0010). Other servers stay.
func mergeClaudeHubMCPServer(document map[string]any, enabled bool) {
	servers, ok := document["mcpServers"].(map[string]any)
	if !ok {
		if !enabled {
			return
		}
		// A value of the wrong shape is replaced, as mergeClaudeConfig does.
		servers = map[string]any{}
		document["mcpServers"] = servers
	}
	if !enabled {
		delete(servers, hubMCPServer)
		return
	}
	servers[hubMCPServer] = map[string]any{"type": "stdio", "command": LayerMCP, "args": []any{}}
}

// mergeClaudeHubMCPAllow adds the server-level allow rule to the permissions
// of ~/.claude/settings.json when enabled and removes it otherwise. Other rules
// and settings stay.
func mergeClaudeHubMCPAllow(document map[string]any, enabled bool) {
	permissions, ok := document["permissions"].(map[string]any)
	if !ok {
		if !enabled {
			return
		}
		// A value of the wrong shape is replaced, as mergeClaudeConfig does.
		permissions = map[string]any{}
		document["permissions"] = permissions
	}
	existing, _ := permissions["allow"].([]any)
	allow := make([]any, 0, len(existing)+1)
	for _, rule := range existing {
		if rule != claudeHubMCPAllow {
			allow = append(allow, rule)
		}
	}
	if enabled {
		allow = append(allow, claudeHubMCPAllow)
	}
	permissions["allow"] = allow
}
