---
default: patch
---

### Topic state after a node reconnects

Hubd no longer discards a node's reconnect report because it carries the cleanup proof of a completed Destroy & recreate, Stop or Delete Docker data, or a storage observation older than the latest periodic one. Such reports were dropped whole, so a topic stayed ready after its VM had stopped with the node. Hubd now logs reconnect and idle-stop reports it ignores as stale.
