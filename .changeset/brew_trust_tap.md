---
default: patch
---

Trust the Homebrew tap during install: current Homebrew refuses to load formulae from a third-party tap until `brew trust` has run. `distributed-doctor install` now runs it after `brew tap`, and the install instructions carry the line.
