---
default: patch
---

### Topics on a node without OpenCode

Sandbox preparation failed for every topic on a node whose host has no `opencode` on the service's PATH. Such a node now prepares topics; it does not broker OpenCode logins into them and allows the OpenCode providers' login hosts as egress, so the login can be made inside the sandbox.
