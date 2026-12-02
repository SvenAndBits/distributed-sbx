# Developing distributed-sbx in a sandbox

Create a topic on the project. The node builds `.distributed/Dockerfile` with Docker, then boots a
topic VM with 4 CPUs and 8 GiB of memory. The image extends the default sandbox image with the
toolchain pinned in `devbox.json` and `devbox.lock`, native build dependencies, and Electron runtime
libraries. It also installs Claude Code and OpenCode, which `harnesses` declares, so topic terminals
can run either agent with its brokered login
([Sandbox CI toolchains](sandbox-ci-toolchains.md#install-an-agent-in-a-project-image)).

`build.args.BASE_IMAGE` in `.distributed/sandbox.yaml` pins the base image and passes it to the
Dockerfile's `BASE_IMAGE` argument.

Preparation allows the checkout's `.envrc` and runs `devbox run -- make setup`. Terminals use the
checkout's Devbox environment through the image's direnv shell hook. Toolchain packages are
installed in the image; application dependencies are installed separately in each topic. Toolchain
changes require **Destroy & recreate** to rebuild the image.

The node needs Docker and the hub's `ghcr.io` credential to pull the private base image. The first
build downloads the toolchain and can take several minutes and substantial disk space. Later builds
reuse the node's project build cache.

The network allowlist covers npm, Go modules, Nix packages, GitHub releases, dprint plugins and
container registries. Add other destinations only when required by the work. A declared harness's
authentication is brokered by the node. The GitHub service uses the project's clone token for Git
and `gh`; its permissions remain those of the token provisioned in the hub. A classic token may
reach other repositories. No host files, `.env.secrets`, cloud profiles or SSH keys are imported by
this config.

Run `make ci` for the ordinary checks. Browser tests use the browsers supplied by Devbox. Electron
window tests need a display, such as `xvfb-run`. VM suites (`make sandbox-smoke`, `make
sandbox-docker` and package-installation suites) need separate disposable machines with their
documented devices, credentials and virtualization support; this config does not enable nested
virtualization. macOS packaging still requires a Mac.

Every terminal in a topic shares its VM and granted credentials. Use separate topics for work that
needs isolation. Image builds run through the node's Docker before the VM exists, not inside the VM
boundary.
