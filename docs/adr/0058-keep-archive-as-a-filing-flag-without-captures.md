# Keep Archive as a filing flag without captures

## Status

accepted 2026-11-24

## Context

In Distributed 8.17.0 Archive files a topic away and captures its agent conversations: after a
configurable grace period each live session compacts its conversation, the node captures the
conversations, and hubd stores the archive bytes under `hubd-files`. Park also requests a capture.

This edition has no agent sessions
([ADR 0057](0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md)) and leaves out
conversation archives, capture, restore, continuation and search. The operator kept Archive as a way
to file topics. After archives, artifacts and mounts are removed, nothing else uses `hubd-files`.

## Decision

- Archive is a filing flag. Filing a topic clears its Fleet access, advances its Vault and SSH
  access epochs, ends its relay leases and suspends its sandbox, in the filing transaction.
- Archive requests no conversation capture and has no grace period. Unarchive unfiles the topic.
- hubd keeps no payload store: `hubd-files` is removed.

## Consequences

- An archived topic's sandbox is suspended, not deleted, and no copy of its work is made. Deleting
  the topic deletes its work.
- The archive screens, settings, routes, MCP tools and node capture code are deleted.
- hubd's data is its database alone, which the doctor's database backup covers.
