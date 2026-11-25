# Derive MCP secret fields from request struct tags

Status: accepted 2026-10-22

## The Problem

Pending MCP approvals need explicit credential-field declarations that stay aligned with the input
types whose schemas already come from request structs.

## Options Considered

- **Mark credential fields with `mcp:"secret"` on the bound request struct and derive the safe
  review projection from those declarations.**
- Maintain a separate sensitive-field list in every tool-table entry.
- Guess sensitivity from argument names at runtime.

## Rationale

The tag belongs beside the credential field and is shared by tools that bind the same request type.
This extends the ownership established by
[derived input schemas](0015-derive-mcp-tool-input-schemas-from-request-structs.md) without a second
field inventory that can drift. Name heuristics cannot establish which values are safe to expose.

## Notes

Use the declarations when constructing the display-only arguments passed to pending approval. The
router already retains the original executable request independently. Do not move it into pending
approval data or reconstruct it from the display projection. Projection failure refuses the call
rather than exposing the original arguments. Preserve nonsecret fields and handle the actual JSON
field names used by the binding.

Use declarations for the new provider credentials and the existing GitLab, harness-setup GitHub and
npm token request fields without changing any tool's access default. Redaction policy is owned by
[ADR 0016](../adr/0016-redact-credential-fields-in-pending-mcp-approvals.md); this record chooses
its declaration mechanism, not a broader credential-input or approval redesign.
