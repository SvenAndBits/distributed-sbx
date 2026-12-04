---
default: housekeeping
---

The release workflow's check of the release commit accepts a Go file whose rewritten import block contains an unchanged blank line between two import groups; it refused such a file and stopped a major release before the push.
