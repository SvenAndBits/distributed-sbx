---
default: patch
---

### Refused storage reservation

A topic refused for lack of host space now names the amounts the reservation adds up (Docker storage reserve, runtime VM reservations, the requested Docker disk, Docker disks of running topics) in GiB beside the available space, leaving out amounts that are zero.
