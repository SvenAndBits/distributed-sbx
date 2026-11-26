---
default: patch
---

### Node CPU protection after a restart

A node restarted while systemd kept its cgroup no longer runs without CPU protection, logging "node cgroup protection is unavailable … operation not supported". The node turns the cgroup systemd left as a threaded root back into a domain before it moves into its `daemon` group, and fails with the group and its mode if that does not work.
