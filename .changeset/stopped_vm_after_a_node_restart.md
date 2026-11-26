---
default: patch
---

### Stopped VM after a node restart

The node logs one warning for each topic whose VM it finds stopped without a snapshot at startup. Such a topic is not reattached and refuses terminals until it is restarted or recreated.
