---
default: upgrading
---

### Existing topics and the sandbox SSH server

A topic created from sandbox image 2.2.0 or older has no `sshd`. Use **Destroy & recreate** on the topic, or create a new one, to get image 2.3.0. A project that builds its own image installs `openssh-server` in its Dockerfile.
