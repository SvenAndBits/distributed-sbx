# Redact credential fields in pending MCP approvals

## Status

accepted 2026-10-22, supersedes [ADR 0007](0007-approve-sensitive-mcp-calls-in-the-hub.md)

## Context

Distributed's pending MCP approvals include raw tool arguments in an operator-facing API response
and render them in the approval screen. The new provider usage connection tools accept Go API keys
and Meta browser-session credentials. Returning those arguments unchanged would expose credentials
through a read response even though connection metadata never returns stored secrets.

The operator wants to keep agent credential-entry tools and redact their pending-approval display,
rather than restrict credential entry to Settings. This changes the raw-argument requirement, not
the submitted call or its execution semantics.

## Decision

Redact explicitly declared credential fields server-side in operator-facing pending-approval
arguments. Show a redaction marker while preserving nonsecret arguments and the resolved target so
the operator can review the operation. Client-side masking alone is insufficient: the pending
approval response itself must not contain the credential value. An inability to produce a safe
review cannot fall back to exposing raw arguments.

Keep original arguments private to execution of the held call. Approval dispatches those original
arguments unchanged; denial, expiry and cancellation dispatch nothing. This redaction does not hide
the secret from the submitting agent or change the tool input contract. Existing protections for
stored credentials and logs remain in force.

Retain the other approval decisions from ADR 0007:

- Hubd holds a Needs-approval call for up to five minutes. Once runs that call; Always also sets the
  tool to Allow for the calling topic; Deny and expiry return a tool error.
- The review identifies the tool, calling topic/session, arguments with declared secrets redacted,
  and resolved target/placement. Other arguments remain reviewable.
- The existing Fleet-style UI, pending-approval routes and topic MCP card remain the interface.
- Pending calls are bounded per topic. Cancellation or tunnel loss removes a pending call; a later
  decision cannot revive it. Hubd restart drops pending approvals.
- Always remains a visible, revocable topic override. No approval route becomes an agent tool.

## Consequences

- Provider credential-entry tools can retain their approval-required defaults without returning
  their submitted secrets in pending-review responses.
- Tool bindings must declare sensitive input fields; tests must exercise server responses and the
  approval UI, not merely secret-free connection metadata.
- [IDL 0021](../idl/0021-derive-mcp-secret-fields-from-request-struct-tags.md) keeps declarations on
  bound request fields and projects only the display arguments; the executable request stays in the
  existing router path.
- The operator reviews the action and nonsecret target without seeing the submitted credential.
  Ordinary nonsecret tools retain their existing argument display.
- A redacted display is separate from the private executable request. Tests must prove that
  redaction neither mutates dispatched arguments nor permits execution after denial/cancellation.
