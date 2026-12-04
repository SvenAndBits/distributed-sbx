# distributed-sbx

distributed-sbx runs isolated Linux microVM sandboxes, called topics, on your own machines and gives
you one desktop app to create, open and manage them.

A topic is created on a node, with a project (a repository the sandbox clones) or without one. You
open shell terminals on it. The default sandbox image carries no agent: a project image installs
Claude Code or OpenCode and declares it, and its sign-ins are then brokered into the guest without
the token values entering it. Claude Desktop installs its own Claude Code in a topic over SSH. A
topic can have:

- **Managed Docker** — a Docker engine inside the sandbox with retained volumes.
- **Vault** — short-lived Google Cloud credentials for the profiles the project declares.
- **Fleet** — SSH from the sandbox to machines you share with it, with keys held by hubd and
  per-machine approval.
- **The hub MCP server** — agents in the sandbox call hub API tools, each set to allow, approval or
  off.

The app also browses and previews the sandbox's files, reaches a web app inside it through the
relay, and shows its network denials: egress is denied unless the project allows the host.

- [`vision.md`](vision.md) — product goals and design principles
- [`ARCHITECTURE.md`](ARCHITECTURE.md) — current architecture
- [`CHANGELOG.md`](CHANGELOG.md) — release history
- [`AGENTS.md`](AGENTS.md) — contributor guidelines, with additional guidance in
  [`.agents/`](.agents)

## Getting started

The toolchain is declared in `devbox.json`. Install [devbox](https://www.jetify.com/devbox), then:

```sh
devbox shell
make setup
make ci
```

Use `make help` to list available targets. `make ci` runs the same checks as CI. To develop
distributed-sbx inside a sandboxed topic, see
[`docs/development-sandbox.md`](docs/development-sandbox.md).

## Installing

distributed-sbx has four components, released together under one version:

- **`distributed-hubd`** — one per installation. It holds the only database and provides a plain
  HTTP API without a user interface; it must be reachable from the app. Linux or macOS.
- **`distributed-node`** — runs the topics' sandboxes on each machine that hosts them. It dials hubd
  and is never dialled. Linux with KVM (amd64, arm64) or an Apple Silicon Mac.
- **The app** — the Electron desktop app, around the hub's web bundle. Releases ship it as a macOS
  `.dmg` for Apple Silicon and a Linux amd64 `.deb`; it is how you use the hub.
- **`distributed-doctor`** — installs, checks, repairs and updates the other components. It is a
  command, not a daemon.

Release packages are unsigned and available on the
[releases page](https://github.com/SvenAndBits/distributed-sbx/releases), with a `SHA256SUMS`
checksum file; the container images are on `ghcr.io/svenandbits`. The repository, the Homebrew tap
and the images are public: installing needs no GitHub account. Mac components require macOS 26 or
later. How a release is cut and what it publishes is in [releasing](docs/releasing.md).

### Install the doctor

On Debian and Ubuntu, download the latest release (`arm64` instead of `amd64` on ARM):

```sh
repo=https://github.com/SvenAndBits/distributed-sbx
version=$(curl -fsSL https://api.github.com/repos/SvenAndBits/distributed-sbx/releases/latest |
  sed -n 's/.*"tag_name": *"v\([^"]*\)".*/\1/p')
curl -fL --remote-name-all \
  "$repo/releases/download/v$version/distributed-doctor_${version}_amd64.deb" \
  "$repo/releases/download/v$version/SHA256SUMS"
sha256sum -c --ignore-missing SHA256SUMS
sudo apt install "./distributed-doctor_${version}_amd64.deb"
```

On macOS, from the Homebrew tap. Homebrew loads formulae from a third-party tap only after `brew
trust`:

```sh
brew tap SvenAndBits/distributed-sbx https://github.com/SvenAndBits/homebrew-distributed-sbx
brew trust svenandbits/distributed-sbx
brew install distributed-doctor
```

### Install the remaining components

```sh
distributed-doctor install
```

The installer lets you select the hub, the node and the app and configure them for this machine. You
can install a complete local setup or individual components, such as a node that connects to a
remote hub. After you review and confirm the configuration, it installs the components, enrols the
node and checks the installation. Running it again reconfigures installed components.

- **The hub** supports local-only or remote access. In both cases it listens on `127.0.0.1`. Remote
  access requires your own reverse proxy, TLS certificate and `https://` address. On Linux it runs
  as a system service and requires a TPM2 to seal its database encryption key. Save the recovery
  code displayed at the end of installation; it is shown only once. The public URL and relay host
  are recorded on the first start and cannot be changed for that database. Without a TPM2, see
  [a hub without a TPM2](docs/manual-install.md#a-linux-hub-without-a-tpm2).
- **The relay** serves topic apps on separate origins. Choose local `http`, public `https` with
  wildcard DNS and a wildcard certificate, or disable it.
- **The node** can run as your user, with access to your SSH keys, `gh` login and checkouts, or as a
  separate service user on a dedicated machine. Enrol it with the local hub or use the command from
  **Nodes → Add node** for a remote hub. It needs `gh` to check out GitHub projects, logged in as
  the node's user for private repositories, and Docker for projects that build an image; see
  [what the node needs](docs/manual-install.md#what-the-node-needs).

On Linux, the installer defaults to the doctor's release; use `--release <tag>` to select another. A
doctor built from source with no release version defaults to the latest release. On macOS, Homebrew
installs the latest stable release and cannot select another tag.

The default sandbox image, `ghcr.io/svenandbits/distributed-sandbox`, is public and is pulled
without a credential. Images from a private registry need a credential under **Settings → Registry
credentials** ([registry credentials](docs/registry-credentials.md)).

See [Installing by hand](docs/manual-install.md) for manual installation and the hubd container
image.

### Maintenance

```sh
distributed-doctor check    # check installed components and configuration
distributed-doctor fix      # review and apply repairs
distributed-doctor update   # review and install the latest release
distributed-doctor update --check   # preview the update plan
```

Without a terminal, `fix` does nothing unless `--yes` is given.

The doctor runs as your user and requests `sudo` access for operations that require root. On Linux,
starting it with `sudo` relaunches it as your user. Use `--verbose` to show every check, `--json`
for machine-readable output, or `--hub <url>` to compare the machine with its last reported state on
that hub.

## Configuring a project's sandbox

Every topic runs in its own microVM. A project topic is configured by `.distributed/sandbox.yaml` in
its checkout, by project configuration saved in the hub, or both; an empty file uses the default
image and the node's default resources. The project's Configuration dialog edits the hub layer; the
node supplies the checkout file when the hub composes the configuration. See
[project configuration](docs/sandboxing.md#project-configuration). The file's schema is
`daemon/sandbox/sandbox.schema.json`, with a commented sample of every key at
`daemon/sandbox/testdata/sample.sandbox.yaml`. Tests check both against the configuration decoder. A
topic without a project uses the shared ad-hoc configuration and needs no checkout.

The VM runtime is in beta. Linux arm64 node packages are built but have not been verified by booting
a VM. Read [`docs/sandboxing.md`](docs/sandboxing.md) before use for the isolation guarantees,
limitations and permissions retained by credentials supplied to a sandbox;
[`ARCHITECTURE.md`](ARCHITECTURE.md) describes the VM architecture and isolation boundary.

Managed Docker uses the default sandbox image or a compatible derivative. Stop and Archive stop the
whole VM and reclaim Docker working data after a confirmed stop, while retaining the root disk and
all Docker volumes. Saved Docker and capacity changes require an explicit Restart. Read
[managed Docker and storage](docs/sandbox-docker-storage.md) for the retention table and capacity
limits.

The repository is also a Claude Code plugin marketplace. The `distributed` plugin includes skills
covering `.distributed/sandbox.yaml` configuration, validation, preparation errors and image builds.
Add the marketplace and install it with:

```
/plugin marketplace add SvenAndBits/distributed-sbx
/plugin install distributed@distributed-sbx
```

## Documentation

Operator guides in [`docs/`](docs):

- **Installing and releasing** — [manual installation](docs/manual-install.md),
  [releasing](docs/releasing.md), [hub startup configuration](docs/hub-configuration.md)
- **Sandboxes** — [sandboxing](docs/sandboxing.md),
  [managed Docker and storage](docs/sandbox-docker-storage.md),
  [Docker builds and TLS](docs/sandbox-builds.md),
  [CI toolchains in a sandbox](docs/sandbox-ci-toolchains.md),
  [registry credentials](docs/registry-credentials.md),
  [provider login recovery](docs/provider-login-recovery.md),
  [developing distributed-sbx in a sandbox](docs/development-sandbox.md)
- **Topics** — [terminal shells](docs/terminal-shells.md), [file details](docs/file-details.md),
  [browser launch requests](docs/browser-launch.md), [deleting topics](docs/deleting-topics.md),
  [moving a repository](docs/moving-a-repository.md)
- **Integrations and credentials** — [hub MCP server](docs/mcp.md), [Fleet](docs/fleet.md),
  [distributed-vault](docs/distributed-vault.md),
  [GCP vault configuration](docs/vault-configuration.md), [Google](docs/google-connection.md),
  [SSH access and commit signing](docs/ssh-access-signing.md), [GitHub](docs/github-account.md),
  [GitLab](docs/gitlab-account.md)
- **Hub app** — [keyboard shortcuts](docs/keyboard-shortcuts.md), [formats](docs/formats.md)

The repository layout is in [`AGENTS.md`](AGENTS.md#layout); [`ARCHITECTURE.md`](ARCHITECTURE.md)
describes how the components fit together.

## Status

The wire protocol, REST API and CLI flags can change between releases without a deprecation period,
so keep node, hubd and the app at the same release; `distributed-doctor update` updates the
installed components.

Hubd's database holds the account, nodes, projects, topics and credentials. Its schema starts at
version 1 and later migrations only move forward. Hubd refuses a database written by a newer hubd,
and one its migrations did not create, which needs a fresh database.

Managed Docker volume data and its node-owned ownership manifests are preserved. Stop, Archive,
Restart, disabling Docker and Destroy & recreate retain the complete volume store; only confirmed
Docker-data deletion, topic deletion or Docker's explicit volume deletion removes it. Hubd remains
the only database; its backup does not include node-held volume data.

On each node, preserve `credentials.json`, which contains the node's identity. The enrollment token
used to create it cannot be reused. Losing the file or deleting it with `distributed-node reset`
requires re-enrollment.

## Licence

Copyright (c) 2026 Sven Müller. distributed-sbx is licensed under the GNU Affero General Public
License, version 3 only (`AGPL-3.0-only`), not under any later version; see [LICENSE](LICENSE).
Third-party components keep their own licences.

The copyright holder grants licences on other terms individually. Licence enquiries:
y1un4ap5j@mozmail.com. Contributions are accepted under the [contributor agreement](CLA.md), see
[CONTRIBUTING.md](CONTRIBUTING.md).
