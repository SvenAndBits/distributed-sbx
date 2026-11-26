---
default: patch
---

### Restart after a Fleet or SSH agent bridge could not be closed

Restart, Stop and Delete no longer fail with "close Fleet guest bridge: … unknown sandbox handle" after the guest side of a topic's Fleet or SSH agent bridge was already gone; the node retires the bridge, logs a warning naming the topic, and continues. A later Restart no longer repeats an earlier close failure. The node's stop log states how many sandbox VMs were stopped and how many were left.
