# SSH production proofs

CI runs the credential-free process suite through `make ci`. The production VM suite, `make
sandbox-ssh-production`, runs only by hand on a machine that can boot a sandbox.

## Credential-free process proof

`TestTerraformPrivateModuleThroughHubBackedAgent` is in the ordinary `go test ./...` schedule
through `make ci`. It requires the repository's pinned OpenSSH and Terraform tools (OpenSSH 10.4p1
and Terraform 1.17.1), Git, and Go.

The test imports an ephemeral key through the real authenticated hub API, enrolls through the real
reverse tunnel, starts this checkout's keyless helper, and uses the production node agent-wire
converter and hub signer. A real SSH server admits only the imported public identity and runs real
`git upload-pack`. Terraform must retrieve its private module over SSH. There are no Terraform
providers; the CLI configuration supplies an empty filesystem mirror and no direct installation
path.

The selected authentication identity is exercised with additional available agent identities.
Negative controls use an absent agent, wrong known_hosts, and removal through the hub API. Removal
is also tested on the same already-open Unix agent connection. This proves the process transport and
signer; it does not claim a host process is a VM or bypass the production rule that managed SSH is
sandbox-only.

Negative controls require specific SSH host-verification or public-key authentication diagnostics
and server-side evidence of a connection without an authenticated upload-pack. Restored trust must
successfully fetch again.

## Production VM lifecycle proof

`TestSSHProductionPreparationAndLifecycle` uses tags `sandboxvm sandboxssh microsandbox_ffi_path`.
`make sandbox-ssh-production` schedules it as a dedicated native hardware step with the guest-image
and plugin prerequisites. The tag combination is also included in tagged vet coverage.

Required inputs:

- `DISTRIBUTED_GUEST_IMAGE`: the complete support layer built inside this checkout, containing the
  real node, harness glue, vault CLI, and SSH helper.
- `DISTRIBUTED_SHARE_DIR`: Make's absolute plugin output directory inside this checkout.
  `opencode-login/index.js`, `opencode-login/package.json` and
  `opencode-login/THIRD_PARTY_NOTICES.txt` must be regular, readable, nonempty files whose resolved
  paths remain inside the checkout, matching the `plugins-present` prerequisite. Build them with
  `devbox run -- make plugins` before the native job.
- `DISTRIBUTED_TEST_SANDBOX_ARCHIVE`: a Docker-save or OCI archive built from this branch's
  **production default image recipe**. It is not a small helper fixture image. The test imports it
  into a fresh runtime home under a private `DISTRIBUTED_DATA_DIR` and checks the shipped non-root
  userland and support-layer executables.
- The pinned runtime, as required by the existing sandbox targets.
- `DISTRIBUTED_DEMO_PAT` and `DISTRIBUTED_DEMO_REPO`: the existing restricted private-repository
  clone credentials. No persistent SSH key or GitHub key registration is needed for this lifecycle
  test.
- `terraform` on the native job's `PATH`: the pinned Linux Terraform 1.17.1 binary for the VM
  architecture. The test inspects its ELF headers before copying: no runtime interpreter,
  shared-library dependency, RPATH or RUNPATH is allowed. A wrapper, host-platform binary or
  dynamically linked Nix executable fails this prerequisite. CI must stage the pinned static Linux
  binary if its ordinary tool entry does not meet that contract; there is no download or host-only
  fallback.

The real node and its adjacent host helper binaries are built natively from this checkout into a
fresh directory when CI executes the test, matching production's layout. The child inherits the
validated share directory, guest image, runtime paths and isolated `DISTRIBUTED_DATA_DIR`; test
credentials are stripped and enrollment is supplied explicitly. The hub's operator API accepts
preparation and delivers it through the real enrollment/tunnel/lifecycle path. Setup commits must
already be SSH-signed before any terminal opens. The fixture's explicit image declaration names no
harness: the default image installs none, and the terminal's `claude` is a test program on the
project's `PATH`. Initial clone, subsequent host fetch, and guest GitHub access retain the
HTTPS/PAT/granted-placeholder paths.

Terraform runs **inside the production VM during project setup**. The test copies the statically
checked tool into the host checkout and supplies it through the real project's `host.expose`
read-only mount; it does not alter the production default image or the `/opt/distributed` support
layer. The guest must run version 1.17.1 on its Linux architecture without `/nix/store`, retrieve
the exact private module contents, and match the staged tool's SHA-256. Mount information must show
the tool directory read-only.

The existing real SSH/Git fixture serves IPv4 loopback on one port. Both guest families use the
runtime's explicit IPv4 host-alias mapping. Its `host.microsandbox.internal:PORT` destination is
explicitly listed in the project network policy, and its public host key enters the captured hub
settings. SSH authentication uses the production helper socket and hub-held key, with no new
credential bridge. The module is pinned to an exact fixture commit. An empty read-only provider
mirror excludes provider downloads. Fresh guest data directories are used to fetch again after VM
restart and to require failure after removal of the module's authentication key, so cached modules
cannot conceal revoked access.

The Git source uses `github.com` so the production authentication pin is selected; the fixture SSH
command changes only HostName routing and disables interactive authentication. It supplies no
IdentityFile, IdentitiesOnly or agent override. Multiple decoy identities are available, and
effective configuration plus server observations must show that only the production-selected
identity was offered. Tool/version, temporary-directory and copy prerequisites succeed separately
before an expected failure is attempted. An inherited-trust case first demonstrates a hostile image
KnownHostsCommand accepting the fixture key, then removes managed trust on VM restart: that unlisted
host must fail verification despite inherited trust options. Restoring managed trust on another
restart must restore fetching.

Assertions cover unapproved SSH egress with a matching real firewall-denial report, pending
settings, tunnel reconnect, daemon restart with the same VM and applied snapshot, same-generation VM
restart with a new epoch/boot, immediate key removal on an existing agent connection, and missed
archive/unarchive epochs. The latter uses real committed store transactions without dispatching the
view change to the node, then requires the live old VM's real signing RPC to fail. Node
reconciliation must report the retired binding as unavailable, not recapture settings or upgrade its
epoch.

The small uploaded SSH agent session client is only a keyless test client. Its stdin carries `list`,
`sign`, and `stop` synchronization commands; stdout carries outcome metadata. Its sign payload is
generated inside the guest and is never carried over exec stdio. The agent transport is always the
production Unix socket/guest TCP broker.

Environment assertions additionally use the real open-terminal API and the real PTY attachment
protocol. The terminal probe signs through the socket it inherited. The observed process is not
launched by SDK exec or injected with an expected socket/config path. The Fleet command fixture is
started by name in a topic terminal, the way an operator starts an agent by hand.

The default image deliberately does not supply Terraform. The ordinary process test and the
production VM test both exercise the private-module path; the latter models a project supplying its
own static toolchain through the existing mount and preparation contracts.

## Custody coverage

The suites check hub-only private key custody through encrypted database storage, public-only typed
wire payloads, configured files, environment and root procfs inspection. They do not sweep the full
guest disk or snapshots.
