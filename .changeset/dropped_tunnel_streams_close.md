---
default: patch
---

### Dropped tunnel streams close

A tunnel stream dropped because its receiver stopped taking data now closes at once. Before, it kept trying to deliver up to 8 MiB of queued data to the stalled receiver and stayed open, so the connection carried by it, such as an SSH session to a topic, hung instead of ending.
