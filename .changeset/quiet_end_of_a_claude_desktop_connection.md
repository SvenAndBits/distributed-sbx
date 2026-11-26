---
default: patch
---

### Quiet end of a Claude Desktop connection

`distributed-claude-desktop connect` printed "SSH stream interrupted: context canceled" into the session when `ssh` ended it normally. A connection that `ssh` closes now ends without a message.
