---
default: patch
---

### Licence and source labels and a package manifest in the container images

The hubd and sandbox images carry `org.opencontainers.image.licenses` and `org.opencontainers.image.source` labels, and record every installed Debian package with its source package and version, in `/usr/share/doc/distributed-hubd/packages` and `/etc/distributed-sandbox/packages`, by which the source of a package in a published image is fetched from Debian.

The sandbox image carries the licence texts of opencode, glab, docker-buildx and nushell at their pinned versions in `/etc/distributed-sandbox/THIRD_PARTY_NOTICES`.
