---
default: housekeeping
---

The release workflow pushes the release commit and its tag to `main` with the `RELEASE_PUSH_TOKEN` secret instead of the workflow token, which the `main` ruleset refuses, from a separate job that checks the commit built by `prepare`; a first job fails the release before building when the secret is missing or Git cannot push with it.
