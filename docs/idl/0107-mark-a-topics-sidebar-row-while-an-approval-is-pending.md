# Mark a topic's sidebar row while a Fleet or MCP approval is pending

Status: accepted 2026-11-25

## The Problem

An agent started by hand in a topic terminal can stop on a Fleet connection request or an MCP call
that needs the operator's approval. The request is listed on the Fleet and MCP screens, but an
operator working in another topic does not see it, and the agent waits unnoticed until its request
expires.

## Options Considered

- **Mark the topic's sidebar row: a waiting dot and a tinted name, derived from the pending Fleet
  requests and MCP approvals the hub already polls, on any topic that is not stopped or archived.**
- A global notification or toast for every new request.
- A counter on the Fleet and MCP navigation entries only.
- Mark every row of the topic's node, or no row when the request names a resource in another topic.

## Rationale

The sidebar is visible from every topic, and the row is where the operator goes to act on the topic.
The pending lists are already polled for the Fleet and MCP screens, so the mark needs no new hubd
route, field or state. A request is attributed to the topic that made it
([ADR 0010](../adr/0010-authenticate-mcp-calls-with-a-topic-credential.md)), not to the resource it
targets. A toast disappears and repeats per request; a navigation counter does not say which topic
waits.

## Consequences

- The mark is a display hint, not a change to approval authority
  ([ADR 0007](../adr/0007-approve-sensitive-mcp-calls-in-the-hub.md)). Approval stays where those
  decisions place it.
- The dot's tooltip and accessible label read "Approval pending". The mark clears when the request
  leaves the polled list: approved, denied or expired.
- A stopped topic (stopped by the operator or by idling) and an archived topic stay unmarked: no
  agent runs in them, and a request that outlived the stop expires on its own.
- The mark appears only as fast as the hub polls its pending lists.
