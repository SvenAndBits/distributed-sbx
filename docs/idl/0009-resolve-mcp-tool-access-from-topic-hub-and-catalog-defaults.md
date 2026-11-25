# Resolve MCP tool access from topic, hub and catalog defaults

Status: accepted 2026-10-19

## The Problem

A tool's access level must be settable hub-wide and per topic without copying every level into every
topic.

## Options Considered

- **Three layers, store only differences: topic override → hub default → built-in catalog default.**
  Hub and topic rows exist only where the operator changed a level.
- Copy the full hub defaults into each topic at creation.
- Hub defaults only, no per-topic levels.

## Rationale

Storing only differences lets a hub-default change reach every topic without an override at once,
and lets the topic's MCP card show exactly the tools whose level differs. The level is resolved at
call time, so a changed level applies to the next call without a restart. The tool list a harness
holds is fixed at session start ([IDL 0011](0011-list-only-tools-that-are-not-blocked.md)): a tool
unblocked later appears only in new or resumed sessions.

## Notes

- Two built-in defaults depend on the target: `create_session` is Allow in the calling topic and
  Needs approval elsewhere; `attach_item` is Needs approval for ordinary items and Blocked for
  secrets. These remain single bindings to their operator routes. An explicit hub or topic override
  applies to every target. Preserve an explicit Allow for `create_session` or Needs approval for
  `attach_item` even when it matches the level displayed in the catalog, because it changes access
  to other targets. Clearing the override restores the target-sensitive default.
- Topic rows are deleted with the topic and kept on Park, Archive and Restart.
- Removing a tool from the catalog deletes its rows in a migration; per `.agents/migrations.md` that
  is agreed with the operator and ships an `upgrading` change file.
