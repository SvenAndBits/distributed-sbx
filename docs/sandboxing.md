# Sandboxing: what it holds, and what it does not

Every topic runs in its own virtual machine on its node, with or without a project. This page is
what to know before you trust one with something.

## What it holds

- **The project runs inside the VM.** Its clone, its setup commands and its terminals are all in
  there. Nothing they run writes to the node's own checkout.
- **Host files are invisible unless the project lists them.** `host.expose` in the project's
  `.distributed/sandbox.yaml` names checkout-relative paths, and they are mounted read-only at
  `/mnt/host`. Read-only is the only exposure there is: there is no writable mode, and asking for
  one fails the file.
- **A credential's value is substituted on the wire, not handed over.** Code in the VM holds a
  placeholder; the node puts the real value on a request as it leaves for a host you approved — a
  harness's login exchange included — and nowhere else. It is the requests the node carries that
  this covers.
- **The network is closed by default.** Only the hosts the project lists are reachable, plus the
  ones the topic's own harnesses need to sign in and reach their model, and the Anthropic hosts
  Claude Desktop's Claude Code needs while the topic's **Claude Desktop** switch is on (the default;
  see [Claude Desktop's destinations](claude-desktop.md#claude-desktops-destinations)); everything
  else is denied and reported to you. A denied host that belongs to a known ecosystem is labelled
  with it — see [Known domains](#known-domains).
- **The first login can be done from inside the sandbox.** A node whose harness has never signed in
  on the host needs no login there first: sign in from a topic terminal, and the real tokens land on
  the node while the VM keeps placeholders. Every sandbox on a node shares the node's login: once
  the node holds one, signing in again inside a VM replaces it, the way a token refresh does.
- **OpenCode logins are brokered only for a topic that declares `opencode`, from a node with
  OpenCode.** A topic that does not declare it gets no OpenCode login, no login plugin and no
  rewritten OpenCode configuration. A node without `opencode` on its service's PATH prepares topics
  normally but brokers no OpenCode login and adds no Anthropic login plugin to the guest's OpenCode.
  OpenCode in the guest signs in by itself, and its OpenAI and xAI logins keep their real tokens in
  the VM. It offers an Anthropic login only when the project's own OpenCode configuration adds a
  plugin for it. That login uses the token endpoint of Claude Code's login, so in a topic that also
  has Claude Code the node can record it as the node's Claude Code login, replacing the one it held,
  and the VM then holds placeholders; in a topic without Claude Code its real tokens stay in the VM.
  A topic that held an OpenCode login before `opencode` left the node keeps it until Destroy &
  recreate, which prepares the new environment without one.
- **A declared harness brings its own login.** The default image carries no agent, so a topic on it
  has no harness and no brokered login. A project image that installs Claude Code or OpenCode lists
  it under `harnesses` in `.distributed/sandbox.yaml`; the node checks the program on `PATH` and
  selects its logins and hosts. `harnesses` is valid only beside `image` or `build`. A project that
  lists a harness's login under `secrets.services` is refused, saying so; so is `anthropic` without
  `claude-code` and an OpenCode login without `opencode` in `harnesses`.
- **Your own key wins where you declared one.** If the project's `secrets` already send a value to
  the host a harness login authenticates against — `api.anthropic.com`, say — that login is not
  brokered and your secret keeps the host: one credential per host is what the runtime can enforce.
  Preparation says which login it withheld and which of your secrets took it, so it is a choice you
  can see rather than a login that quietly is not there.
- **Agents run in the guest.** The default sandbox image carries no agent. Where a project image
  installs Claude Code or OpenCode and declares it, open a terminal on the topic and start it there;
  its conversations stay in the guest. Claude Code is told about the sandbox's Fleet, Vault and
  build tools at session start ([Agent instructions](#agent-instructions)). Claude Desktop installs
  its own Claude Code in the guest ([Claude Desktop](claude-desktop.md)).
- **A topic never falls back to the host.** If the sandbox cannot be established, the topic fails
  and says so. Nothing runs on the host instead.

## What it does not

- **This is beta, on a beta runtime.** Sandbox and the VM runtime under it are both beta. A project
  is eligible if its checkout has `.distributed/sandbox.yaml` or the hub has saved project
  configuration. Topics with no project can always be created on a sandbox-capable node.
- **The topic is the boundary — not the terminal.** Every terminal in one topic shares one VM, so
  they share its files, its processes and its credentials. Two topics get two VMs. Work you want
  kept apart goes in two topics.
- **A granted credential can be spent.** A placeholder stops code in the VM from reading a
  credential's value; it does not stop it from using it. Whatever the credential can do at the hosts
  you approved, an agent in that topic can do.
- **A repository token is only as narrow as its provider makes it.** distributed-sbx stores a token
  per repository, but that is bookkeeping, not a limit it can enforce. A fine-grained token reaches
  the repositories you picked at GitHub. GitLab PAT access follows the token's scopes and account
  permissions; filing it under one project does not restrict it to that project. A GitHub classic
  token with the `repo` scope reaches every repository your account can, whichever repository you
  saved it under.
- **A project Dockerfile builds on the host.** A project that builds its own image has those build
  instructions run through Docker on the node, before the VM exists. distributed-sbx blocks host
  networking, host mounts, privileged entitlements, SSH forwarding, build secrets and Docker socket
  access, and bounds CPU, memory, time and cache — but that is not the VM's isolation. Each project
  builds through a builder named `distributed-<instance folder>-<upstream ID>-<repository name>`,
  and every image its topics build stays in the node's runtime cache until the last topic that built
  it is deleted.
- **A first login can leave provider fields in the VM.** When a harness logs in for the first time,
  a provider may hand back fields distributed-sbx does not know. Those may stay in the VM or be kept
  beside the credential as non-secret metadata. Credentials and token values distributed-sbx does
  know still never enter it.
- **SSH signing is optional, not enforcement.** No selected signer means unsigned commits by
  default; selected signing failures fail the commit. Explicit Git configuration can override the
  default. All code in a VM may use every available hub SSH key, though private keys remain in hubd.
  See [SSH access and signing](ssh-access-signing.md) for import, registration, trust and restarts.
- **A VM lost between snapshots can lose root work.** Root files and conversations written since the
  last snapshot can be lost. Managed Docker volumes are separate retained disks, not part of a root
  snapshot or a historical multi-disk rollback. An unclean stop does not promise application
  consistency. See [Docker and storage retention](sandbox-docker-storage.md).
- **`trace` logging writes credentials to disk.** Sandbox logging (**Settings → Sandbox
  diagnostics**) is developer diagnostics written to each Sandbox runtime's logs on its node (see
  [Sandbox logs](#sandbox-logs)). It is off unless you turn it on, and turning it on selects
  `debug`; the level beside the switch changes it. A change is saved immediately and takes effect
  when each sandbox next starts or resets. Nothing in those logs is redacted, and what they saw
  should be rotated afterwards.

## Agent instructions

At preparation and restart the node writes a `SessionStart` hook and a `SubagentStart` hook into the
guest's `~/.claude/settings.json`. Each hook prints a fixed text, and Claude Code adds it to the
context of every session and every subagent, whether Claude Code was started in a topic terminal or
by Claude Desktop. The text tells the agent:

- It runs inside a distributed-sbx sandbox topic.
- `/opt/distributed/bin/distributed-fleet list` lists the machines and SSH accounts shared with the
  topic, and the regular `ssh -F` with the returned configuration path and target connects to one
  ([Fleet](fleet.md)).
- `/opt/distributed/bin/distributed-vault list` lists the granted cloud profiles, `distributed-vault
  exec <profile> -- <command>` runs a command with a profile's credentials, and
  `/opt/distributed/share/vault-configuration.md` is the configuration guide
  ([distributed-vault](distributed-vault.md)).
- The sandbox terminates TLS on the destinations a secret can travel to, and
  `/opt/distributed/share/sandbox-builds.md` is the guide to read before changing a Dockerfile for a
  certificate error ([Sandbox builds](sandbox-builds.md)).

The text contains no list of machines or profiles; the agent runs the commands to get the current
ones. A session started before the hooks were written, or before a restart changed them, keeps the
context it has.

The hooks are written whether or not the hub MCP server is enabled. distributed-sbx has no setting
that turns them off; Claude Code's own `disableAllHooks` in the same file is kept and turns them
off. The node keeps every other hook and setting in the file. It replaces its own two hooks at each
write and recognises them by the start of their command, `: distributed-sbx-agent-instructions;`. A
hook deleted by hand is written again at the topic's next restart. A `~/.claude/settings.json` that
is a symbolic link is followed: the hooks are written into the file it points to. An empty or
malformed `settings.json` is handled as [Hub MCP server](mcp.md) describes. OpenCode receives no
instructions.

## Topics without a project

In **New topic**, choose **No project** and a sandbox-capable node. Setup commands and terminals
start in the guest user's home directory, without cloning a repository or reading a host checkout.

**Projects → No project** opens the hub-wide sandbox YAML editor. With no saved configuration,
topics use the default image, a closed network and no Docker. The editor refuses checkout-dependent
keys: `build`, `host.expose`, `env.files` and `secrets.sources`. Image references must be constants;
computed image expressions are not evaluated. It has no Dockerfile tab. Cloud integrations, custom
builds, project Docker caches and golden disks are not available.

**Allow** on a denied hostname saves it in this hub-wide configuration. Restart applies runtime
changes; image and harness changes require **Destroy & recreate**, as for project sandboxes.
Prepare, Restart, Destroy & recreate, Stop, Archive and Delete use the same lifecycle as project
sandboxes. Managed Docker volumes, when enabled, are retained across these operations except topic
deletion or explicitly confirmed Docker-data deletion.

## Project builder caches

Project builders use the instance folder, upstream project ID and repository name. The builder name
and its state directory use lowercase letters, digits, dots, underscores and dashes; other
characters become dashes. For example, GitHub project `acme/api` with upstream ID `101` uses builder
`distributed-github.com-101-api` and state directory `<node state
dir>/builder/projects/github.com-101-api`.

An accepted repository rename changes the name component and starts a new cache. The former builder
and cache remain until removed manually. Run cleanup as the node's user with the same Docker
context, host and TLS environment as the node service. Select the former builder's node-owned Buildx
registration; ordinary `docker buildx ls` reads a different store. For example, after renaming
`api`:

```fish
set builder_state /path/to/node-state/builder/projects/github.com-101-api
set cleanup_config (mktemp -d)
docker context export (docker context show) - | docker --config "$cleanup_config" context import distributed-build -
env BUILDX_CONFIG="$builder_state/buildx" docker --config "$cleanup_config" --context distributed-build buildx ls
env BUILDX_CONFIG="$builder_state/buildx" docker --config "$cleanup_config" --context distributed-build buildx rm --force distributed-github.com-101-api
```

Context export/import supplies the selected Docker endpoint and its TLS material to the
`distributed-build` context referenced by the registration. Keep the temporary Docker config
private. Remove the former project state directory and temporary Docker config only after builder
removal succeeds. If removal fails, keep the registration and correct the Docker connection before
retrying. Do not remove the current builder or its state.

## Sandbox logs

The sandbox runtime writes each sandbox's logs into a directory under `logs/` in the node's data
directory (see [Where sandbox data lives](#where-sandbox-data-lives)), named after the sandbox:
`distributed-topic-<topic>-g<generation>`. While logging is on, **Settings → Sandbox diagnostics**
lists that `logs/` directory per node. The runtime writes them whether logging is on or off; the
level only sets how much it writes.

| File                    | Contents                                          |
| ----------------------- | ------------------------------------------------- |
| `runtime.log`           | The sandbox runtime's diagnostics                 |
| `exec.log`              | Output of the commands run in the VM, JSON Lines  |
| `kernel.log`            | The guest kernel's console of the current boot    |
| `boot-error.json`       | Why the VM failed to start, when it failed early  |
| `log-dir.lock`          | Held by the runtime while the sandbox runs        |
| `runtime.log.1` to `.4` | Rotations of `runtime.log` at 10 MiB, `.1` newest |
| `exec.log.1` to `.4`    | Rotations of `exec.log` at 10 MiB, `.1` newest    |

When `.4` would be overwritten it is archived instead, and so is the previous boot's `kernel.log` at
each start. An archive is named `<file>.<UTC time>`, for example `runtime.log.20261018T143005Z`,
with `-<n>` after the time when two archives of one file share a second. The runtime compresses it
in the background to `<file>.<UTC time>.gz`, writing `<file>.<UTC time>.gz.partial` until it is
complete; a compression interrupted by a stop is finished when that sandbox starts again. Order
archives by modification time, the time of their last write.

The directory is kept when the sandbox is removed: by a restart or reset, a new generation, or the
topic's deletion. A sandbox created again under the same name continues in the same directory. The
node deletes every archive 24 hours after its last write. The live files and their rotations are
kept while the runtime holds the sandbox, running or stopped, and while files were added to or
removed from the directory within the last 24 hours; after that each is deleted 24 hours after its
last write, and the directory once it is empty. Nothing outside `logs/` is deleted. `msb logs
<sandbox>` and the runtime's SDK readers find the directory through the sandbox's `logs` link in the
runtime home, as long as the sandbox exists; they read the live files and rotations only. Log bytes
do not count toward the sandbox disk usage a node reports.

## Sandbox instrumentation

**Settings → Sandbox diagnostics → Instrumentation** has each node sample its sandboxes from the
host once per second. It is off unless you turn it on, and like logging it takes effect when each
sandbox next starts or resets. It applies to Linux nodes only: macOS has no `/proc` to read.

Each sandbox gets a directory under `instrumentation/` in the node's data directory (see
[Where sandbox data lives](#where-sandbox-data-lives)), listed beside the switch per node, named
after the sandbox: `distributed-topic-<topic>-g<generation>`. Records are appended to
`samples.jsonl`, one JSON object per line; at 10 MiB the file is rotated to `samples-<UTC
time>.jsonl.gz`. Every file is deleted 24 hours after its last write; `samples.jsonl` of a sandbox
that no longer runs is kept while files were added to or removed from its directory within the last
24 hours. The directory of a sandbox that no longer runs is deleted once it is empty and was
unchanged for 24 hours.

A record's `kind` is one of:

- `phase` — the preparation entered a phase: `phase` is the step the hub shows, `detail` the finer
  one (`cloning`, `setup 2/3: pnpm install`, `snapshotting the disk`). A per-phase summary is the
  samples between two phase records.
- `end` — the preparation or restart ended; `outcome` is `ready`, `failed` (also a restart that
  failed and kept the earlier VM), `cancelled`, `superseded` when a newer operation or a deletion
  replaced it, or the state the topic had already moved on to (`archived`, `stopping`). Sampling
  continues while the VM runs and stops when its process is gone, or when the node restarts: a VM
  that outlives a node restart is sampled again from its next start or reset.
- `sample` — one reading:
  - `msb` — the sandbox's `msb machine` process, `null` before it exists: `pid`, `cpuSeconds` (the
    whole process, exited threads included), `rssKb`, `io` (its `/proc/<pid>/io` counters) and
    `threads`, CPU seconds per thread name (`fc_vcpu 0`, `block worker`, `tokio-rt-worker`, …) with
    each name's `count` and, when delay accounting is on, `blkioSeconds`. `cpuSeconds`, `rssKb` and
    `io` are each `null` when unreadable. Thread sums cover live threads only, so a name's sums fall
    when one of its threads exits.
  - `delayacct` — whether the kernel accounted task delays: `kernel.task_delayacct` from Linux 5.14;
    before 5.14 on unless booted with `nodelayacct` (a kernel built without delay accounting then
    reports `blkioSeconds` of 0); never on a 5.14 or later kernel built without it. When it is off
    the kernel records no block I/O delay, and `blkioSeconds` is absent rather than zero. On a
    sandbox-capable node, `distributed-doctor fix` turns the sysctl on now and at every boot
    (`/etc/sysctl.d/60-distributed-delayacct.conf`).
  - `cgroup` — the node service's cgroup v2 counters: `cpu.stat`, `memory.current`, a `memory.stat`
    subset and `cpu`/`io`/`memory` pressure; `null` without the unified hierarchy.
  - `host` — `/proc/stat` CPU ticks including `iowait`, a `/proc/meminfo` subset in kB,
    `/proc/pressure`, and `disk`: the `/proc/diskstats` counters, flushes included, of the disk
    holding the runtime's home, or `null` when that home is on no block device.

Counters are cumulative, as the kernel reports them, except the per-thread-name sums above; a rate
is the difference between two samples over the difference of their `t`.

## Known domains

A denied destination whose hostname is in hubd's known-domain catalogue carries a label per group it
belongs to — `Go`, `Node`, `Certificates` — on the topic's denied destinations and on the project's.
Allowing it writes the catalogue's rule rather than the one name that was denied: a wildcard entry
such as `*.githubusercontent.com` becomes the suffix rule `.githubusercontent.com`, which covers
that domain and every name under it. A host listed only exactly is allowed exactly. **Allow N known
domains** on the topic writes the actionable, unsilenced known rules, and nothing else in the
catalogue. When a suffix rule would also cover a silenced destination, the batch narrows it to the
exact actionable host or omits it. Denials with only an IP address are never labelled.

The catalogue is static, in `hubd/knowndomains/catalog.json`, compiled from these published lists
and refreshed by hand:

- [GitHub Copilot coding agent allowlist](https://docs.github.com/en/copilot/reference/copilot-allowlist-reference)
- [GitHub Agentic Workflows ecosystem domains](https://github.com/github/gh-aw/blob/main/pkg/workflow/data/ecosystem_domains.json)
- [Claude Code on the web default allowed domains](https://code.claude.com/docs/en/cloud-environments#default-allowed-domains)
- [everruns system allowlist](https://docs.rs/crate/everruns-core/latest/source/src/system_allowlist.toml)

Wildcards on shared hosting and storage domains (`*.amazonaws.com`, `*.googleapis.com`,
`*.blob.core.windows.net` and the like) are left out: a suffix rule there would open every tenant on
the platform. Exact hosts under them, such as `storage.googleapis.com`, stay — and such a host is
still shared storage, so the label says which ecosystem asks for it, not that it is safe.

## Silencing denied destinations

**Silence** beside a denied destination adds a global rule in hubd. Requests remain blocked and
their history remains recorded, but matching destinations no longer contribute to the sidebar badge,
Network card attention, or batch Allow. They appear in the collapsed **Silenced destinations**
section instead. Silence does not cancel an already-saved allowance or its pending restart. The
destination-limit saturation warning remains visible because those packets have no identifiable
destination to match.

Rules use the same hostname and port syntax as `network.allow`: an exact hostname or leading-dot
suffix, with an optional port. An omitted port means **443**, not all ports. `.datadoghq.com:443`
covers that domain and its subdomains on TCP port 443; `sentry.io:443` does not silence
`sentry.io:8443`. IP-only or non-TCP denial evidence cannot supply a hostname silence rule.

A project can declare defaults in `.distributed/sandbox.yaml`:

```yaml
network:
  silence:
    - .datadoghq.com:443
    - sentry.io:443
```

The project page shows effective silence rules per topic read-only, alongside editable **Global
silence rules** that apply to all projects. Hubd combines each topic's checkout declaration with the
hub-owned project layer, then adds global rules. The node supplies the checkout file on request; it
does not maintain a separate silence snapshot. Set `network.silence: []` or remove that key from the
appropriate layer to clear its rules; a later layer cannot remove a rule still present in an earlier
one. Removing a global rule does not unsilence a destination covered by project config. Silence-only
edits do not require a sandbox restart; hubd refreshes its effective rules when it polls a topic. A
failed file read or invalid config is reported instead of silently treating it as an empty list.

For sandbox topics with no project, hubd reads `network.silence` from the hub-wide configuration
instead of checkout and project layers, then adds the same global rules.

## Project configuration

For prepared Nix/Devbox CI images, see
[Compose a prepared CI toolchain into a sandbox image](sandbox-ci-toolchains.md) for an optional
recipe with independently reusable toolchain layers.

On a project's page, **Configuration → Edit** opens a full-page editor for the hub-owned project
layer. Its permanent **sandbox.yaml** and **Dockerfile** tabs use the same editor as file tabs.
**Save** writes the YAML, Dockerfile text and **Use hub Dockerfile** selection together. Turning the
selection off retains the recipe for later editing. Leaving with unsaved changes offers save,
discard or continued editing; conflicting writes require a confirmed reload.

The checkout's `.distributed/sandbox.yaml` is read from the selected node when hubd needs to compose
a topic's configuration; it can include local or gitignored files. Either layer makes a project
eligible for new sandboxed topics. Hubd merges the repo layer first, then its project layer: objects
merge by key, scalar values in the hub layer win, and lists append without duplicates. `env.files`
and `integrations.secrets` replace entries with the same path or name. An added layer cannot remove
entries from the earlier layer. Saving is validated by hubd and conflicting edits must be resolved
before retrying.

To enable the hub Dockerfile, the hub YAML must explicitly declare `build.dockerfile`, and the
recipe must not be empty. `harnesses` is optional and names the agents the recipe installs. Each
document is limited to 64 KiB of UTF-8 text. For example:

```yaml
build:
  dockerfile: .distributed/Dockerfile
harnesses:
  - claude-code
  - opencode
```

The configured Dockerfile path may be different; the editor shows the actual path. An enabled hub
recipe replaces the local recipe at that logical path **inside the build context**, without creating
or overwriting a checkout file. The repository still supplies the filtered build context for `COPY`
and computed arguments. The selected recipe is included even if `.dockerignore` excludes its path;
forced secret/environment exclusions and invalid path collisions still fail the build. With the hub
recipe disabled, a declared build uses the configured local Dockerfile and fails if it is missing.
With both `image` and `build` declared, the existing image pull is tried first and the selected
recipe is used only for the build fallback.

**Restart** applies runtime settings while retaining the image, build declaration and harnesses of
the existing environment. Image, build or enabled-recipe edits remain **config changed** until
**Destroy & recreate** applies them; build-only changes do not prevent opening terminals in the
existing environment. Runtime changes apply at the next Restart.

Existing topics whose historical build declaration cannot be recovered show **Build history
unknown**. They remain usable, and Restart retains their image and execution profile without using a
newly enabled hub recipe. Their next successful preparation or Destroy & recreate establishes a
known build baseline. Nothing is recreated automatically; managed Docker volumes remain preserved
through Destroy & recreate.

**Allow** on a denied hostname saves it in the hub project layer, for that project's sandboxed
topics on every node. Existing running VMs keep their applied network policy until Restart. Changes
to effective configuration can mark a sandboxed topic **config changed**. Moving an allowance into
the repository does not clear the hub layer automatically; edit or delete that layer yourself when
appropriate. An unreachable node prevents a fresh checkout read; an absent checkout file and a
failed read have distinct outcomes.

## Relay limitations

The hub's configured relay can open a sandboxed topic port in a browser. This is separate from
`relay.leases` in the sandbox configuration: declared URLs work inside the guest, but hubd does not
route those names for external browsers.

Only a real TCP listener in the guest's root network namespace is eligible, at loopback or another
local address. Ports bound only inside a Docker container are not eligible. Docker publication is
eligible only when it creates a real listener in the guest root namespace; NAT-only publication is
not inferred or remapped.

Relay uses the runtime's agent protocol, its bulk TCP path and its root filesystem API. The node
rejects a runtime built at a different commit from its packaged one; a running guest uses the agent
it booted with until the topic restarts. Relay adds no host network permission, ingress rule or
startup port mapping.

Relay links keep working after a VM stop or restart that keeps the disk. Existing connections end;
requests while the VM is down return HTTP 503. Destroy & recreate ends the topic's relay links.

Each direction has an 8 MiB credit window and records of up to 256 KiB. Unix socket-pair buffers
between the node and the runtime hold bytes on top of the window. A stalled destination stops the
sender once the window is spent; credit returns only as the reader takes bytes, independent of the
agent's control traffic.

Closing a relay connection delivers what was written, then waits for the guest to confirm the socket
release; archive, reset and delete reset the connection instead. Each close phase gives up after 2
seconds without progress, and the release is then **unknown**: no partition-safe guarantee is
possible. The manager logs that outcome with the topic and generation and continues successful VM
lifecycle work. An expired read deadline does not close the connection.

## Node restarts and reboots

When the node's service stops — `systemctl stop` or `restart`, a package upgrade, a reboot — the
node stops every running sandbox before it exits: open terminals and SSH connections end, the guest
shuts down and writes its disk, the disk is kept as the topic's snapshot, and the topic shows
**Stopped** in the hub. **Start** boots it again with its disk. On Linux the node allows 60 seconds
for all VMs together; the system and user units give it 120 seconds before systemd kills what is
left. On macOS the node allows 8 seconds, and the Homebrew service gives it 30 seconds before
launchd kills what is left.

A VM the node could not stop in time, or every VM when the node crashes, is killed or the machine
loses power, is found stopped at the next start. Such a topic also shows **Stopped** and boots its
disk on **Start**; writes the guest had not flushed are lost. A VM left by a deletion or a Destroy &
recreate that the node did not finish is not offered back.

## Where sandbox data lives

A node keeps everything its sandboxed topics hold — VMs, snapshots, images, the runtime's database
and managed Docker volumes — under its data directory, in `runtime/`, and their runtime logs beside
it, in `logs/`. The default is `~/.distributed/data` for the user the node runs as
(`/var/lib/distributed/.distributed/data` for the system unit). To keep sandboxes elsewhere, for
example on another drive, name an existing directory in the node's environment file, then restart
the node:

```sh
DISTRIBUTED_DATA_DIR=/mnt/sandboxes/distributed
```

`distributed-node setup --data-dir` writes the same line. The path must be absolute and the
directory must exist; the node creates its subdirectories, including `runtime/`, `logs/` (see
[Sandbox logs](#sandbox-logs)), `instrumentation/` (see
[Sandbox instrumentation](#sandbox-instrumentation)). It does not start when the configured
directory is missing, naming it. Only the default directory is created when it is not there. The
system unit writes only under `/var/lib/distributed`; a data directory elsewhere needs
`ReadWritePaths=` naming it in a drop-in (`sudo systemctl edit distributed-node`). It cannot use one
under `/home`, `/root` or `/run/user`, which the unit hides (`ProtectHome=true`) whatever
`ReadWritePaths=` says.

Temporary files in a topic use its guest's `/tmp`.

The runtime keeps Unix sockets under the data directory, and their paths must fit the operating
system's limit (108 bytes on Linux, 104 on macOS). That allows a data directory of at most 47 bytes
on Linux and 43 on macOS; a sandbox-capable node with a longer one does not start, and says so.

The node sets the runtime's `MSB_HOME` to `<data directory>/runtime` for itself, the runtime and the
terminal wrapper it starts, and ignores an `MSB_HOME` it inherits. `distributed-node reset` sweeps
the same data directory the node serves with: `--data-dir`, then `DISTRIBUTED_DATA_DIR` in your
shell for the user unit, then the node's `node.env`, then the default (`--service` picks the unit
when both run). A stock `msb` install run outside the node keeps using `~/.microsandbox`.
`distributed-doctor check` reports a data directory that is missing, too long or not writable, and
an `MSB_HOME` in the node's configuration. A configured directory that is missing stops the node.

## What is supported

Nodes run on Linux with KVM (amd64 and arm64) and on Apple Silicon Macs.
