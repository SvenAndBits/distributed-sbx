---
default: upgrading
---

### Existing topics and the sandbox SSH server

A topic created from sandbox image 2.2.0 or older has no `sshd`. Use **Destroy & recreate** on the topic, or create a new one, to get image 2.3.0. A project that builds its own image either builds `FROM ghcr.io/svenandbits/distributed-sandbox:2.3.0`, or installs `openssh-server` and unlocks the image's login user with `usermod -p '*' <user>` in its Dockerfile: `useradd` locks a new user by default, and the topic's sshd refuses SSH login for a locked user. Until then a connection fails with HTTP 424 and the topic shows a notice naming the cause.
