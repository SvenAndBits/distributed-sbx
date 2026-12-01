---
default: patch
---

The notice and error for a sandbox image whose login user is locked for SSH now advise rebuilding from `distributed-sandbox` 3.0.0 instead of 2.3.0, which is below the selectable image floor. A managed Docker boot failure names base 3.0.0 as the required base.
