---
default: upgrading
---

### Stop topics before upgrading the node from 1.0

The node that stops its topics before it exits is the new one. Upgrading a node from 1.0.x stops the old node, which does not stop its VMs, and systemd then kills them: writes their guests had not flushed are lost. Stop every running topic on the node in the hub before the upgrade, and Start them afterwards. Later upgrades stop running topics by themselves.
