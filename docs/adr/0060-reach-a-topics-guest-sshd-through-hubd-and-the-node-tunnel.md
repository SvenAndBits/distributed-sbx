# Reach a topic's guest sshd through hubd and the node tunnel

## Status

accepted 2026-11-26

## Context

Claude Desktop opens remote sessions over SSH: it connects to a host from its `sshConfigs` list,
deploys its remote server into the account's home and works through SSH and SFTP. To use a topic
this way, an SSH connection from the operator's machine has to reach the topic's sandbox VM.

The operator's machine reaches only hubd. Nodes dial hubd and serve their API through the reverse
tunnel; a topic's VM has no address outside its node. Two existing paths cross these hops:

- The attach socket (`hubd/api/attach.go`): the browser opens a WebSocket to hubd, hubd dials the
  node's WebSocket through the tunnel with the node's credential and copies messages between both.
  The browser cannot set an `Authorization` header on a WebSocket, so it spends a single-use ticket
  instead.
- The relay ([ADR 0027](0027-keep-relay-lease-state-only-in-hubd.md)): hubd holds a lease and sends
  the target with every proxied request; the node reaches a guest port through `GuestRelay`
  (`daemon/sandbox/vm/relay_vm.go`), which is bound to the topic's attached VM run. Browser access
  goes through bootstrap tickets and browser grants because a browser cannot present a bearer.

The operator's TLS front for hubd already passes WebSocket upgrades: nodes enroll over `wss://` and
the hub's terminals use the attach socket.

The microsandbox SDK has its own SSH server. It serves one connection over the standard input and
output of the process that runs it, which the node daemon cannot offer per connection.

[ADR 0006](0006-mirror-every-hub-api-change-in-the-mcp-catalog.md) keeps shell and process access
out of the MCP catalog.

## Decision

- The path is: operator machine → hubd operator route → node tunnel → `GuestRelay` → an sshd
  listening on the guest's loopback interface.
- hubd serves the stream as a binary WebSocket on an operator route. The route accepts the operator
  bearer in the `Authorization` header only and refuses any request that carries an `Origin` header,
  so a web page cannot open it with the operator's cookie. hubd dials the node through the tunnel
  the way the attach socket does, adding the node's credential.
- No relay lease and no ticket. The client is a local helper, not a browser, and sends
  `Authorization` itself, so neither the ticket of the attach socket nor the lease and browser grant
  of ADR 0027 is needed.
- The routes are not MCP tools. They are listed as not exposed with the reason "shell access", per
  ADR 0006.
- A connection to a topic that is not running fails. Nothing is started on connect.
- Open SSH streams count as activity for the node's idle stop, as open terminals do.

Alternatives considered:

- The microsandbox SDK's SSH server. Rejected: it serves one connection over the standard streams of
  the process that runs it, which does not fit a long-running daemon serving many connections.
- Exposing the guest sshd on a node port. Rejected: the operator's machine does not reach nodes
  directly, and each node would need its own address, port management and firewall rules.
- An SSH gateway in hubd that terminates SSH and opens a channel to the guest. Rejected: hubd would
  hold SSH keys and session logic per topic; the WebSocket route copies bytes and keeps SSH between
  the client and the guest sshd.
- HTTP `CONNECT` or a raw HTTP `Upgrade` to a byte stream. Rejected: the operator's TLS front is
  known to pass WebSocket for node enrollment and attach; other upgrades are not guaranteed to pass.

## Consequences

- SSH traffic shares the node tunnel with every other request. The tunnel has no flow control: a
  stream is dropped when more than 8 MiB is queued, or more than 1 MiB with no progress for 5
  seconds (`tunnel/client.go`). A large SFTP transfer to a slow reader can end its connection.
- Any holder of the operator bearer gets a shell in every running topic, as the hub's terminals
  already allow.
- A topic that is stopped or archived refuses connections until the operator starts it.
- An open SSH session keeps its topic from idle stop for as long as it is open.
- How the client is installed and authorised is in
  [ADR 0061](0061-sync-topics-into-claude-desktop-from-a-separate-helper.md),
  [IDL 0108](../idl/0108-authorize-the-helpers-key-on-connect.md) and
  [IDL 0109](../idl/0109-start-the-images-sshd-lazily-on-a-reserved-loopback-port.md).
