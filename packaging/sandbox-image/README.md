# Managed sandbox image

Base version `3.0.0` implements managed contract `2`. Supported derivatives retain
`/etc/distributed-sandbox/contract`, `/etc/distributed-sandbox/base-version`, the managed
executables and systemd units. Preparation rejects older roots rather than installing services into
them. Resolved package versions are recorded in `/etc/distributed-sandbox/versions`; the publish
workflow stamps service versions and the contract in OCI labels.

## No agent

The default image installs neither Claude Code nor OpenCode, and `check.sh` fails if `claude` or
`opencode` is on `PATH`. A project image that wants an agent installs it and declares it in
`harnesses` ([ADR 0062](../../docs/adr/0062-ship-no-agent-in-the-default-sandbox-image.md)).

## Base utilities

The default image includes `less`, `file`, `nano`, `rg` (ripgrep), `jq`, `ip`, `ss`, `ping`, `dig`,
`nslookup`, `zip` and `unzip` for inspection, editing and diagnostics. These are native Debian
packages, not BusyBox replacements. Language runtimes and build toolchains remain project-specific.

## SSH server and bubblewrap

The image includes the OpenSSH server (`sshd`) and `bubblewrap` (`bwrap`). Nothing starts `sshd`:
`ssh.service` and `ssh.socket` are masked, and the image carries no host keys. The node starts
`sshd` itself on a loopback port, with a host key generated for that guest. The `agent` user has no
password (`*` in shadow, not locked), so `sshd` accepts it by public key without PAM.

## Publication

The image is published as a public package to `ghcr.io/svenandbits/distributed-sandbox`. Nodes pull
it and hubd lists its versions without a credential, or with the `ghcr.io` registry credential from
Hub Settings when one is stored ([registry credentials](../../docs/registry-credentials.md)).

Each release is a multi-architecture index for `linux/amd64` and `linux/arm64` under its exact
`X.Y.Z` tag, the per-architecture images under `X.Y.Z-amd64` and `X.Y.Z-arm64`, and `latest`
pointing at the same index as the newest exact version. hubd offers the exact tags at or above the
node's contract floor, and the version `latest` resolves to is the default for a new topic.

The release workflow, `.github/workflows/release.yml`, builds and publishes the image with its own
token when `VERSION` names a version that has not been published yet
([releasing](../../docs/releasing.md#the-sandbox-image)). The initial build bypasses Docker's layer
cache so apt resolves current packages. The labelled rebuild reuses and verifies the tested
filesystem layers.

`publication.sh` records publications as Git tags. `sandbox-image/vX.Y.Z` is pushed only after
`X.Y.Z` and `latest` point at the multi-architecture index, so the tag means the version is on the
registry. `VERSION` is the version the recipe publishes as and is written into the guest's
base-version file; a release that finds its tag leaves the image alone, and one that finds a newer
published version fails the image jobs, so `latest` never moves backward. `latest` moves only after
both architectures pass their image checks.

A publication that fails before the tag is pushed leaves the version unpublished. Re-running the
failed jobs of the same workflow run repeats the per-architecture pushes, the index and the tag and
completes it; otherwise the next release publishes the version. A version another run published is
never pushed again.

Removing a version from the registry does not remove node-local images or running sandbox roots. A
removed exact version cannot be pulled on a machine that does not already have it; select a
published version when preparing a new sandbox.

## Boot and storage contract

The runtime runs `/usr/local/libexec/distributed-init` as root before handing PID 1 to systemd.
Every fresh or restored boot supplies exactly one init argument: `on` or `off`, through
`WithInit(Init.Cmd(ManagedSandboxInit, InitOptions{Args: []string{"on"}}))` (or `"off"`). Missing,
extra, empty or invalid arguments leave Docker, its socket and containerd masked and fail init.
`/run` must already be runtime-owned tmpfs; `/var/run` resolves there. Terminals use the image's
`agent` user, a member of the guest Docker group. Docker access is guest-root-equivalent.

When ON, the runtime attaches two distinct writable ext4 filesystems, in order:

1. Working storage at `/var/lib/distributed-docker`.
2. The complete retained store at `/var/lib/distributed-docker/docker/volumes`.

Docker uses `docker/` and containerd uses `containerd/` on the working filesystem. The storage
service verifies the mounts, recursively self-binds `docker/`, and makes that mount shared before
the engine starts. This matters: Docker's own non-recursive data-root bind otherwise hides the
nested volume disk. Readiness checks the visible filesystems again after engine startup, plus actual
`docker info`, its data root and the `overlay2` driver. A missing mount never becomes an empty
directory on root. Disk identity, provisioning and lifecycle custody belong to the node/runtime, not
to these services.

OFF still runs systemd, but masks Docker, its socket and containerd before any service activation.
The runtime detaches and preserves both disks. Docker's normal restart policies apply when the
working disk returns. Nothing starts Compose on the project's behalf. Journal storage is volatile
and capped at 16 MiB; container logs use Docker's bounded local driver on working storage. Failure
probes return at most 80 journal entries and 16 KiB of service evidence.

The image carries no guest network manager and no foreign-architecture emulation: a container runs
at the host's architecture, and an image built for another one does not run. Runtime networking
remains authoritative.

## Checks

From the repository root:

```sh
docker build -t docker-distributed-image-d2 -f packaging/sandbox-image/Dockerfile .
make sandbox-image-check IMAGE_CANDIDATE=docker-distributed-image-d2
make sandbox-image-proof IMAGE_CANDIDATE=docker-distributed-image-d2
```

The first check is unprivileged except for root **inside** a disposable container: it verifies the
non-root image contract, base utilities, signing, service definitions, configuration and rejection
of unattached storage. The managed contract itself is not restated there — it runs the node's own
`daemon/sandbox/vm/managed_contract.sh` inside the candidate as root, the same script the node
executes in a guest.

The proof requires a Linux Docker engine with privileged containers, cgroup v2 and loop devices. It
owns `docker-distributed-proof-*` containers, disks and root snapshots and removes them on exit. The
loop devices it attaches belong to the host kernel, so each one is recorded as it is attached and
detached by device — never `losetup -D` — after every generation and again before the disk volume is
removed, leaving the machine's loop table as it was found. Actual systemd and Docker use two
loop-mounted ext4 filesystems. A fixture FIFO synchronizes with systemd; no Docker service is
mocked. It tests native execution, Buildx builds, root-snapshot ON/OFF/ON, restart policies,
fresh-working-disk recovery of named/anonymous/empty/options/cache volumes, exact metadata and
quiesced-data preservation, explicit volume deletion, missing mounts, and malformed boot settings.

The fixture invokes the real init with argv, matching the SDK contract. It does not prove microVM
poweroff, multi-disk snapshot custody, network policy, or application/Compose acceptance. Those
require the integrated VM suite. The release workflow's image jobs run the service proof on Linux
amd64; Linux arm64 is built and statically verified only.

Node updates do not rewrite existing guest roots. To move a topic to a rebuilt image, export the
data you need and recreate the topic.

## Licences and source

The image carries the labels `org.opencontainers.image.source`, the repository, and
`org.opencontainers.image.licenses`, `AGPL-3.0-only`, the licence of distributed-sbx's own files in
it, whose text is `/etc/distributed-sandbox/LICENSE`; `check.sh` fails without it. Each Debian
package's licence is in `/usr/share/doc/<package>/copyright`. The licence texts of the tools the
build downloads outside apt at a pinned version are in
`/etc/distributed-sandbox/THIRD_PARTY_NOTICES`, one file per tool in `third-party-notices/`, and
`check.sh` fails when one of them has no entry.

The build records every installed Debian package with its version, source package and source version
in `/etc/distributed-sandbox/packages`, and `check.sh` fails when that list differs from what is
installed. The source of a package in a published image is fetched by its source package and source
version from Debian, with `apt-get source` or from `snapshot.debian.org`
([releasing](../../docs/releasing.md#licences-and-source-of-the-images)).
