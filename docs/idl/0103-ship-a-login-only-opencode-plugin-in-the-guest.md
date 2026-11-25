# Ship a login-only OpenCode plugin in the guest

Status: accepted 2026-11-24

## The Problem

OpenCode's guest Anthropic login lives in the same plugin bundle as session reporting, artifacts,
mounts and agent messaging, and this edition keeps the login but removes those features.

## Options Considered

- Keep installing the full plugin bundle. Its other entry points report to session, artifact, mount
  and messaging routes that no longer exist.
- Install no plugin. OpenCode in the guest loses the brokered Anthropic login, which the edition
  keeps.
- **Build a plugin from `daemon/harness/plugin/src/guest-auth.ts` alone and install only it in the
  guest.**

## Rationale

The edition keeps provider login brokering and the harness CLIs in the default guest image. The
login code is one source file with no dependency on the session features, so it builds on its own.
OpenCode still loads and manages the plugin itself, as
[ADR 0026](../adr/0026-delegate-opencode-plugin-and-store-management-to-opencode.md) decides.

## Notes

- The plugin source moves out of `daemon/harness`, which is removed with sessions.
- `daemon/sandbox/vm/harness_assets.go` and `opencode_config.go` install and declare only the login
  plugin.
