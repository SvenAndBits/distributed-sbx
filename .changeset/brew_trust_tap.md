---
default: patch
---

Trust the Homebrew tap: current Homebrew refuses to load formulae from a third-party tap until `brew trust` has run. `distributed-doctor install` and `update` now run it, and the install instructions carry the line.
