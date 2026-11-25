# Keep relay lease state only in hubd

## Status

accepted 2026-10-20

## Context

A relay lease exists twice. hubd holds the browser-facing grant: the lease origin, bootstrap
tickets, browser grants, the idle and absolute lifetimes and the node instance. The node holds a
second record under the same id, created by `PUT /relay-leases/{id}` and removed by `DELETE`: topic,
port, the address and scheme confirmed at creation, the Host-rewrite option, open connections and,
for a sandboxed topic, the VM run that was attached when the lease was created.

The node ends its record without telling hubd. A sandbox VM stop or restart, including the
harness-setup reboot during preparation, closes the bound VM run and with it the node lease. hubd
still holds a live lease, reuses it when the operator opens the port again, and every request gets
the node's 404 `no such relay lease`. Each failed request counts as use, so the stale lease stays
live until it has gone 30 minutes without requests, up to 12 hours. Host-placement node leases do
not bind a VM run, but they can still end on the node through its own expiry or a changed listener
address.

Two mechanisms confine a lease today. Every node dial checks, before and after connecting, that the
topic owns a listener on the port at a local address. The VM-run binding additionally keeps a lease
from reaching a later run of the same topic, including one created by Destroy & recreate.

## Decision

hubd is the only holder of relay lease state. The node keeps no relay leases.

- hubd sends the target with every proxied request: topic, placement, port, scheme, public host and
  the Host-rewrite option, as `protocol.RelayTarget`. The node validates every field on each request
  and uses the target for that request only.
- At lease creation hubd asks the node once to check the port and probe the scheme (`POST
  /relay-probe`). hubd stores the scheme with its lease.
- For each request the node resolves the topic's placement at that moment: the host listener
  inventory, or the topic's currently attached VM run. It confirms the listener address once per
  request and builds the request's target URL and rewritten Host from it; the connection must reach
  that address and still be the topic's after connecting.
- A lease ends only in hubd: operator deletion, replacement, idle or absolute lifetime, a new node
  instance, topic archive or deletion, node forget, hub shutdown, and a Destroy & recreate of the
  topic's sandbox. hubd ending a lease cancels its proxied requests; the node aborts the guest
  connections of a cancelled request.
- A VM stop or restart that keeps the disk aborts in-flight guest connections but does not end the
  lease. The same lease reaches the next run of that VM. Requests while the VM is down answer 503.
- The listener address is not pinned across requests. A listener that moves to another local address
  of the same topic, for example from `127.0.0.1` to `::` after an application restart, keeps
  serving the lease.

## Consequences

- `PUT` and `DELETE /relay-leases/{id}`, the node `RelayLease` type and its expiry, pending-creation
  fencing and lease-level connection tracking are removed. Node, hubd and the desktop app upgrade
  together; there is no compatibility path.
- A lease now reaches later runs of the same VM. Only the per-request listener check confines it to
  the topic between runs; Destroy & recreate ends it in hubd.
- A node restart is still detected by hubd through the new node instance id, as before.
- The scheme stays fixed for the lease's lifetime. An application that switches between HTTP and
  HTTPS needs a new lease.
- Both placements behave the same way. macOS host placement still answers 501, at probe time and per
  request.
- Declared sandbox relays (the guest proxy armed from `relay.leases`) are separate and unchanged.
- How the relay marks its own refusals for the desktop app is in
  [IDL 0032](../idl/0032-mark-relay-refusals-with-a-response-header.md).
