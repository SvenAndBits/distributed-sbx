# Derive MCP tool input schemas from request structs

Status: accepted 2026-10-19

## The Problem

Each bound tool needs a JSON Schema for its input, and ADR 0006's route coverage test does not catch
a request body that changed shape.

## Options Considered

- **Derive each binding's body schema from the handler's Go request type by reflection (standard
  library, a few hundred lines); path and query parameters come from the binding; adapters declare
  their own.**
- Hand-write a schema per tool (about 150).
- Use a third-party schema generator.

## Rationale

Reflection removes most hand-written schemas and removes body drift, because the binding references
the same type the handler decodes. A dependency is not justified for this size (AGENTS.md).

## Notes

Handlers that decode into an inline anonymous type move it to a named type. See
[ADR 0006](../adr/0006-mirror-every-hub-api-change-in-the-mcp-catalog.md).
