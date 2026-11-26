# Testing

## CI

CI is one workflow, `.github/workflows/ci.yml`: a single `ubuntu-latest` job on pull requests, with
no self-hosted runner, no secrets, no schedule and no VM boot. A new push cancels the run for the
previous push. Pull requests that change only `docs/adr/`, `docs/idl/` or `.agents/` do not run it.
Releases are built by `.github/workflows/release.yml` on manual dispatch
([`docs/releasing.md`](../docs/releasing.md)); it does not run `make ci` and boots no VM. The CI
job:

- requires an added, valid change file directly in `.changeset/` and a newest `CHANGELOG.md` heading
  of the form `## X.Y.Z (YYYY-MM-DD)`;
- checks `.config/wt.toml` and `.config/worktree-setup.sh` parse;
- installs the devbox toolchain, then runs `make setup` and `make ci` (`lint`, `test`, `build`)
  through `devbox run`, and fails when they leave the checkout dirty;
- caches the Nix store, Go's build and module caches, the pnpm store and Electron's download. It
  sets `GO_TEST_FLAGS=-count=1` so a restored build cache never turns into cached test passes.

`make test` runs the Go and TypeScript unit tests, the sandbox-tagged tests that boot nothing (`vm`
minus `SANDBOX_BOOT_TESTS`, and `SANDBOX_NODE_UNIT_TESTS`), the `web/e2e/` daemon suites, the
`e2e-vm/` helper tests, the browser unit fixtures and the packaging script tests. It differs by
platform: on Linux it also runs `btrfs-profile-test`, which formats and checks a btrfs image file
with the pinned devbox tools, unprivileged, and Go builds the `_linux` test files (PTY identity,
process stats, relay, cgroup fixtures and several `e2e/` suites) instead of the `_darwin` ones. A
`make ci` on macOS does not exercise them; CI does.

On macOS, run CI's checks with `packaging/ci-local.sh [target ...]` (default `ci`): it copies the
worktree into an `ubuntu:24.04` container limited to 2 CPU and 7 GB and runs `make setup`, the
target and the clean-checkout check there, with the Nix store, Go and pnpm caches in named volumes.

## Local-only suites

CI runs no suite outside `make ci`. These targets run only by hand, on a machine that has what the
column names. Each fails rather than skips when a prerequisite is missing.

| Target                                                                 | Needs                                                                                     | Proves                                                                                                                                                                                                                            |
| ---------------------------------------------------------------------- | ----------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `make e2e-browser`                                                     | Chromium from devbox                                                                      | Shipped bundle against real daemons over https, one fleet per worker. `BROWSER_ARGS='--workers=1 x.spec.ts'`.                                                                                                                     |
| `make relay-fixture-test`, `relay-browser-test`, `relay-electron-test` | Linux, Chromium, Firefox                                                                  | Relay init rollback (fixture, a prerequisite of the browser probe), and Secure-cookie delivery over HTTP and HTTPS with a temporary CA. No daemons, no tunnel.                                                                    |
| `make app` (packaged, xvfb), `make app-window-test` (unpackaged)       | Linux with xvfb, or a logged-in macOS session                                             | A real Electron process: sandboxed renderer, preload bridge, cookie survives restart, single instance. macOS checks the bundle without launching.                                                                                 |
| `make cgroup-test`                                                     | Linux cgroup v2 CPU delegation, systemd user manager                                      | `cgrouptree`: daemon/workloads weights, clone-time PTY placement, topic terminals, VM manager boot/reattach adoption with real processes; no VM boot.                                                                             |
| `make e2e-checkout`                                                    | `gh` logged in                                                                            | A real `gh` clone of a real repository.                                                                                                                                                                                           |
| `make fleet-openssh-proof`                                             | Linux, stock OpenSSH and Dropbear                                                         | Fleet authentication, transfers and refusal.                                                                                                                                                                                      |
| `make deb`, `tarball`, `brew` (`PACKAGING_REHEARSAL=1` on Linux)       | devbox                                                                                    | The packaging configuration still builds every package and formula.                                                                                                                                                               |
| `make image`, `make doctor-docker`                                     | Docker                                                                                    | The hubd container image builds; the doctor recreates a labelled container.                                                                                                                                                       |
| `make sandbox-smoke`                                                   | hypervisor, Docker, outside devbox, `make plugins` first                                  | One topic, one boot, every guest-facing path in order (`daemon/sandbox/smoke`), ending with the built binary's `reset` sweeping it.                                                                                               |
| `make sandbox-docker`                                                  | hypervisor, Docker, outside devbox, `make plugins` first                                  | Managed Docker's lifecycle and registry pull in the managed image, and a host-built project image outliving its topic (`SANDBOX_BOOT_TESTS`).                                                                                     |
| `make e2e-sandbox-package`                                             | a disposable Linux amd64 machine, `DISTRIBUTED_NODE_DEB`, a GitHub token, a ghcr.io token | The Linux amd64 node .deb installed through apt and run as the operator's user unit sandboxes a topic. A topic terminal echoes input and runs a command in the guest's clone of the project; a network denial appears in the hub. |
| `make sandbox-ssh-production`                                          | hypervisor, default-image archive, `DISTRIBUTED_DEMO_PAT`                                 | Production SSH preparation and lifecycle through a real node and hub.                                                                                                                                                             |
| `make e2e-vm-update`                                                   | a disposable machine with systemd                                                         | The packaged doctor moves the machine one release forward through apt; node returns at the new version. The only proof of a real update.                                                                                          |
| `make e2e-vm-install`                                                  | a disposable machine with systemd                                                         | The packaged doctor's `install` wizard, answered through a terminal, installs the hub and a node and enrols one with the other; the doctor's check finds them healthy. The only proof of a real install.                          |

Also local-only: the macOS targets (`relay-policy-test`, `macos-process-test`,
`macos-golden-clone-test`, `claude-keychain-test`, `darwin-hubd`), the native OpenCode proof
(`opencode-v2-proof`) and the remaining sandbox targets (`sandbox-golden-reflink`, `sandbox-build`,
`sandbox-import`, `sandbox-fleet-ssh-production`, `sandbox-image-check`, `sandbox-image-proof`). The
sections below describe them.

## Suites without a live topic

Every topic boots in a sandbox VM, which CI cannot do, so no automated suite starts a topic or
terminal on a fixture node that does not boot a VM
([IDL 0105](../docs/idl/0105-run-ci-on-github-hosted-runners-without-live-topic-or-sandbox-vm-suites.md)).
Terminals, files, Fleet, relay and lifecycle in the app are checked by hand on a real machine.

| Suite                                                                     | Runs                                      | Covers                                                                                                                          |
| ------------------------------------------------------------------------- | ----------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `web/e2e/`                                                                | CI (`make test`)                          | Enrolment, two nodes, and the node API through the hub without a topic: inventory, sandbox probes, refusal and login.           |
| `e2e/` (Go, untagged)                                                     | CI (`make test`; `_linux` files on Linux) | MCP catalog names, plain HTTP through the tunnel, daemon environment isolation, media links, file details and ranges.           |
| `web/e2e-browser/`                                                        | Local, `make e2e-browser`                 | Specs that need no topic: login, setup, settings, accounts, projects, nodes, hub configuration, dialogs and the New topic form. |
| `web/e2e-vm/`                                                             | Local, on a disposable machine            | Package install and update through the doctor, and `e2e-sandbox-package`, which sandboxes a topic in a real VM.                 |
| `e2e/fleet`, `e2e/ssh`, `daemon/sandbox`, `daemon/node/e2e` (`sandboxvm`) | Local, on a machine that boots VMs        | Sandbox topics in real VMs: `sandbox-smoke`, `sandbox-docker`, `sandbox-ssh-production`, `sandbox-fleet-ssh-production`.        |

No automated suite covers what needs a live topic: terminals, files and the file view, topic rows
and the topic dashboard, the relay, Vault Terraform generation, project moves and GitLab checkout.

## Running

- Development and test nodes must never use the operator's harness configuration or stores. Set a
  private `HOME`, `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME` and `XDG_CACHE_HOME`, and
  name the checkout's bundles with `DISTRIBUTED_SHARE_DIR`. Remove or replace inherited native
  overrides such as `OPENCODE_CONFIG_DIR` and `OPENCODE_DB`. Isolate subprocess launchers
  themselves; changing `HOME` alone does not override XDG paths or native service environment
  settings. Verify isolation before starting a branch-built node or running a suite that starts one.
- Tests never read the operator's Claude login. `oauthgrant.NewStore` takes the Keychain as an
  argument: tests pass `nil` (the host file source) or a temporary Keychain. Inside a test binary
  `claudecredentials` refuses the default Keychain search list with `ErrDefaultKeychainInTest`; only
  the `claude_native_refresh_proof` build is exempt.
- Set `SANDBOX_VM_TEST_TMPDIR` to a disk-backed temporary directory when `/tmp` lacks space for
  sandbox VM storage-admission fixtures. It applies only to that tagged package in `make test` and
  `make ci`; ordinary tests retain their normal socket paths. Use a canonical directory, not a
  symlink alias.
- Iterate: `go test -race ./hubd/store -run TestName`, `cd web && pnpm exec vitest run
  src/foo.test.ts`. Check: `make ci`.
- 19:00–07:00 `make test` caps itself to two cores. `MODE=performance` lifts it, `CORES=n` sets it.
  Investigate failures that depend on the nightly cap with `MODE=performance` to check for race-test
  resource starvation. `e2e-browser` and the VM suites are never capped.
- In CI the Go tests use every processor of the runner, at most eight, and vitest all its workers.
  `make ci` on a developer machine uses the same concurrency at all times: Go tests at half the
  machine's processor count, at most eight, and vitest on half its workers (see the Makefile for
  why). Only `GO_CORES=n` changes the Go cap. The shared race flags leave translated upstream
  `modernc.org` packages, including `sqlite/lib` and libc, uninstrumented. A later exact-package
  override instruments the top-level `modernc.org/sqlite` driver so its shared generic
  synchronization code retains atomic race hooks. Checkptr stays disabled throughout `modernc.org`;
  our code and `database/sql` remain instrumented. The race-flags guard checks a deliberate race and
  race-free concurrent JSON/reflect cache initialization with the real pinned SQLite driver linked
  in. A hand-run `go test -race` of a store-heavy package is slower. See
  [IDL 0074](../docs/idl/0074-instrument-the-sqlite-driver-to-preserve-shared-atomic-race-hooks.md).
  GitHub CI sets `RACE=0` and runs the Go tests without the race detector
  ([IDL 0105](../docs/idl/0105-run-ci-on-github-hosted-runners-without-live-topic-or-sandbox-vm-suites.md));
  `packaging/ci-local.sh` does the same. Run `make test` locally for race coverage. The shared Go
  test command allows 20 minutes per package, including all its tests and setup.
- Secrets: `set -a; . ./.env.secrets; set +a; make e2e-sandbox-package`. A suite that needs a key
  stops with a sentence naming it; it never skips.
- `e2e-sandbox-package`, `e2e-vm-update` and `e2e-vm-install` install packages and a user unit on
  the machine they run on, and refuse one that already has a node. Run them only on a disposable
  machine; they do not restore it.
- A suite CI does not run is listed under Local-only suites.
- `make cgroup-test` precompiles its race-enabled test binaries outside systemd scopes, then runs
  each package in its own delegated user scope. The Go driver must not remain in the scope root:
  enabling the CPU controller requires that root to contain no processes after the test moves to the
  daemon leaf. Separate scopes also isolate the VM manager's filesystem-error test. Binaries run
  from their package directories. The filters select cgroup tests only; the VM manager uses
  `TestManagerAdoptsMachine` with `sandboxvm cgrouptree microsandbox_ffi_path`, without booting a
  VM. It needs a real user manager with delegation and fails rather than skips without one.
- `make claude-native-cli-proof` is the separately opted-in installed-Claude proof, run only by
  hand. It requires installed Claude 2.1.319 at `DISTRIBUTED_CLAUDE_NATIVE_CLI` and
  `DISTRIBUTED_CLAUDE_NATIVE_CLI_PROOF=1`. It creates one random, metadata-checked synthetic profile
  item in an unlocked login Keychain, exercises the real CLI's offline read/update commands, then
  deletes only that item and its temporary configuration. It never changes the Keychain search list,
  reads an existing credential, installs a CLI or refreshes a provider token. `make
  claude-keychain-test` uses temporary Keychains, not the login Keychain.
- `make claude-keychain-test` covers shared credentials, broker, node commands and doctor against
  temporary Keychains. It also compiles the separately gated foreground authorization proof. Tagged
  proof-support regressions run with synthetic ACL metadata, temporary Keychains and loopback HTTP;
  their test filter never runs the real-provider proof. Run `make claude-keychain-authorize-proof`
  only from a logged-in desktop terminal: it initializes one owned temporary Keychain, verifies
  subsequent shared-tool access and removes it. Execution is manual because genuine terminal consent
  and macOS dialogs must not be simulated by unattended CI. This exercises the test executable's
  command path, not the running daemon's account and security session. If interrupted, inspect only
  the exact owned path recorded by the proof; interruption is not rollback. This manual proof has no
  test deadline while waiting for macOS consent. The temporary `authorization` Keychain password is
  `distributed-diagnostic-fixture`, not the login password.
- `make claude-native-refresh-proof` is an operator-run real-provider proof, not a background test.
  `make claude-keychain-test` compiles its tagged executable without running it. Execution requires
  a genuine desktop terminal and explicit `DISTRIBUTED_CLAUDE_PROVIDER_PROOF` consent, the
  authorized macOS account in `DISTRIBUTED_CLAUDE_PROVIDER_USER` and the source-reviewed installed
  CLI path in `DISTRIBUTED_CLAUDE_PROVIDER_CLI`. The executable must match the tagged proof's
  SHA-256 pin for the published Darwin arm64 Claude 2.1.319 binary. It rotates the selected
  account's actual grant through host Claude and the broker and makes two bounded model requests. It
  preserves the existing native item and leaves current tokens in place; cleanup never restores old
  tokens or deletes that item. An interrupted exchange has unknown completion and must not be
  retried as a rollback. This proof is separate from isolated-Keychain tests and requires explicit
  acceptance of credential-argument exposure and dialog behavior in the shared tool and installed
  CLI.
- `make opencode-v2-proof` installs the checksum-pinned standalone V2 CLI under `bin/opencode` and
  runs the native store location, store creation and guest credential checks in temporary homes,
  including the guest login plugin's brokered Anthropic login against a loopback token endpoint. It
  never uses the operator's credentials or store.

## Go database fixtures

- Store fixtures copy a closed database migrated once per test binary and open it with the real
  `store.Open`: `freshDatabase` inside `hubd/store`, `storetest.Database` everywhere else (`Open`
  for a store, `Raw` for SQL assertions, `Hubd` for a hubd process; TypeScript launchers use
  `createHubDatabase`). Each test owns its database, connections, clock and rows. Fresh-open tests
  use `Open`/`openAt` on a new path. `TestTestsNameNoHubDatabaseFile` fails when other test code
  names `hub.db` or opens a hub database's SQLite file.
- API fixtures share one production-cost password hash and create independent operator sessions.
  Login tests call the real password endpoint; ordinary requests pass the real auth middleware.

## Browser specs

- `make browser-fixture-test` runs the native-page, tooltip and PDF preview browser unit fixtures
  from a private temporary working directory outside the checkout, which is also its `TMPDIR`. Vite
  serves the actual web source. Renderer cores, other cwd output and each fixture's Vite cache
  remain in the printed directory; the entrypoint does not delete them. Use a disk-backed `TMPDIR`
  (default `/var/tmp`) and `BROWSER_FIXTURE_ARGS` for Vitest filters. `make test` runs these files
  there once and excludes the same list from its other web invocation, with the same worker cap in
  both.

- Import `browserTest` from `e2e-browser/test.ts`. A spec starts no topic: the fixture node boots no
  VM, and a sandbox screen is scripted through routed hub answers (`lifecycle.ts`).
- A ranking, default or fixture change needs the whole `make e2e-browser` before push.

## Sandbox suites

- `make macos-golden-clone-test` runs `TestCloneExt4` on a Mac with Homebrew's e2fsprogs formula
  installed. It requires filesystem cloning instead of skipping unsupported filesystems, covers
  unlinked sources and verifies ext4 growth and source preservation. It boots no VM and does not
  supply Darwin golden-builder runtime evidence.
- Build tags keep the microsandbox SDK out of every other build. `make lint` vets every tag
  combination in `SANDBOX_TAGS` (`make vet-tags`) without linking the runtime.
- Every suite that mounts a guest image mounts this tree's: the targets export
  `DISTRIBUTED_GUEST_IMAGE` and each booting test calls `sandboxtest.Require`, which refuses
  anything else and fails, never skips, without a runtime. Running a package by hand means setting
  it too. The runtime comes from `DISTRIBUTED_SANDBOX_RUNTIME`, or the tree `make runtime` fetches
  from the fork's release.
- The sandbox targets run outside devbox and build no JavaScript: `devbox run -- make plugins`
  first, or the target stops. They keep the runtime's state under the data root `SANDBOX_DATA_DIR`,
  apart from a real node's, because the smoke's reset sweeps every sandbox under the node's
  prefixes. `sandboxtest` sets `MSB_HOME` from `DISTRIBUTED_DATA_DIR` the way the node does. Running
  the smoke by hand means setting `DISTRIBUTED_DATA_DIR` to a directory of its own; unset or the
  default `~/.distributed/data`, the smoke fails before it boots.
- Smoke steps are ordered subtests using a single VM boot. The fork release tests runtime-specific
  behavior: raw exec, TLS interception, OAuth wire substitution and stop routing.
- `sandbox-docker` also runs `TestProjectImagePreparationBootsExportedDigest` through the production
  node lifecycle, isolated Docker builder, runtime importer/index and VM manager. It requires
  `DISTRIBUTED_GHCR_USER_NAME` and `DISTRIBUTED_GHCR_PAT` (a GitHub account and a token with
  `read:packages` for `ghcr.io/svenandbits/distributed-sandbox`). Its registry-pinned published
  sandbox base is resolved inside its owned builder before the probe/export barrier; the guest
  mounts this tree's layer. It verifies exported B's canonical claim and guest payload after probing
  A, then an unchanged preparation without archive transfers. The fixture owns its builder, runtime
  home, Git origin and topics; it never prunes shared caches. Project-image proofs run in fresh
  child processes: the native SDK captures its backend/home on first use, so changing `MSB_HOME`
  after another test used the SDK cannot isolate CLI imports from SDK inspection.
  `TestProjectImageImportAndInspectionUseTheSameRuntimeHome` verifies their shared root with a real
  scratch-image export/import after initializing the parent's native backend.
- `sandbox-smoke` builds `packaging/smoke-image` with Docker and loads that archive into its private
  runtime home. The fixture has the real distro trust updater and OpenSSL used by the relay checks.
- `sandbox-smoke` also covers project and projectless sandbox topics in their own processes. The
  projectless proof checks guest-home startup, helper installation, MCP permissions, Restart with
  changed configuration and deletion through durable node cleanup.
- CI boots no sandbox VM. Linux amd64 and Apple Silicon macOS have booted sandbox VMs; Linux arm64
  sandbox builds are statically verified but have no recorded VM boot.
- Diagnose with the `msb` CLI against a live guest.
- `sandbox-docker` includes the real golden-cache worker, public image pull, topic seed,
  oversized-cache fallback and deletion proof. It logs the disk filesystem's native clone mode.
  `make sandbox-golden-reflink` runs that proof on a private 24 GiB sparse btrfs loopback filesystem
  and requires native reflinks. It needs passwordless sudo (or root), a btrfs-capable kernel and
  pinned `mkfs.btrfs`; set `MKFS_BTRFS` to the devbox executable without adding the rest of devbox
  to the native build environment. The fixture is unmounted before its backing file is deleted; a
  busy mount fails cleanup and retains the fixture.

- Prefer tests using the packaged installation. Compare test fixtures with release behavior,
  including user identity, packaging, image, installation source and address family.
