---
default: patch
---

### Node CPU protection after a restart

A node restarted while systemd kept its cgroup no longer runs without CPU protection, logging "node cgroup protection is unavailable … operation not supported". The node turns the cgroup systemd left as a threaded root back into a domain before it moves into its `daemon` group. If a group is still not a domain, or the CPU weights cannot be set, the node logs "node cgroup protection is unavailable; the node runs without CPU protection" once, naming the group and its mode or the file it could not write, and runs in its own cgroup without CPU protection.
