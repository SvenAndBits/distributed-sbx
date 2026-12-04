package vm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/opencodeserver"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

// configureOpenCodeGuestConfig writes the guest's transport and plugin
// overrides into the guest's global configuration documents, which the guest
// owns: opencode.json and opencode.jsonc, whichever exist, or a new
// opencode.json. A rewritten opencode.jsonc loses its comments. Project
// documents belong to the operator's repository and are never written; OpenCode
// V2 merges them after the global documents, so a project that sets a selected
// provider's transport itself keeps it. hubMCP registers the hub MCP server and
// its permission in the same documents, or removes them when false.
func configureOpenCodeGuestConfig(configDir string, grants []sandbox.OAuthGrant, anthropic, hubMCP bool) error {
	if err := safeGuestAncestors(configDir); err != nil {
		return err
	}
	written := false
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		file := filepath.Join(configDir, name)
		info, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("OpenCode guest config must be a regular file")
		}
		body, err := os.ReadFile(file)
		if err != nil {
			return errors.New("read OpenCode guest config failed")
		}
		document := map[string]any{}
		if err := json.Unmarshal(opencodeserver.MaskJSONC(body), &document); err != nil || document == nil {
			return errors.New("OpenCode guest config must be a JSON object")
		}
		if err := overrideOpenCodeGuestConfig(file, document, grants, anthropic, hubMCP); err != nil {
			return err
		}
		written = true
	}
	if written {
		return nil
	}
	return overrideOpenCodeGuestConfig(filepath.Join(configDir, "opencode.json"), map[string]any{}, grants, anthropic, hubMCP)
}

func overrideOpenCodeGuestConfig(file string, document map[string]any, grants []sandbox.OAuthGrant, anthropic, hubMCP bool) error {
	if err := OpenCodeGuestHTTPConfig(document, grants); err != nil {
		return err
	}
	if err := openCodeHubMCP(document, hubMCP); err != nil {
		return err
	}
	if err := guestPluginOrder(document, anthropic, filepath.Join(filepath.Dir(file), OpenCodeGuestPackageDirectory)); err != nil {
		return err
	}
	return atomicGuestJSON(file, document)
}

// openCodeHubMCPTimeout bounds one hub MCP tool call in OpenCode. It is above
// distributed-mcp's own eight-minute client timeout, so the server's error
// reaches the model before OpenCode gives up.
const openCodeHubMCPTimeout = 9 * time.Minute

// openCodeHubMCPPermission allows every tool of the hub MCP server: hubd's
// access level is the only gate (ADR 0009).
var openCodeHubMCPPermission = map[string]any{"action": hubMCPServer + "_*", "resource": "*", "effect": "allow"}

// openCodeHubMCP registers the hub MCP server in an OpenCode V2 document, with
// its tools exposed directly (codemode false) and allowed by a permission
// entry, or removes both when enabled is false. The entry holds no credential:
// distributed-mcp reads it from the terminal environment (ADR 0010). Other
// servers and permissions stay.
func openCodeHubMCP(document map[string]any, enabled bool) error {
	var servers map[string]any
	if raw, exists := document["mcp"]; exists {
		mcp, ok := raw.(map[string]any)
		if !ok {
			return errors.New("OpenCode guest mcp must be an object")
		}
		if raw, exists := mcp["servers"]; exists {
			if servers, ok = raw.(map[string]any); !ok {
				return errors.New("OpenCode guest mcp.servers must be an object")
			}
		}
		if servers == nil && enabled {
			servers = map[string]any{}
			mcp["servers"] = servers
		}
	} else if enabled {
		servers = map[string]any{}
		document["mcp"] = map[string]any{"servers": servers}
	}
	var permissions []any
	if raw, exists := document["permissions"]; exists {
		var ok bool
		if permissions, ok = raw.([]any); !ok {
			return errors.New("OpenCode guest permissions must be an array")
		}
	}
	kept := make([]any, 0, len(permissions)+1)
	for _, permission := range permissions {
		if entry, ok := permission.(map[string]any); ok && entry["action"] == openCodeHubMCPPermission["action"] {
			continue
		}
		kept = append(kept, permission)
	}
	if !enabled {
		if servers != nil {
			delete(servers, hubMCPServer)
		}
		if len(permissions) > 0 {
			document["permissions"] = kept
		}
		return nil
	}
	servers[hubMCPServer] = map[string]any{
		"type":     "local",
		"command":  []any{LayerMCP},
		"timeout":  map[string]any{"execution": openCodeHubMCPTimeout.Milliseconds()},
		"codemode": false,
	}
	document["permissions"] = append(kept, openCodeHubMCPPermission)
	return nil
}

// OpenCodeGuestEnvironment composes HTTP-only settings and the plugin order a
// grant needs into the OPENCODE_CONFIG_CONTENT of a guest launch environment.
// Other entries are returned unchanged.
func OpenCodeGuestEnvironment(env []string, grants []sandbox.OAuthGrant) ([]string, error) {
	result := append([]string(nil), env...)
	for i, entry := range result {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key != "OPENCODE_CONFIG_CONTENT" || value == "" {
			continue
		}
		var document map[string]any
		if json.Unmarshal(opencodeserver.MaskJSONC([]byte(value)), &document) != nil || document == nil {
			return nil, errors.New("OpenCode guest inline config must be an object")
		}
		if err := OpenCodeGuestHTTPConfig(document, grants); err != nil {
			return nil, err
		}
		anthropic := false
		for _, grant := range grants {
			if grant.OAuth.OpenCode != nil && grant.OAuth.OpenCode.Integration == "anthropic" {
				anthropic = true
			}
		}
		// The global documents declare the login plugin package; OpenCode loads the
		// first declaration of a package, so inline content needs none.
		if err := guestPluginOrder(document, anthropic, ""); err != nil {
			return nil, err
		}
		body, err := json.Marshal(document)
		if err != nil {
			return nil, errors.New("encode OpenCode guest inline config failed")
		}
		result[i] = key + "=" + string(body)
	}
	return result, nil
}

// OpenCodeGuestPackageDirectory is the guest's distributed-sbx OpenCode login
// plugin package (OpenCodeLoginFiles), relative to the guest's global configuration directory. It is outside
// plugins/ because OpenCode loads every discovered plugin directory
// before any declared package, and the package's Anthropic method override
// must load after the declared Anthropic authentication plugin.
const OpenCodeGuestPackageDirectory = "distributed"

// guestPluginOrder pins the Anthropic authentication plugin a guest grant
// needs and declares the distributed-sbx login plugin package, when distributed names
// it, after every other plugin. OpenCode V2 accepts the V1 "plugin" list
// (strings or [name, options] pairs) beside "plugins" and loads both; they are
// folded into "plugins" so one list is rewritten.
func guestPluginOrder(document map[string]any, anthropic bool, distributed string) error {
	var plugins []any
	for _, key := range []string{"plugin", "plugins"} {
		raw, exists := document[key]
		if !exists {
			continue
		}
		entries, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("OpenCode guest %s must be an array", key)
		}
		for _, entry := range entries {
			if pair, ok := entry.([]any); ok && key == "plugin" && len(pair) == 2 {
				entry = map[string]any{"package": pair[0], "options": pair[1]}
			}
			plugins = append(plugins, entry)
		}
	}
	delete(document, "plugin")
	ordered := make([]any, 0, len(plugins)+1)
	var candidate any
	for _, raw := range plugins {
		var name string
		var plugin map[string]any
		switch value := raw.(type) {
		case string:
			name = value
		case map[string]any:
			plugin = value
			var ok bool
			name, ok = plugin["package"].(string)
			if !ok {
				return errors.New("OpenCode guest plugin package must be a string")
			}
		default:
			// Caller validation: native declarations are strings, package objects
			// or V1 pairs.
			return errors.New("OpenCode guest plugin must be a string or an object")
		}
		// A previous refresh's declaration is appended again below, last.
		if distributed != "" && name == distributed {
			continue
		}
		if (name == "@ex-machina/opencode-anthropic-auth" || strings.HasPrefix(name, "@ex-machina/opencode-anthropic-auth@")) && anthropic {
			if plugin == nil {
				candidate = OpenCodeGuestAuthPlugin
				continue
			}
			copy := make(map[string]any, len(plugin))
			for key, value := range plugin {
				copy[key] = value
			}
			copy["package"] = OpenCodeGuestAuthPlugin
			candidate = copy
			continue
		}
		ordered = append(ordered, raw)
	}
	if anthropic {
		if candidate == nil {
			candidate = map[string]any{"package": OpenCodeGuestAuthPlugin}
		}
		ordered = append(ordered, candidate)
	}
	if distributed != "" {
		ordered = append(ordered, map[string]any{"package": distributed})
	}
	if len(ordered) > 0 {
		document["plugins"] = ordered
	}
	return nil
}
