---
default: patch
---

### Node reset and enroll on the system service

`distributed-node reset --service system` looked for the credential in the invoking user's home and failed while listing sandbox resources as root; it now uses the system service's credential and runs as the node's account. `distributed-node enroll` without `--hub`, `--enroll-token` or a usable credential asks the hub on the same machine for a token when `node.env` names no hub or names that hub; when `node.env` names a different hub, it stops and names both, and `--hub` with the local hub's loopback enroll URL or `--enroll-token` chooses. Before restarting the daemon, `enroll` prints "restarting the daemon — this ends the terminals running here" without the remark that conversations are resumable.
