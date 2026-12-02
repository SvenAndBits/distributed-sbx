# Architecture

This is the system as built. [Vision](vision.md) describes what distributed-sbx is for.
[Operator guides](docs/) cover setup and use; [ADRs](docs/adr/) and [IDLs](docs/idl/) explain why
the system works this way.

## System map

| Component  | Owns                                                            | Code                                     |
| ---------- | --------------------------------------------------------------- | ---------------------------------------- |
| **Hub**    | Operator UI, terminal rendering and per-profile view state.     | [`web/`](web/), [`app/`](app/)           |
| **Hubd**   | Operator login, node registry, topic records and orchestration. | [`hubd/`](hubd/)                         |
| **Node**   | Sandbox VMs, terminal PTYs, guest sshd and live credentials.    | [`daemon/`](daemon/)                     |
| **Doctor** | Installation, checks, repairs and updates on one machine.       | [`doctor/`](doctor/), [`setup/`](setup/) |

The hub submits intents, not node commands. It is a static bundle that ships in the Electron desktop
app, on a separate origin from hubd. Hubd ships as a native Linux or macOS service and as a Linux
container. The doctor can diagnose an installation even when its daemon cannot run. The native macOS
hubd uses cgo for login Keychain access and is built on a Mac by `make darwin-hubd`. Mac components
require macOS 26 or later. The Mac node is built for Apple Silicon only. Sandbox nodes link the
native runtime through cgo and ship a pinned runtime and same-architecture guest layer. Linux
sandbox packages target amd64 and arm64; see the platform limits in [Sandboxing](docs/sandboxing.md)
and package choices in [Installing by hand](docs/manual-install.md).

### The protocol contract

[`protocol/`](protocol/) and [`web/src/api/protocol.ts`](web/src/api/protocol.ts) are maintained
together, checked against shared JSON fixtures. [`tunnel/`](tunnel/) owns the reverse-tunnel
framing. [`api.node.yaml`](api.node.yaml) describes the node's guest API: the Vault, Fleet, browser
and MCP routes a sandbox guest reaches with its topic bearer. Node, hubd and hub upgrade together
when their common protocol changes. The Go module path has no version suffix at major 1; from 2.0.0
it carries `/vN` to follow Go's semantic import versioning. [Releasing](docs/releasing.md) describes
how it changes.

## Connections and trust

### Enrollment and identity

The node dials hubd and multiplexes HTTP requests in both directions over one WebSocket. Hubd does
not need a routable address for the node. Hubd-originated streams terminate at the node API;
node-originated streams reach a handler whose caller is the registered tunnel identity, not a
request field. Tunnel frames have a bounded payload and a slow stream can be dropped rather than
block the connection.

A bounded, typically single-use enrollment token is exchanged for a node credential stored in
`credentials.json`. Hubd stores secret hashes. A reconnect supplies current capabilities, a
per-start daemon instance ID and the bearer for the privileged node API. Hubd revokes the node
credential and closes the tunnel when forgetting a node. An unenrolled or forgotten node keeps
retrying and rereading its credential file: it cannot distinguish a hub reset from deliberate
removal, and this lets enrollment reach an already-running daemon
([`daemon/hublink`](daemon/hublink/)).

### Operator and execution credentials

- **Operator:** hubd authenticates one operator, with full instance access. Its host-only secure
  login cookie and bearer represent the same login. The desktop app serves its page from `app://`
  origins, which hubd accepts; any other origin must be on the `--origins` allowlist, which exists
  for a self-served development build of the web bundle, and hubd rejects unlisted origins before
  dispatch. Electron keeps each profile's cookies in its main process and sends them only to that
  profile's hub. Topic browser tabs do not inherit hub cookies, the preload bridge or device
  permissions, and public tabs cannot navigate to loopback OAuth callbacks
  ([Browser launch](docs/browser-launch.md)).
- **Node:** the privileged node API is for hubd. The generic operator proxy does not expose raw
  execution or relay routes and never forwards the operator's credential. The hubd HTTP listener is
  plaintext and defaults to loopback; remote deployments rely on a TLS front, including WSS for the
  node connection ([Installing by hand](docs/manual-install.md#the-hub)).
- **SSH stream:** a local SSH client reaches a topic's guest sshd through two hubd operator routes:
  `GET /api/topics/{topicId}/sshd` answers the login user and host keys, and
  `/api/topics/{topicId}/sshd/stream` is a binary WebSocket carrying the SSH connection. Both accept
  the operator bearer in the `Authorization` header only and refuse any request with an `Origin`
  header, so a web page cannot open them with the login cookie. Each request carries one Ed25519
  public key, which the node appends to the guest's authorized keys. Hubd dials the node's stream
  route through the tunnel with the node credential; the node dials sshd on guest-loopback port
  29022 inside the current VM run. Hubd and the node copy bytes; SSH runs between the client and the
  guest. A topic that is not running refuses the stream. The routes are not MCP tools
  ([ADR 0060](docs/adr/0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md),
  [IDL 0108](docs/idl/0108-authorize-the-helpers-key-on-connect.md)).
- **Guest:** guest code reaches the guest listener's Vault, Fleet, browser and MCP surfaces with the
  topic's bearers, not the privileged node API.
- **Topic MCP:** opting in grants a sandbox topic a separate bearer readable by processes in that
  VM, not an operator login. Hubd verifies the calling node and enabled sandbox topic, then resolves
  access per tool: allow, approval or blocked. Pending approvals are transient and redact tagged
  credential fields. Tool access is instance-wide, including targets on the host; a catalog default
  can depend on the target. MCP configuration and approval routes are not tools. The node writes the
  `distributed-hub` server and its pre-allow into the guest-wide Claude Code and OpenCode
  configuration at preparation and restart while the topic has MCP enabled, and removes them
  otherwise. See [MCP](docs/mcp.md),
  [IDL 0102](docs/idl/0102-write-the-hub-mcp-server-and-its-permissions-into-guest-wide-harness-configuration.md),
  [ADR 0003](docs/adr/0003-expose-the-hub-api-to-sandboxed-agents-through-tiered-mcp-tools.md),
  [ADR 0053](docs/adr/0053-let-mcp-tools-act-on-the-whole-instance-including-topic-creation.md),
  [IDL 0017](docs/idl/0017-distinguish-conditional-mcp-defaults-from-explicit-levels.md) and the
  [catalog](hubd/api/mcp_catalog.go).

## Data and credential ownership

Hubd's durable records live in SQLite. The schema starts from one baseline migration and later
migrations only move forward; hubd refuses a database written by a newer hubd or not created by its
migrations ([IDL 0104](docs/idl/0104-squash-the-hubd-schema-to-one-baseline-migration.md)). Writes
use one WAL writer; `synchronous=NORMAL` permits recent commits to be lost on power loss or OS crash
([IDL 0078](docs/idl/0078-commit-ordinary-hubd-writes-with-synchronous-normal.md)).

Hubd encrypts secret columns; it does not encrypt the whole database or every payload. On native
Linux the key is sealed to a TPM2 and made available through systemd credentials; on macOS it is
wrapped by a key in the login Keychain. The recovery code provides a separate wrap. A running hubd
holds the unwrapped key, so this is protection at rest, not against a compromised hubd. See
[`hubd/hubcrypt/`](hubd/hubcrypt/) and [Installing by hand](docs/manual-install.md). Hubd
distinguishes desired startup settings from the configuration its durable state has accepted; a
pending change keeps the accepted set in use
([Hub startup configuration](docs/hub-configuration.md)).

Hubd retains forge account credentials, registry credentials, the terminal shell list and other hub
settings; it passes only execution-specific inputs to the owning node. Native harness OAuth grants,
in contrast, live in the node account's native stores. On macOS the Claude broker uses Claude's
selected Keychain authority. Keychain access can prompt, successful reads do not prove write access,
and observed-change checks are not cross-process compare-and-swap. See
[Provider login recovery](docs/provider-login-recovery.md) and
[ADR 0032](docs/adr/0032-use-the-shared-apple-tool-for-claude-keychain-access.md).

Claude Code and OpenCode keep their conversations in the guest. Nodes own the host checkout, sandbox
runtime state and managed Docker disks and manifests. Those files are not backed up by hubd.

## Terminals

Hubd starts no agent. An operator opens a topic terminal and, where the project image installs
Claude Code or OpenCode, starts it by hand
([ADR 0057](docs/adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md)).

The hub polls pending Fleet requests and MCP approvals separately from the overview. An MCP approval
names the calling topic, not a process inside it.

### Snapshot and subscribe

The node owns a VT emulator for each PTY. Attach takes the current screen and scrollback snapshot
and subscribes to subsequent output atomically; it does not replay an old transcript. The node alone
answers terminal queries. A slow attachment is dropped rather than stalling the PTY and can open a
fresh snapshot. The WebSocket uses binary frames for terminal bytes and JSON control frames for
snapshots, resize and exit ([`daemon/pty/`](daemon/pty/)).

A terminal pane asks hubd for a short-lived, single-use ticket for the terminal's node. The socket
upgrade spends it and only attaches to an existing terminal: it cannot start anything itself
([`hubd/api/attach.go`](hubd/api/attach.go)).

Operator terminals are nonpersistent shell PTYs that belong to a topic and run in its ready sandbox.
Hubd opens, lists and closes them through the topic's routes, and the overview carries each topic's
terminals from the node. The node takes generation, checkout and declared guest environment from the
topic's preparation and passes the topic's Vault and MCP bearers. Stop, Restart, Destroy & recreate
and topic deletion end every terminal of the topic
([ADR 0057](docs/adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md),
[Terminal shells](docs/terminal-shells.md)). OSC 52 can request a clipboard write, but the terminal
never exposes the operator's clipboard for reads.

A topic is also reachable over SSH. On each connection the node starts the image's own `sshd`, if it
is not running, with a node-written configuration in `/etc/distributed-sshd`: guest loopback only,
key login for the image user only, client-to-guest TCP forwarding only, and every session and SFTP
forced through a node-written session script. The script loads the topic's terminal environment,
enters the terminal's start directory and runs the client's command or a login shell. An open SSH
stream counts as activity for idle stop; Stop, Restart, Destroy & recreate and topic deletion end
it. An image without `sshd`, or whose login user is locked, fails the connection with `424` and a
topic notice
([IDL 0109](docs/idl/0109-start-the-images-sshd-lazily-on-a-reserved-loopback-port.md)).

An operator image paste into a topic terminal uploads a private copy through the authenticated node
proxy. The node writes it under literal `/tmp` as the topic VM's image user. The hub inserts the
quoted returned path only into the same terminal's live socket, without submitting it. Completed
copies follow the guest's normal temporary-file policy
([IDL 0094](docs/idl/0094-write-terminal-image-pastes-to-literal-tmp.md)).

## Placement and preparation

Every topic runs in a sandbox ([ADR 0056](docs/adr/0056-run-every-topic-in-a-sandbox.md)), and its
node is fixed. A topic's terminals share one microVM. A project topic's VM is prepared from the node
account's project checkout; an ad-hoc topic has none. A node without the VM runtime (the build
without the `sandboxvm` tag) reports no sandbox capability and runs no topic. Stop retains disk
state, not processes or terminal screens. If an expected VM or snapshot is missing, the node fails
rather than booting a replacement
([ADR 0024](docs/adr/0024-keep-sandbox-runtime-state-under-one-node-owned-data-root.md)).

When the node stops (service stop or restart, package upgrade, reboot), it stops every running VM
the way the idle stop does, in parallel within a budget of 60 seconds on Linux and 8 seconds on
macOS: terminals and SSH end, the guest shuts down, its disk is captured into the topic's snapshot,
and the topic is reported stopped to hubd, which shows it with Start. Lifecycle commands arriving
meanwhile are left undelivered; a command accepted before the stop runs to its end within the
budget, and its topic is stopped after it. A second SIGTERM or Ctrl-C ends the stop at once. The
systemd units send SIGTERM to the node alone (`KillMode=mixed`) and kill what remains after it exits
or after 120 seconds. At startup the node reattaches running VMs. A stopped VM without a snapshot,
which a crash, a kill or a VM that did not stop in time leaves, is restored as stopped when the
topic's prepared mark is present, its generation is the one lifecycle custody last accepted, and no
deletion is fenced; any other such VM, the remnant of an interrupted delete or rebuild, is not
offered back ([IDL 0112](docs/idl/0112-stop-sandbox-vms-when-the-node-stops.md)). On Linux the node
moves itself into a `daemon` leaf of its delegated cgroup and its VMs and terminals into
`workloads`; a root that a restart left as a threaded root is turned back into a domain first
([ADR 0038](docs/adr/0038-isolate-node-sessions-in-a-delegated-cgroup-subtree.md)).

The new-topic dialog and agents (through `probe_sandbox`) probe project eligibility and node
capability, including builder availability where applicable. The probe may clone a checkout and is
advisory, not proof of preparation. Hubd composes the configuration at creation when checking Vault
grants, which requires a connected node and a checkout. It does not repeat the capability probe.
Preparation separately composes and applies the configuration. Ad-hoc topics need a connected,
healthy sandbox-capable node and probe no checkout.

Hubd composes repository and hub project layers; the node executes the stamped result. Fresh
preparation takes the sandbox harnesses from the declaration of the project image; the default
image, 3.0.0, carries no agent and a topic on it has no harness. The default image also carries
`openssh-server`, with `ssh.service` and `ssh.socket` masked and no host key, and `bubblewrap`; its
`agent` user is unlocked for key login. Restart and automatic login grants use the applied sandbox
profile, not the list of known harness names; a harness that is not declared gets no login.
Preparation checks the image contract and declared harnesses, clones fresh in the guest, and runs
setup there. Only explicitly exposed checkout paths are mounted read-only from the host; the host
working tree is not otherwise the guest's working tree. A project Dockerfile is an explicit
exception to guest execution: build `RUN` steps execute through host Docker, with a filtered context
and restricted build options ([Sandbox builds](docs/sandbox-builds.md)). An ad-hoc sandbox uses the
shared ad-hoc layer, starts in guest home, and has no checkout-relative inputs, custom build or
project cloud grants ([ADR 0042](docs/adr/0042-sandbox-topics-without-a-project.md)).

### Guest network and credential boundaries

Guest networking denies by default. Its DNS-based allow policy and permitted host-alias ports are
set at boot; changes apply at Restart. Brokered clone credentials, provider OAuth and configured
secrets use placeholders substituted only toward their authorized destinations. A placeholder
prevents direct extraction of the underlying credential, not its authorized use; processes sharing a
VM share the topic trust boundary. TLS interception is normally limited to destinations where
substitution is needed; other traffic is spliced. Splicing does not enforce strict hostname
matching, and trace mode intercepts rather than splices. Sandbox login supports device code or
paste, not an in-guest browser or loopback callback. See [Sandboxing](docs/sandboxing.md) and the
[configuration reference](plugins/distributed/skills/sandbox-config/reference.md).

- **Registry and cloud:** private image pulls get exact-host credentials on the owning node, not in
  the guest. Hubd checks new and changed Vault grants against the composed checkout and hub
  configuration; approved grants remain snapshots. Hubd holds the Google refresh authorization and
  advances the access epoch at Archive. IAM Terraform rendering in hubd uses the current composition
  and needs no cloud token; the CLI writes to the configured destinations in the topic's sandbox
  ([Registry credentials](docs/registry-credentials.md),
  [distributed-vault](docs/distributed-vault.md),
  [Vault configuration](docs/vault-configuration.md),
  [Google connection](docs/google-connection.md),
  [IDL 0093](docs/idl/0093-generate-vault-terraform-in-hubd-from-the-composed-config.md),
  [IDL 0101](docs/idl/0101-check-vault-selections-against-the-composed-configuration.md)).
- **Agent instructions:** at preparation and restart the node writes a `SessionStart` and a
  `SubagentStart` hook into the guest's `~/.claude/settings.json`. They print a static text that
  names the sandbox and the Fleet, Vault and build guides and commands; Claude Code adds it to every
  session and subagent. The node replaces its own hooks, recognised by their command prefix, and
  keeps the rest of the file. OpenCode gets no instructions
  ([Agent instructions](docs/sandboxing.md#agent-instructions),
  [IDL 0113](docs/idl/0113-tell-claude-code-about-the-sandbox-through-settings-hooks.md)).
- **Guest sshd:** the node writes an SSH session's environment, the topic's Vault and MCP bearers
  included, to `/etc/distributed-sshd/session.env` on the guest disk, readable by the login user's
  group, and rewrites it on every connection. The bearers are on the guest disk and in its snapshots
  ([IDL 0109](docs/idl/0109-start-the-images-sshd-lazily-on-a-reserved-loopback-port.md)).
- **SSH:** sandbox SSH and Fleet private keys remain in hubd. Node and guest agents forward signing
  requests; hubd checks current topic and key authority. Sandbox SSH uses an authorized key/trust
  snapshot pinned to a boot, with deleted keys denied immediately. Fleet grants are per share, not
  per machine, and Fleet uses host-bound OpenSSH signing
  ([Sandbox SSH access and signing](docs/ssh-access-signing.md), [Fleet](docs/fleet.md)).

## Topic lifecycle

Every topic, project or ad-hoc, has a durable environment lifecycle. An environment can be
`preparing`, `ready`, `stopped` or `failed`. Hubd stores intent, the node executes a typed command
serialized per topic, and hubd applies observations through the reducer in
[`hubd/lifecycle/`](hubd/lifecycle/) inside a [`hubd/store/`](hubd/store/) write transaction.

- **Intent and command:** create commits the topic, lifecycle and `prepare` together before
  returning `202`. A durable drain delivers operations at least once; the node deduplicates by
  operation ID. The operation kinds are `prepare`, `restart`, `recreate`, `suspend`, `activate`,
  `force-stop`, `delete-docker-data` and `rearm-relay`. Hubd retains only the current or latest
  operation (`accepted`, `running`, `succeeded` or `failed`); a conflicting intent while one is
  active gets `409`. Mutations use an expected revision, and clients order snapshots by revision,
  not timestamps.
- **Observation:** progress, reconnect reconciliation and idle-stop reports have independent
  sequences, fenced by topic, generation and daemon instance. Exact duplicates are safe; different
  evidence at the same sequence conflicts. Reconciliation can settle interrupted operations or
  contradictory state. Silence does not fail undelivered intent. A failed sandbox keeps the
  environment for diagnosis; recovery is explicit Destroy & recreate, not automatic retry.
- **Restart versus recreate:** Restart keeps the disk and applied image/build/harness profile, and
  applies runtime configuration. Recreate validates the current profile, replaces the environment,
  and advances the generation. Old commands and reports cannot mutate the new generation. Neither
  action is triggered by a socket attachment.
- **Stop, Archive and cleanup:** Stop and Archive are filing flags. Both record sandbox suspend
  intent in the filing transaction; Archive also clears the topic's Fleet access, advances its Vault
  and SSH access epochs and ends its relay leases. Neither captures conversations
  ([ADR 0058](docs/adr/0058-keep-archive-as-a-filing-flag-without-captures.md)). Topic deletion
  leaves a durable cleanup errand with exact resource identities; the node fences the topic and
  acknowledges each category independently. Cleanup takes precedence over replay on reconnect;
  unresolved errands eventually become node alerts. Start unfiles a stopped topic and restarts its
  sandbox, because activation does not boot a VM; it restarts an idle-stopped sandbox the same way
  ([IDL 0106](docs/idl/0106-replace-park-with-stop-and-restart-the-environment-on-start.md)).
  Unarchive activates the sandbox, which fences obsolete suspend work and leaves the topic stopped
  until Start. Start while a suspend is still pending activates instead of restarting. A stopped or
  archived topic refuses Restart; Destroy & recreate stays available and unfiles the topic, clearing
  its stopped or archived flag in the transaction that records the recreate, so a stopped or
  archived topic's sandbox never runs.

### Managed Docker

Managed Docker is sandbox-only. Project topics inherit the hub's default unless overridden; ad-hoc
topics default off and have no project Docker cache. The initial hub default for project topics is
on. The VM root, disposable Docker working disk and retained volume store are separate. Stop,
Archive, Restart, disabling Docker and Destroy & recreate keep the entire volume store, including
manifests and anonymous volume identities. Only confirmed Docker-data deletion, topic deletion or
Docker's explicit volume deletion removes it. Missing expected volumes fail rather than silently
creating a blank store. Project golden disks seed working storage without authorizing volume
replacement ([Docker storage](docs/sandbox-docker-storage.md),
[ADR 0039](docs/adr/0039-clone-sandbox-docker-working-disks-from-a-project-golden-disk.md)).

## The relay

An operator can open a topic listener on an isolated browser origin under the configured
`--relay-host` (`DISTRIBUTED_RELAY_HOST`). Hubd holds ephemeral lease state; the node verifies the
topic owns the listener on every request. The relay dials inside the current guest without a host
port mapping and sees listeners in the guest init's network namespace. Stop and Restart interrupt
connections without ending the lease; requests while the guest is unavailable fail. Destroy &
recreate, topic archive or deletion, a new node instance or hubd restart ends the lease
([ADR 0027](docs/adr/0027-keep-relay-lease-state-only-in-hubd.md)). The SSH stream dials the guest
the same way, without a lease.

Lease bootstrap uses a short-lived, single-use ticket and a host-only browser grant. Leases expire
after 30 minutes idle or 12 hours total. The proxy does not forward hub credentials or application
`Authorization`, checks origin on unsafe requests and upgrades, and strips response cookie `Domain`
attributes. The hub API and app are kept outside the relay namespace. See the
[install guide](docs/manual-install.md#the-relay) for configuration and
[relay limitations](docs/sandboxing.md#relay-limitations). `--relay-scheme` defaults to HTTPS, which
needs wildcard DNS and TLS for remote use; HTTP is limited to localhost names.

**Declared relay URLs are guest-only.** A sandbox's `relay.leases` declares stable names routed by a
guest-local proxy, with guest trust configured at boot for HTTPS. Hubd's external router rejects the
declared two-label names with `404`. Normal browser-accessible leases are separate.

## Claude Desktop

`distributed-claude-desktop` (`claudedesktop/`) runs on the operator's machine with its own hub
login. Its `sync` service polls `GET /api/overview` and writes every topic as a `Host` block in its
own `ssh_config`, included from `~/.ssh/config`, and as an entry of `sshConfigs` in
`~/.claude/settings.json`; it owns the entries whose id carries its hub prefix
([ADR 0061](docs/adr/0061-sync-topics-into-claude-desktop-from-a-separate-helper.md),
[IDL 0110](docs/idl/0110-own-sshconfigs-entries-by-id-prefix.md)). Its `connect` is each host's
`ProxyCommand`: it asks hubd for the guest sshd's user and host keys, sending the helper's public
key for the node to authorise ([IDL 0108](docs/idl/0108-authorize-the-helpers-key-on-connect.md)),
writes the host keys into its `known_hosts`, then carries the SSH bytes over hubd's binary
WebSocket, which hubd bridges through the node tunnel to the guest's loopback sshd
([ADR 0060](docs/adr/0060-reach-a-topics-guest-sshd-through-hubd-and-the-node-tunnel.md)). Sync and
`connect` write the helper's state under a lock on its state directory, and sync writes only while
the login it started with is still in place; `logout` moves the login aside under that lock before
it removes anything. The helper ships as the Homebrew formula `distributed-claude-desktop` with a
`sync` service; the doctor treats it as an optional macOS component. See
[Claude Desktop](docs/claude-desktop.md).

**Claude Desktop's destinations are a per-topic switch.** Hubd stores it on the topic (on unless
creation turns it off) and stamps it on every prepare, restart and recreate command as
`claudeDesktop`; the node then adds the hosts of the catalog's network-only `claude-desktop` entry
to the boot's egress, beside and independent of any harness login
([IDL 0114](docs/idl/0114-open-claude-desktops-destinations-through-a-per-topic-switch.md)). The
last successful boot's value is kept with its applied configuration, so a changed switch is reported
as a pending network change until the next restart.

## File access

The file browser scopes ordinary reads to the selected root, which does not restrict an operator who
can open a shell. Node downloads have separate whole-file and range limits. Media links are
short-lived, operator-only to mint and bound to an active login; the file supplying bytes is checked
for secret exclusions on each opened target, not only when minting the URL. Only allowlisted media
and raster formats can render inline on the hubd origin; active content is served as an attachment.
PDFs render in the hub with a bundled pdf.js that reads them through a media link in HTTP ranges
([IDL 0098](docs/idl/0098-render-pdf-previews-in-the-hub-with-pdfjs-over-media-link-ranges.md)). See
[File details](docs/file-details.md) and
[IDL 0078](docs/idl/0078-pin-open-file-descriptors-for-media-authorization.md).

## Third-party notices

The packages, the app, the hub bundle and the container images carry the licence material of the
third-party code in them
([IDL 0115](docs/idl/0115-ship-third-party-notices-and-a-source-notice-for-the-bundled-kernel.md)).
The Go modules, npm packages and Rust crates are read from what the build linked or bundled, and the
build fails on one without a licence text or with a licence outside a permissive allowlist; the
runtime accepts one MPL-2.0 crate by name. Files copied in outside those dependency graphs are
declared with the licence their own licence file states, which the allowlist does not limit:

- **Go binaries:** `packaging/third-party-notices.sh` writes `THIRD_PARTY_NOTICES` from the modules
  in each binary's build information, for every `.deb`, tarball, Homebrew archive and the hubd
  image. `make lint` checks every shipped command on every platform.
- **Hub and login plugin bundles:** the Vite and esbuild builds write `THIRD_PARTY_NOTICES.txt` from
  the modules they bundled; the plugin's notices travel wherever the plugin does, into the guest
  included. The hub's adds the font and icon licences and the pdf.js assets
  `web/vite/pdfjs-assets.ts` copies beside the bundle. It ships Liberation Sans 2.1.5 under the
  OFL-1.1, which `make fonts` fetches into `web/src/fonts/pdfjs/`, under the names of the
  GPL-licensed Liberation Sans in pdfjs-dist; the build fails when a copied pdf.js folder has a
  licence file without a declared entry or a Liberation file without a replacement.
- **Desktop app:** Electron's and Chromium's licences, the hub's notices, and
  `THIRD_PARTY_NOTICES.txt` for the npm packages of its main process. `make app` checks all three.
- **Sandbox runtime:** its release archive has no licence files, so `packaging/runtime-fetch.sh`
  adds `packaging/runtime-notices/` to the runtime tree: the Apache-2.0, GPL-2.0 and LGPL-2.1 texts,
  the Rust crate notices, and `SOURCE`, which names the fork commits of the kernel and its patches.
  `packaging/runtime-notices.py` regenerates them when the runtime pin moves, and a test ties them
  to the pin. The guest filesystem image has no notices of its own; the node package's cover its
  binaries.
- **Container images:** licence and source labels, and a manifest of every Debian package with its
  source version, by which the Debian source is fetched ([Releasing](docs/releasing.md)). The
  sandbox image adds `/etc/distributed-sandbox/THIRD_PARTY_NOTICES` with the licence texts of the
  tools it downloads outside apt at a pinned version, which `check.sh` requires.

## Other hub-owned records

- **Projects:** hubd binds a repository to a project by provider, instance and upstream identity.
  See [Moving a repository](docs/moving-a-repository.md).
- **Presentation metadata:** topic names are hubd state, separate from where a topic executes.

[`AGENTS.md`](AGENTS.md#layout) maps the repository packages.
[`.agents/testing.md`](.agents/testing.md) describes the test boundaries.
