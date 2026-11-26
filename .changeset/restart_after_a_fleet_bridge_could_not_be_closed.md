---
default: patch
---

### Restart after a Fleet bridge could not be closed

Restart of a topic no longer keeps failing after its Fleet bridge could not be closed because the sandbox side was already gone; the node retires the bridge, logs a warning naming the topic, and continues. A settled SSH agent bridge close is reported once. The node's stop log states how many sandbox VMs were stopped and how many were left.
