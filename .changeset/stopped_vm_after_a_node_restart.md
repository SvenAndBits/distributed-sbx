---
default: patch
---

### Topics after a node restart, upgrade or reboot

- Stopping or restarting the node, including a package upgrade, `distributed-doctor update` and a reboot, stops every running topic first: terminals and SSH connections end, the guest shuts down and writes its disk, and the topic shows Stopped with Start. Previously the VMs were killed, and writes the guest had not flushed were lost. On Linux the node allows 60 seconds for all VMs, and the system and user units 120 seconds (`KillMode=mixed`, `TimeoutStopSec=120`); on macOS the node allows 8 seconds, and the Homebrew service 30 seconds (`stop_timeout 30`). A second Ctrl-C or SIGTERM ends the orderly stop; VMs still running are then killed and shown Stopped at the next start.
- A topic whose VM is found stopped when the node starts, after a crash, a kill, a power loss or a VM that did not stop in time, shows Stopped and boots its disk on Start. Previously it stayed ready in the hub and refused terminals. A VM left by an unfinished deletion or Destroy & recreate is still not offered back.
