---
default: patch
---

### Node reset and enroll on the system service

`distributed-node reset --service system` looked for the credential in the invoking user's home and failed while listing sandbox resources as root; it now uses the system service's credential and runs as the node's account. `distributed-node enroll` without `--hub` asks a hub on the same machine even when `node.env` already names one.
