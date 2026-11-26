---
default: patch
---

### Topic after a failed Restart and a node reconnect

A topic whose Restart failed after its new VM booted stays usable after the node reconnects: it keeps showing Ready, or Stopped after a node stop, with Start and Restart. Previously the reconnect failed it with "running sandbox has no saved boot project identity" and offered only Destroy & recreate, although its disk was intact.
