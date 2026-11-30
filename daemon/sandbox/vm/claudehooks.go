package vm

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// The instruction text is static: each part tells the agent which command
// lists the current machines, profiles or destinations, so the text holds no
// listing that a later grant or restart would make wrong (IDL 0113).
var (
	//go:embed instructions/sandbox.txt
	sandboxInstructions string
	//go:embed instructions/fleet.txt
	fleetInstructions string
	//go:embed instructions/vault.txt
	vaultInstructions string
	//go:embed instructions/builds.txt
	buildsInstructions string
)

// agentInstructions is what Claude Code in the guest is told about the sandbox,
// Fleet, Vault and builds. The texts name the tools by absolute path because
// PATH cannot be relied on: a login shell, which Claude Desktop starts the
// agent in, resets it and loses the image's entries.
func agentInstructions() string {
	parts := []string{
		sandboxInstructions,
		strings.ReplaceAll(fleetInstructions, "{tool}", LayerFleet),
		vaultInstructions,
		buildsInstructions,
	}
	for i, part := range parts {
		parts[i] = strings.TrimSpace(part)
	}
	return strings.Join(parts, "\n\n")
}

// claudeInstructionHookMarker starts the command of every hook the node writes.
// It is a shell no-op and identifies the node's hooks whatever text follows, so
// a node with a newer text replaces the hook an older node wrote.
const claudeInstructionHookMarker = ": distributed-sbx-agent-instructions; "

// claudeInstructionHookCommand prints output with the shell's builtin printf.
// The command reads no file, PATH entry or environment variable of the guest.
func claudeInstructionHookCommand(output string) string {
	return claudeInstructionHookMarker + `printf '%s\n' ` + shellQuote(output)
}

// claudeInstructionHooks is the command per hook event. Claude Code adds a
// SessionStart hook's plain standard output to the session context. Subagents
// do not inherit that context; a SubagentStart hook supplies it as
// additionalContext.
func claudeInstructionHooks() map[string]string {
	text := agentInstructions()
	// Marshalling a map of strings cannot fail.
	subagent, _ := json.Marshal(map[string]map[string]string{"hookSpecificOutput": {
		"hookEventName": "SubagentStart", "additionalContext": text,
	}})
	return map[string]string{
		"SessionStart":  claudeInstructionHookCommand(text),
		"SubagentStart": claudeInstructionHookCommand(string(subagent)),
	}
}

// mergeClaudeInstructionHooks writes the node's SessionStart and SubagentStart
// hooks into the hooks of ~/.claude/settings.json. Hooks of other events, other
// hooks of the same events and every other setting stay. A hook an earlier
// write left, recognised by claudeInstructionHookMarker, is removed first, so
// each event holds the node's hook once and with the current text.
func mergeClaudeInstructionHooks(document map[string]any) {
	hooks, ok := document["hooks"].(map[string]any)
	if !ok {
		// A value of the wrong shape is replaced, as mergeClaudeConfig does.
		hooks = map[string]any{}
		document["hooks"] = hooks
	}
	for event, command := range claudeInstructionHooks() {
		// Caller validation: an event value that is not a list holds no
		// matcher group to keep and Claude Code cannot read it. It is
		// replaced by a list, as mergeClaudeConfig replaces wrong shapes.
		existing, _ := hooks[event].([]any)
		groups := make([]any, 0, len(existing)+1)
		for _, group := range existing {
			if kept, ok := withoutInstructionHooks(group); ok {
				groups = append(groups, kept)
			}
		}
		hooks[event] = append(groups, map[string]any{
			"hooks": []any{map[string]any{"type": "command", "command": command}},
		})
	}
}

// withoutInstructionHooks returns one matcher group of a hook event without the
// node's hooks. ok is false when the group held only the node's hooks and is
// dropped. A group of an unexpected shape is returned as it came.
func withoutInstructionHooks(group any) (kept any, ok bool) {
	entry, isObject := group.(map[string]any)
	if !isObject {
		return group, true
	}
	handlers, isList := entry["hooks"].([]any)
	if !isList {
		return group, true
	}
	remaining := make([]any, 0, len(handlers))
	for _, handler := range handlers {
		fields, _ := handler.(map[string]any)
		command, _ := fields["command"].(string)
		if !strings.HasPrefix(command, claudeInstructionHookMarker) {
			remaining = append(remaining, handler)
		}
	}
	if len(remaining) == len(handlers) {
		return group, true
	}
	if len(remaining) == 0 {
		return nil, false
	}
	entry["hooks"] = remaining
	return entry, true
}
