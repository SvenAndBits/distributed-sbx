---
default: minor
---

### SSH access to a topic through the hub

hubd serves an operator-authenticated byte stream to an OpenSSH server in a topic's sandbox (`GET /api/topics/{topicId}/sshd` and `/sshd/stream`, session token only, no browser origin). The node starts the image's `sshd` on a guest-loopback port on the first connection; sessions get the environment of a hub terminal. Sandbox image 2.3.0 ships `openssh-server` and `bubblewrap`. A project image without `sshd` keeps working; a connection to it fails and the topic shows a notice.
