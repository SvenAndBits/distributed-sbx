# Mark relay refusals with a response header

Status: accepted 2026-10-20

## The Problem

The desktop app's relay tab shows "The server returned HTTP 404. Reopen the tab for a fresh relay
link." for every 4xx or 5xx response. A 404 the proxied application sends itself, such as NestJS
`Cannot GET /`, gets the same hint, and so does a relay refusal that reopening cannot fix. The app
sees only the status code of a main-frame navigation.

## Options Considered

- Parse the response body: hubd answers in plain text and the node in JSON, and an application can
  send either.
- Use dedicated status codes for relay refusals: they collide with codes applications use.
- **Set a `Distributed-Relay-Refusal` response header on every response the relay itself writes,
  carrying the refusal message.**

## Rationale

The header marks the source of a response, independent of its status code and body. The value is the
refusal message, bounded in length and on a single line, so the app can show it without reading the
body. The app reads it with `session.webRequest.onHeadersReceived` for the tab's main frame and
resets it on every main-frame response.

## Notes

- hubd sets the header on every response its relay host writes itself: the router's refusals,
  bootstrap refusals, lease refusals and artifact-origin refusals. The node sets it on every
  response its relay route writes itself, including the pre-mux authentication and path refusals.
- The node removes any `Distributed-Relay-Refusal` header from application responses before
  forwarding them, so an application cannot imitate a refusal. hubd passes the node's responses
  through unchanged.
- The app adds the "Reopen the tab for a fresh relay link." hint only to a relay 401: hubd's on a
  lease or artifact origin (the grant ended), or the node's (hubd holds a stale node token after a
  node restart). Reopening helps in both cases. Other relay refusals show their message. Application
  responses show "The server returned HTTP <status>." without a hint.
- Lease ownership is described in [ADR 0027](../adr/0027-keep-relay-lease-state-only-in-hubd.md).
