# Name the operation at the caller of a node request

Status: accepted 2026-11-07

## The Problem

Shared node-request helpers report `ask the node` without identifying the operation that failed, and
that prefix reaches operator-visible errors such as the unreachable-node banner.

## Options Considered

- Replace the helper prefix with `node request failed`: identifies the component but not the
  operation.
- Classify transport errors in hubd, for example turning a timeout into `no response within 5s` and
  dropping the loopback URL: changes diagnostic detail the operator wants to retain.
- **Return transport errors unchanged from the shared helpers and name the operation at the
  caller.**

## Rationale

The caller knows whether it is listing sessions, reading inventory or performing another operation.
The shared `ask`, `send` and `sendJSON` helpers do not. Callers supply operation context where
errors are returned or logged. Existing context is sufficient only where it accompanies that
diagnostic. Preserve discarded failures, response status mapping and existing diagnostic exposure;
do not newly expose raw internals in API failure responses. The overview exposes `Could not list
sessions: <error>` as the unreachable-node reason.

Keep Go's transport error text, including the method, URL and underlying cause. Use `%w` when
wrapping an error so callers can still inspect its type. Response-reading, HTTP-status and decoding
errors retain their distinct meanings, with direct wording such as `read node response`, `node
returned HTTP <status>` and `decode node response`.

## Notes

The same caller-owned operation context applies to node-request errors in the node CLI helpers. Each
new caller must supply or preserve operation context; the shared helper no longer supplies a generic
prefix. This changes wording only, not timeouts, request behavior or error classification.
