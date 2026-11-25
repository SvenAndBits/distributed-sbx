# Distinguish conditional MCP defaults from explicit levels

Status: accepted 2026-10-20

## The Problem

The built-in Allow for session creation applies only in the calling topic. The built-in Needs
approval for item attachment does not permit secret attachments. Explicit settings with those same
displayed levels apply to every target. Comparing level strings alone hides these overrides and
their Reset controls, including grants made by an Always decision.

## Options Considered

- **Mark conditional defaults in the catalog and use override membership in permission editors.**
- Encode the two tool names separately in the hub.
- Compare displayed levels alone and rely on tool descriptions.

## Rationale

Catalog metadata keeps knowledge of target-sensitive defaults beside the bindings. Override
membership identifies an explicit grant even when its displayed level matches the baseline. A
description cannot make an invisible grant revocable.

## Notes

- The catalog exposes `conditionalDefault` for these tools. The editor distinguishes a built-in
  conditional baseline from an inherited explicit hub setting.
- Selecting an already-active conditional level makes it an explicit setting. Reset restores
  inheritance. Topic cards, group resets and New topic customization use the same distinction.
- Access resolution remains the three-layer model in
  [IDL 0009](0009-resolve-mcp-tool-access-from-topic-hub-and-catalog-defaults.md).
