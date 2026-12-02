---
default: housekeeping
---

The release workflow pushes the release commit and its tag to `main` with the `RELEASE_PUSH_TOKEN` secret instead of the workflow token, which the `main` ruleset refuses, and fails before building when the secret is missing or cannot write.
