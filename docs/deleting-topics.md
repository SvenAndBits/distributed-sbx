# Deleting topics

**Delete topic** removes the topic from distributed-sbx. The topic loses everything inside its VM,
including Claude Code and OpenCode conversations started in its terminals, with its VM, disk and
snapshots; its dialog says so.

## Completion and failures

Topic cleanup ends the topic's terminals. Sandbox cleanup also removes its VM, root disk, snapshots,
both owned Docker disks, prepared state, operation output, SSH bindings/helpers, topic sentinels,
and minted credentials. Host credentials and hub-owned project configuration are retained.

Destroy & recreate preserves the complete Docker volume store across environment generations. Delete
Docker data is a separate confirmed action that stops the whole VM and deletes both Docker disks
while preserving root, filing and desired settings, leaving it stopped. See
[the retention table](sandbox-docker-storage.md#what-is-retained).

Topic deletion removes the Hub records immediately and leaves a cleanup job for the node. A
connected node gets an immediate attempt; remaining cleanup is retried for up to one week, and its
errors appear with the node's cleanup status.
