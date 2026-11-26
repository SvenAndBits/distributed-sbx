---
default: housekeeping
---

### Keep tests away from the operator's Claude Keychain

Go tests on macOS no longer read the operator's Claude Code login from the default Keychain: the OAuth grant store takes its Keychain from the node's wiring, the Keychain reader refuses the default search list inside a test binary, and OAuth grant and broker values redact their tokens when formatted or logged.
