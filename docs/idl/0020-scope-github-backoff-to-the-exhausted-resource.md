# Scope GitHub backoff to the exhausted resource

Status: accepted 2026-10-22

## The Problem

A connection-wide pause stops both GitHub REST and GraphQL work when only one primary resource is
exhausted, and hides which limit caused the pause and when it ends.

## Options Considered

- Keep the connection-wide pause and change only the error text.
- Separate all REST and GraphQL throttling, including shared secondary limits.
- **Track REST core and GraphQL primary pauses separately, retain applicable shared secondary
  backoff, and expose the resource and retry time from observed provider responses.**

## Rationale

The reported account had exhausted REST core while GraphQL retained 4,840 of 5,000 points.
Independent primary budgets must not unnecessarily suppress each other. Secondary throttling can
cover both APIs and still requires shared pacing. Repository permission denials are not evidence of
connection-wide throttling.

Backoff classification uses response status, rate-limit resource and remaining headers, Retry-After,
and GitHub's rate-limit error response where necessary, including GraphQL errors returned with
HTTP 200. Do not treat an unrelated primary reset header as the secondary retry deadline when that
primary resource still has capacity. Apply bounded increasing secondary backoff if repeated
throttling supplies no usable deadline; reset it on recovery.

## Notes

Retain credential revision fencing, per-connection isolation and monotonic pause deadlines within
each scope. Unknown classifications remain explicitly unknown rather than being labelled REST or
GraphQL exhaustion; an absent resource header can use the known operation's resource. Apply these
scopes to background and operator-triggered API reads, including fresh validation, without changing
GitLab's existing model. Exact credential identity and watch retention are defined in
[read reuse](0019-reuse-scoped-github-read-results-in-hubd.md).

Unauthenticated SSH-key API reads have a distinct anonymous, instance-scoped pause, not an account
connection or project credential with ID zero. It remains internal and leaves SSH registration
unknown while paused. OAuth web/device requests are observed but do not use the API pause gates.
These bookkeeping boundaries do not imply physical independence of IP-influenced secondary limits.

Publish active account pause facts through existing GitHub connection and catalog responses,
updating actual typed consumers and inspecting response-passthrough MCP bindings per
[ADR 0006](../adr/0006-mirror-every-hub-api-change-in-the-mcp-catalog.md). No new route, MCP tool or
access level is needed.

Fresh Check/login never succeeds from cached validation. A known credential respects its applicable
REST-core or shared-secondary pause, not a GraphQL-only pause. Validation of a newly supplied token
(including device-flow completion) is call-local and record-only; it makes one fresh request, keeps
no pause state after the call and never matches a token digest to a stored connection's pause.
