# Installing by hand

Use `distributed-doctor install` for guided installation. This guide covers manual installation,
including running the hub daemon's container image yourself.

## What ships

Every release carries on its
[releases page](https://github.com/SvenAndBits/distributed-sbx/releases): a `.deb` per daemon and
for the doctor on amd64 and arm64, the desktop app's `.deb` for Linux amd64, binary tarballs for
Linux and macOS, and the desktop app's `.dmg` for Apple Silicon. `SHA256SUMS` says what should have
arrived. `make deb`, `make tarball` and `make brew` build the same things locally, into `dist/`.

Each package carries the licences of the third-party code in it: `THIRD_PARTY_NOTICES` at the top of
a tarball, under `/usr/share/doc/<package>/` from a `.deb` and in the formula's `share/doc` from
Homebrew. The sandbox runtime in the node's packages carries its own in its directory —
`/usr/lib/distributed/runtime` from the `.deb`, `runtime/` in the tarball and under the formula's
`libexec`: the Apache-2.0, GPL-2.0 and LGPL-2.1 texts, the notices of its Rust crates, and `SOURCE`,
which names the runtime release, the commits its Linux kernel and kernel patches are built from, and
where that source is downloaded.

All Mac components require macOS 26 or later, including the doctor and helpers installed from
tarballs. The Mac node ships for Apple Silicon only; Intel Macs get the hub and the doctor.

The repository, the Homebrew tap and the container images are public; downloads need no GitHub
account.

## Packages

On Debian and Ubuntu, the daemons and the doctor each install from a `.deb`:

```sh
repo=https://github.com/SvenAndBits/distributed-sbx
version=$(curl -fsSL https://api.github.com/repos/SvenAndBits/distributed-sbx/releases/latest |
  sed -n 's/.*"tag_name": *"v\([^"]*\)".*/\1/p')
curl -fL --remote-name-all \
  "$repo/releases/download/v$version/distributed-hubd_${version}_amd64.deb" \
  "$repo/releases/download/v$version/distributed-node_${version}_amd64.deb" \
  "$repo/releases/download/v$version/SHA256SUMS"
sha256sum -c --ignore-missing SHA256SUMS
sudo apt install "./distributed-hubd_${version}_amd64.deb" "./distributed-node_${version}_amd64.deb"
```

Nothing is enabled or started by the package — which unit a machine wants is not a package's
decision. Each daemon ships two, a user unit and a system unit, and `setup` writes the configuration
for whichever of them is meant.

Override systemd resource settings with a drop-in for the selected unit.

`distributed-doctor update` moves an installed package to a release: a daemon is restarted in the
scope that runs it, and one nothing runs stays stopped. An env file you edited under
`/etc/distributed` is kept as it is. Restarting the node, by the update, a package upgrade or by
hand, stops its running topics first; they show **Stopped** until **Start**
([Node restarts and reboots](sandboxing.md#node-restarts-and-reboots)).

On macOS there are no units and no `.deb`. Both daemons install from the Homebrew tap, which
Homebrew loads formulae from only after `brew trust`:

```sh
brew tap SvenAndBits/distributed-sbx https://github.com/SvenAndBits/homebrew-distributed-sbx
brew trust svenandbits/distributed-sbx
brew install distributed-hubd distributed-node distributed-doctor
```

launchd has no equivalent to the delegated cgroup policy; both daemons remain unprotected on macOS.

`distributed-claude-desktop`, which lists the hub's topics as SSH hosts in Claude Desktop, is a
separate formula from the same tap; see [Claude Desktop](claude-desktop.md).

A Homebrew service reads `~/.config/distributed/<daemon>.env` through `serve --env-file` — the same
file a Linux user unit reads, and one a release leaves alone. `setup` and `enroll` write it and run
`brew services restart`, so the commands below are the same as on Linux, without `sudo` and without
`--service system`. `distributed-doctor update` copies the `DISTRIBUTED_*` settings a service used
to carry in its formula into that file before it moves the daemon; after a plain `brew upgrade`,
`distributed-doctor check` reports them and `fix` copies them.

The macOS node's Claude Keychain check reads a fresh diagnostic from the running LaunchAgent.
`distributed-doctor fix node.claude-keychain.read` offers a separate authorization question in an
interactive desktop session. Unattended runs and SSH sessions retain the finding and show a manual
command. System LaunchDaemon placement is unsupported for user-login Keychain access.

`distributed-node claude-keychain check` reports an offline read through `/usr/bin/security` in the
caller's account and security session. Shared-tool calls, including checks and background
operations, can display macOS dialogs. `distributed-node claude-keychain authorize` intentionally
initializes absent native storage without copying credentials or logging in. Run it in a logged-in
desktop terminal. A successful read does not prove write permission, token validity or permanent
authorization. Doctor verifies running-daemon access separately through its local socket.

## The hub

Its system unit is the ordinary case on Linux. It needs a TPM2: `setup` seals the database's key to
it, and refuses a machine without one. On macOS the key is kept in your Keychain; after `brew
upgrade` replaces the hub binary, macOS asks once to approve its Keychain access again. The `.deb`
depends on the `libtss2` libraries `systemd-creds` reaches the TPM through; a hub installed from the
tarball needs `libtss2-esys`, `libtss2-mu` and `libtss2-rc` installed, or `setup` reports no usable
TPM2.

### A Linux hub without a TPM2

`setup` writes the configuration, then stops at the TPM2 check and starts nothing. A hub can run
without it if `DISTRIBUTED_HUB_DEK` (`--dek-file`) names a file holding a 32-byte key that only the
hub's user can read. For the system unit that user is `distributed-hub`, and the unit can write only
below `/var/lib/distributed-hubd`:

```sh
sudo -u distributed-hub sh -c 'umask 077 && head -c 32 /dev/urandom > /var/lib/distributed-hubd/hub-dek'
echo 'DISTRIBUTED_HUB_DEK=/var/lib/distributed-hubd/hub-dek' | sudo tee -a /etc/distributed/hubd.env
sudo systemctl enable --now distributed-hubd
```

The key is stored on disk unencrypted, and no recovery code is produced; a lost key file cannot be
recovered, and the hub's stored secrets have to be entered again. Hubd does not check the file's
permissions. If the file does not exist, hubd starts without a key, and operations on secrets fail.

Both hubd units carry CPUWeight=1000; the system unit uses OOMScoreAdjust=-500 and the user unit
uses 100.

```sh
sudo distributed-hubd setup --service system
```

`setup` prints the hub's recovery code once. It is the second way into the database's key when the
TPM or the Keychain is lost; keep it.

The hub listens on `127.0.0.1:29300`. For anything beyond this machine — other nodes, the desktop
app on another machine — put your own reverse proxy with a TLS certificate in front of it, and tell
the hub the `https://` address it answers at:

```sh
sudo distributed-hubd setup --service system --public-url https://hub.example
```

The hub records its public URL, relay host and relay scheme, and origins on its first start. They
cannot be changed for an existing database; later differences are reported as pending changes
([hub startup configuration](hub-configuration.md#pending-changes)). Choose them before the first
start, including the relay's ([the relay](#the-relay)). `setup` prints a line saying so when it
configures a new database.

The desktop app needs no origin setting. `--origins` (`DISTRIBUTED_ORIGINS`) is an allowlist of
browser origins for a self-served build of the web bundle, used in development; no release ships the
web bundle on its own.

It prints its password once, on the first start. Missing it is no reason to start over —
`distributed-hubd password` sets a new one against the same database, reading it from the terminal
or from a pipe and never from an argument.

```sh
sudo distributed-hubd password
```

`--service` is worth typing on both: each package installs a user unit of the same name, and without
it the choice falls to whichever is already turned on, or to whoever is running the command.

## The relay

The relay serves topic apps, each on an origin of its own below one host. The hub serves none
without it. `setup` takes it as `--relay-host`, a DNS authority with an optional port, and
`--relay-scheme`:

- **on this machine**: `--relay-host proxy.distributed.localhost:29300 --relay-scheme http`. A
  browser treats `.localhost` over plain `http` as a secure context, which no other name gets.
- **public**: `--relay-host relay.example.com --relay-scheme https`, with wildcard DNS and a
  wildcard certificate for `*.relay.example.com` at a front that preserves `Host`. It must not
  contain the hub's own address.
- **off**: `--relay-host ""`.

For a relay on the same machine as the browser, add these settings to an otherwise configured hub:

```text
--addr 127.0.0.1:29300
--relay-host proxy.distributed.localhost:29300
--relay-scheme http
```

Keep the hub API and the app origins outside the relay namespace. The relay's session cookie is a
`__Host-` cookie with `Secure`, `HttpOnly` and `SameSite=Lax`; Chromium, Firefox and Electron accept
and deliver it on `http://*.proxy.distributed.localhost` without a CA or TLS proxy, and scripts on
the page cannot read it. Safari and WebKit are not tested. A `.localhost` name resolves to the
browser's own machine; command-line clients and containers resolve it independently. The browser
connects to the hub's relay origin, not to the topic's sandbox.

Local HTTP is cleartext. It does not authenticate the local listener or prevent another local
process from taking its port, and cookies do not isolate ports. Do not expose this listener; hubd
refuses an `http` relay host outside `.localhost`. HTTPS on `.localhost` also works once a locally
generated CA is trusted, but installing a root CA grants machine-wide trust.

[Relay architecture](../ARCHITECTURE.md#the-relay) describes the lease and trust boundaries.

### A reverse proxy with Caddy

The hub and the relay answer on the same listener, `127.0.0.1:29300`, and hubd tells them apart by
the `Host` header: a request for `<id>.<relay host>` is a relay request, anything else is the hub.
The proxy therefore sends both names to the same upstream and passes `Host` through unchanged.
Caddy's `reverse_proxy` does both by default and upgrades WebSocket connections without extra
configuration. For the hub `hub.example` and the relay `relay.example.com`:

```sh
sudo distributed-hubd setup --service system \
  --public-url https://hub.example \
  --relay-host relay.example.com --relay-scheme https
```

```caddyfile
hub.example {
	reverse_proxy 127.0.0.1:29300
}

*.relay.example.com {
	tls /etc/caddy/relay.example.com.crt /etc/caddy/relay.example.com.key
	reverse_proxy 127.0.0.1:29300
}
```

The hub name gets a certificate from Caddy. The `tls` line gives the wildcard name a certificate you
obtained for `*.relay.example.com`; without it, Caddy can issue a wildcard certificate only through
a DNS challenge, which needs a Caddy build with your DNS provider's module. DNS needs `hub.example`
and `*.relay.example.com` pointing at the proxy. The hub's public URL must not be inside the relay
host's namespace.

## The node

Two units, and the choice is yours:

- **the user unit**, for a machine you log into. The node runs as you and brokers your own Claude
  Code and OpenCode logins into the sandboxes of topics whose project image declares them.

  ```sh
  distributed-node setup --project-dir ~/projects
  loginctl enable-linger "$USER"             # if it should come up before you log in
  ```

- **the system unit**, for a machine that is a node and nothing else — a build box, a VM, a spare
  desktop. It runs as its own user, out of `/var/lib/distributed`, and starts with none of your
  logins.

  ```sh
  sudo distributed-node setup --project-dir /var/lib/distributed/projects
  ```

### What the node needs

- **`gh`**, on the node service's `PATH`. A node checks out a GitHub project with `gh repo clone`,
  run as the node's user, and the Nodes screen shows "checkout: gh missing" when `gh` is not found.
  For a private repository that user must be logged in. For the system unit the user is
  `distributed`, with the home directory `/var/lib/distributed`:

  ```sh
  sudo -u distributed -H gh auth login
  sudo -u distributed -H gh auth setup-git
  ```

- **Docker**, for a project whose sandbox configuration builds an image from a Dockerfile. The node
  runs the `docker` command and `docker buildx` as its user, so that user must be allowed to run
  Docker. Without `docker` on the `PATH`, the node refuses the first project Dockerfile.
- **OpenCode**, optional. Without `opencode` on the node's `PATH`, OpenCode logins are not brokered
  into sandboxes, and OpenCode in the sandbox signs in by itself. A topic that does not declare
  `opencode` has no OpenCode login either way. `distributed-doctor check` reports this as a pass.

Both node units carry CPUWeight=1000 and delegate their cgroup so the node can give terminal
processes and sandbox VMs a lower CPU weight and a higher OOM score than the daemon.

`--project-dir` is not optional: it is where that machine keeps its checkouts, and the daemon
refuses to start without one. Nothing guesses it — the hub is told this path when the node enrols
and has never seen the filesystem it describes. `--data-dir` is optional: it names where topics'
VMs, snapshots and Docker volumes go, `~/.distributed/data` by default
([Sandboxing](sandboxing.md#where-sandbox-data-lives)).

`setup` picks between the units by looking for the one that has been turned on rather than at who is
running it. On a machine where neither has been turned on yet, `sudo` gets the system one and you
get yours. Running both is the one case it will not guess at: name one with `--service system` or
`--service user`.

Then claim it. **Add node**, on the Nodes screen, prints this line with a token in it:

```sh
distributed-node enroll --hub wss://hub.example/enroll --enroll-token enr_...   # user unit
sudo distributed-node enroll --hub wss://hub.example/enroll --enroll-token enr_...   # system
```

`enroll` uses the same rule as `setup`, and writes the credential in the data directory of whichever
daemon it picked. The `sudo` matters for the system unit and only for it: that daemon runs as its
own user out of `/var/lib/distributed`, so the credential has to be written there, and neither the
environment file nor `systemctl` is yours to change.

It binds nothing, so a machine already running a node takes the same line as one that has never had
one. A machine the hub still recognises reconnects as the node it already is — its topics stay where
they are, and the token is not spent — and one whose hub was reset falls back to the token. It
restarts the daemon when it is done, which ends the terminals open on it; `--no-restart` leaves the
choice of moment to you.

Where the hub is on the same machine there is no line to fetch. `distributed-node enroll` with no
`--hub` finds it on loopback, asks for the hub's password, and issues its own token:

```sh
distributed-node enroll --project-dir ~/projects
```

What `enroll` leaves behind is `~/.distributed/credentials.json` (under `/var/lib/distributed` for
the system unit), which holds both the node's identity _and_ the hub that issued it.

### Machine-readable node output

Every `distributed-node` product command accepts `--json`. A completed command produces one JSON
result on stdout, and a failure before that result produces one JSON error there instead. Prompts
and daemon logs stay on stderr. Help and completion remain textual.

```sh
distributed-node --json --version
distributed-node setup --json --project-dir /srv/projects
distributed-node enroll --json --hub wss://hub.example/enroll --enroll-token enr_...
```

`serve --json` writes one startup object before it begins waiting: `nodeId`, `endpoint`, `token`,
`credentials`, and `hub` when configured. The token is the same sensitive node API credential the
human startup output already prints. `setup --json` reports its selected service, configuration
path, service command, whether it started, and whether a hub is configured. `enroll --json` reports
the node id, hub address, credential and configuration paths, selected service, restart command and
whether the restart ran. `reset --json` reports the credential path and whether a file was deleted.
A failure is `{"error":"..."}`. If `serve` fails after announcing that it started, its startup
object remains the only stdout document; the later error is a daemon diagnostic on stderr and the
process exits nonzero.

## The desktop app

The desktop app ships as a `.deb` for Debian and Ubuntu and as a Homebrew cask for Apple Silicon
Macs.

```sh
sudo apt install ./distributed-app_*_amd64.deb
```

On a Mac it takes two commands rather than one:

```sh
brew install --cask distributed
xattr -dr com.apple.quarantine "/Applications/Distributed.app"
```

The app is ad-hoc signed, not signed with an Apple Developer ID or notarized. If macOS reports that
the Homebrew download is damaged, remove its quarantine attribute with the second command.

The app holds one or more hubs as profiles, shown as tabs in its header: each has an alias, a colour
and its own login and settings. Adding a hub is logging in to it, from the Hubs dialog behind the
gear beside the tabs. Removing a profile logs out of its hub and deletes that profile's login and
settings from the app; one profile per hub.

When the hub is at a private-network address, macOS asks for Local Network permission for the app,
and the connection fails until it is allowed in System Settings → Privacy & Security → Local
Network.

The app keeps its logins in a cookie jar of its own, in the main process, which the page cannot
read, so a login survives a restart. A hub reached over plain `http` has to be on loopback: the
terminal's connection is a WebSocket, and a `ws://` to anywhere else is refused as mixed content. A
hub behind a certificate has no such limit.

`make app` builds the app for the platform you are on. Electron's supported Linux floor is Debian
10, Ubuntu 18.04 or Fedora 32; distributed-sbx requires macOS 26 or later. Building on Debian or
Ubuntu also needs `fakeroot` for the package and `xvfb` for its headless launch test.

## Containers

The hub daemon can also be run as a container. `make image` builds it; a release pushes it to
`ghcr.io/svenandbits/distributed-sbx/distributed-hubd`. The package is public and pulls without
`docker login`. A node has no container image: it runs every topic in a microVM, which needs the
sandbox runtime the `.deb`, the release tarballs and the Homebrew formula carry, on a machine with
`/dev/kvm` or on Apple Silicon.

### Containers the doctor manages

`check` reports every container running the hubd image, or carrying the label
`io.github.svenandbits.distributed-sbx.managed`.

`update` recreates a container that carries the label from the release's image. The new container is
created beside the old one with the same environment, labels, ports, volumes, restart policy,
networks and their aliases, log settings, user, host name and working directory, and Docker's
description of it is compared with the old one's. A setting the doctor did not carry is named and
nothing changes; so is a fixed address or a link on a network, which two containers cannot share
while the old one runs. Otherwise the old container is stopped and kept as
`<name>-before-<version>`, the new one takes its name and starts, and the old one is removed. If
`docker start` fails, the new container is removed and the old one is started again under its name.
A container that starts and then exits is reported by the check that follows. A hub daemon's
database is copied to `~/.local/state/distributed-doctor/<name>-before-<version>` first, with `.2`,
`.3` and so on for each later attempt; earlier copies are kept. Labels and the environment reach
`docker create` through files only you can read, and a log option that looks like a credential is
refused. An anonymous volume is mounted by its name in the new container, so `docker rm --volumes`
no longer removes it.

A container without the label is reported and left to you, with the image to run. A `<name>-next`
container left by an interrupted update is reported for removal and not updated, and so is a
`<name>-before-<version>` one while a container holds `<name>`; when none does, the doctor offers to
give it its name back.

To have the doctor update a hubd container you started, start it with `--label
io.github.svenandbits.distributed-sbx.managed=hubd`. `install` does not start hubd as a container:
the hubd image has no data-encryption key unless `DISTRIBUTED_HUB_DEK` names a key file, and the
doctor installs hubd only where the TPM or the Keychain holds that key.

The hub's image is the binary on a Debian slim base, run as an unprivileged user. It listens on
29300 inside the container, and its password goes to the log on the first start.

```sh
docker run -d --name distributed-hubd -p 127.0.0.1:29300:29300 \
  -e DISTRIBUTED_PUBLIC_URL=https://hub.example \
  -v distributed-hubd:/var/lib/distributed-hubd \
  ghcr.io/svenandbits/distributed-sbx/distributed-hubd:latest
docker logs distributed-hubd | grep 'shown once'
```

If that line has already scrolled away, set a new one against the same volume rather than starting
over. The `ENTRYPOINT` takes a verb:

```sh
docker stop distributed-hubd
docker run --rm -i -v distributed-hubd:/var/lib/distributed-hubd \
  ghcr.io/svenandbits/distributed-sbx/distributed-hubd:latest password
docker start distributed-hubd
```
