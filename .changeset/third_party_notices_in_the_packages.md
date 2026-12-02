---
default: patch
---

### Third-party notices in the packages

The `.deb` packages, release tarballs, Homebrew formulae and the hub daemon's container image install `THIRD_PARTY_NOTICES`: the licence and notice texts of the Go runtime and of every Go module linked into their binaries. Debian packages and the image put it under `/usr/share/doc/<package>/`, Homebrew under the formula's `share/doc`.
