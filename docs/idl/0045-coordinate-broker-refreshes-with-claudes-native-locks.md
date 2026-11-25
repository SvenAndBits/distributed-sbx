# Coordinate broker refreshes with Claude's native locks

Status: accepted 2026-10-28

## The Problem

Sharing a Keychain payload does not serialize refresh-token exchanges. A host Claude process can
rotate a token after the broker loads it but before the sandbox exchanges it. A payload comparison
at commit cannot undo an exchange already sent to the provider.

## Options Considered

- Compare only the payload at commit.
- Add a node-private lock that host Claude does not use.
- **Acquire Claude's native refresh locks before lending a grant, then reload the native payload.**

## Rationale

ADR 0030 requires the broker to follow Claude's actual refresh coordination. The published
`@anthropic-ai/claude-code-darwin-arm64` 2.1.252 bundle's `ewn`, `_nr`, `x7e` and `Up` functions use
proper-lockfile directory locks at `<secure-storage-directory>/.oauth_refresh.lock` and
`<realpath(secure-storage-directory)>.lock`. Both use a 60-second stale threshold and 5-second mtime
heartbeats. Credential caches are invalidated and the payload is reloaded after acquisition, before
token exchange. The broker follows these same paths and timing, not `flock` or a new lock file
format. Contention fails visibly; a later request may acquire after the holder releases.

Version 2.1.308 retains these locks (`VQn`, `nJs`, `kgn`, `Al`) and adds best-effort owner records
and dead-holder recovery. Version 2.1.252 has no owner record; neither requires one to acquire the
directory locks. The broker uses their common lock protocol without process discovery, owner-record
schema copies, version detection or alternate storage readers.

The broker holds the locks across acquire, token exchange and commit, and renews their mtimes.
Changed ownership or renewal failure invalidates the lease. Commit checks ownership again before the
native update; cleanup does not delete a replacement holder's directory. Release failures remain
visible even after a generation conflict. Native writes still wait for definitive completion.

The broker checks ownership after native reads and immediately before lending credentials. A
compromised lease closes its broker connection; the runtime observes that connection during token
forwarding and cancels the upstream request on EOF or failure, without consuming commit replies.
Cancellation is best effort: it cannot undo a rotation the provider already accepted. It does not
cancel a submitted native write or imply rollback. The runtime build and Go SDK remain pinned
together so the broker's invalidation signal has a matching consumer.

The native payload comparison remains necessary for uncooperative writers and first-login races.
Neither these cooperative locks nor the shared security tool provide payload CAS against arbitrary
external writers. Native storage tests and loopback token exchanges do not establish real-provider
rotation recovery between host Claude and the broker; that requires controlled OAuth credentials.
