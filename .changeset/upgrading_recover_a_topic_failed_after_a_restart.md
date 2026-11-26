---
default: upgrading
---

### Recover a topic failed after a Restart and a node reconnect

A topic that an earlier release already marked failed after a failed Restart and a node reconnect stays failed. Recover it without Destroy & recreate by stopping and starting it through the hub API: `PUT /api/topic-views/{nodeId}/{topicId}` with `{"stopped": true}`, then with `{"stopped": false}`.
