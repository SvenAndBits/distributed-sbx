# Keyless guest SSH agent transport

`distributed-ssh-agent --runtime-dir DIR` runs as the resolved image user. Its parent directory must
already exist; `DIR` is owned by that user with mode 0700. The stable socket is `DIR/agent.sock`
(0600). The helper keeps no private keys.

## Wire and ownership

- stdout announces exactly `distributed-ssh-agent-v1 PORT\n`, at most 64 bytes. stderr contains a
  fixed diagnostic. stdin is unused.
- The ephemeral TCP listener binds guest `127.0.0.1` and accepts one connection. The node reaches it
  through runtime generation-7 `core.tcp`, never host TCP.
- The helper sends a length-framed `distributed-ssh-broker-v1` greeting. The node acknowledges the
  applied binding before replying `applied`. Only then does the helper create its Unix socket and
  reply `ready`. An announcement is not readiness.
- Subsequent frames are ordinary SSH agent frames. Only identities and signing requests are
  accepted. Mutations/extensions and RSA/SHA-1 are rejected. RSA SHA-2 flags and SSH signature
  encoding pass through intact.
- Frames are at most 256 KiB, with length checked before allocation. Eight local clients are
  admitted; excess connections are closed before spawning a worker. Each client retains at most one
  request/response, with one serialized broker exchange and a one-response receive channel. No
  unbounded application queue exists.
- Startup takes at most five seconds. Client framing, queue wait, broker exchange, and a partially
  received broker frame each have ten-second limits. An idle broker stays connected. A signer error
  becomes agent failure; ambiguous transport failure retires the bridge, with no retry or replay of
  a sign request.

The `agent.lock` flock remains held until clients and listeners have closed and socket cleanup
completes. Its file is never unlinked. A live predecessor is refused. After acquiring the lock, only
an owned stale socket may be removed. Final cleanup checks file identity before unlinking; it cannot
remove a replacement socket.

## Node adapter

`vm.Manager.StartSSHAgent(ctx, topic, generation, SSHAgentConfig)` returns only after socket
readiness. It retains both the non-TTY exec handle and runtime TCP stream. The configuration
supplies the resolved user/runtime directory, `Apply` (receives the guest boot ID), `Validate`, and
the raw `Handle` callback.

`Validate` must check the node-owned operation, access epoch and application state. The adapter
independently fences the exact attached VM handle and boot ID before requests and responses.
`Handle` must honor its context and perform authoritative signer authorization. None of those
identities comes from an agent frame.

`Apply` and `Validate` execute under the topic lifecycle lock and must not re-enter manager
lifecycle methods. Start the bridge after the manager's boot call returns.

The bridge's `Done`/`Wait` report service termination. `Close` reports cleanup, including
`RemoteCleanupUnknown` when helper exit cannot be observed. TCP close acknowledgment is not
process-exit proof. Close attempts EOF, then bounded TERM/KILL escalation through the retained
handle. Observation has its own cancellable lifetime: after escalation the node cancels and joins
`Recv`, then releases the local exec handle. That release is not a guest exit; unknown remote
cleanup remains in lifecycle accounting. Lifecycle orchestration must retain this bridge and collect
its `Close` result before retiring its resource accounting. The existing manager relay lease
immediately closes its TCP stream on VM retirement.

On node-process crash, TCP EOF can race runtime exec termination. The helper exits; its socket can
remain. The next launch acquires the singleton and removes that stale socket. No PID read from a
guest file is used to kill a predecessor.

Managed Git uses the image user's `$XDG_CONFIG_HOME/distributed/gitconfig` as its global entrypoint
(XDG defaults to `~/.config`). Its directory and file belong to that user, so ordinary `git config
--global` writes work. First provisioning includes the image's XDG Git config, then `~/.gitconfig`,
then `/etc/distributed-ssh/gitconfig`. Subsequent provisioning retains user writes and source
includes, using Git's config editor to place the managed include exactly once, last, under an
exclusive Git-compatible lock and atomic replacement. A conflicting writer's lock is preserved and
provisioning fails.

The root-owned `/etc/distributed-ssh/git-global-path` publishes the selected entrypoint only after
installation succeeds. Image XDG configuration is captured without project environment overrides;
repository and command-line Git settings remain later scopes. Managed SSH disables inherited
KnownHostsCommand, DNS host-key trust and localhost host-authentication bypasses.

SSH reconciliation waits on cancellation-aware operation locks and requires a successful local
lifecycle result matching the applied operation. A ready disk mark cannot revive failed or
interrupted preparation. Shutdown cancels preparation before joining reconciliation, and joins
node/helper cleanup before VM detach.

The host PTY wrapper receives the executor's captured runtime directory, effective FFI/MSB/kernel
paths and resolved runtime home as explicit `--runtime-*` options. It applies them before checking
the pinned commit and opening the VM, so custom runtime locations and the node's runtime home
survive harness environment filtering. These options are separate from guest `--env` declarations
and apply to operator terminals.

## Proofs

`TestHelperRealProcess` builds this checkout's executable and exercises real local sockets and
host-only fixture keys. `TestHelperOpenSSH` additionally requires pinned devbox OpenSSH and runs
real authentication, SSHSIG verification and Git commits.

The smoke's `ssh-config` step (`make sandbox-smoke`, daemon/sandbox/smoke) provisions a snapshot
into a real VM booted from `alpine/git:2.54.0` (Git 2.54.0, OpenSSH 10.3p1) with this checkout's
layer, starts the bridge over the shipping `distributed-ssh-agent`, and has the guest's own OpenSSH
resolve the managed identity and agent and its Git sign and verify a commit through the bridge,
which a closed bridge then refuses. The production integration fixture (`make
sandbox-ssh-production`) uses the parent-built default image. What the runtime's TCP stream does
under the bridge — windows, stalls, EOF and owner kills — is the fork release's to prove.

## Production integration schedule

`e2e/ssh` adds the provider-free Terraform/private-SSH-repository process test to ordinary `make ci`
coverage. The `sandboxssh` VM suite uses a real node daemon, authenticated hub import/control
routes, and a parent-built production default-image archive in an isolated runtime home. See
[`e2e/ssh/README.md`](../../e2e/ssh/README.md) for exact prerequisites, including the
project-provided static Terraform binary, and for the CI entrypoints and custody coverage limits.
