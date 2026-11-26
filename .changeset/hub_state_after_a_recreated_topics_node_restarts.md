---
default: patch
---

### Topic state after a node reconnects

Hubd no longer discards a node's reconnect report for a topic whose last operation was Destroy & recreate, Stop or Delete Docker data, so such a topic's state follows its VM after a node restart. Hubd now logs reconnect and idle-stop reports it ignores as stale.
