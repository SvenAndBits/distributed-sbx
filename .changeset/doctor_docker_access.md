---
default: patch
---

### Doctor Docker access

When Docker refuses the doctor, the finding names the account the doctor ran Docker as, which is the invoking user also under `sudo`, and shows the command that adds that account to the `docker` group.
