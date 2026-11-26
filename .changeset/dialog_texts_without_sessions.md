---
default: patch
---

### Texts without agents and conversations

- The Restart, Delete Docker data and Force stop texts no longer mention agents or conversations. Destroy & recreate states that the conversation history of Claude Code and OpenCode on the guest disk is destroyed.
- The node's step before a Docker storage operation reads "stopping sandbox terminals", and hubd's 400 response to Delete Docker data without both confirmations reads "confirm volume loss and ending all terminals".
