# Compose a prepared CI toolchain into a sandbox image

A project can reuse one lean, ready-to-use CI image in its sandbox recipe. Copy only the prepared
toolchain into distributed-sbx's base using independent `COPY --link` layers. Changing the
distributed-sbx base can then reuse those payload layers without reinstalling or compiling the
toolchain. The CI image is the shared product; a second sandbox-only payload image is not required.

This is an optional project recipe, not an automatic overlay for arbitrary custom images.
distributed-sbx's default image stays project-neutral.

## Prepare the inputs

Publish the CI image after preparing the project's locked environment and removing build-only
inputs. Keep everything required to use and extend the retained environment:

- `/nix`: the retained store closure, store registration/database, profiles and garbage-collector
  roots, including their targets.
- `/home/devbox`: the CI user's Nix profile, Devbox state and baked Nix fetcher cache.
- `/code`: the prepared project files and environment paths referenced by those profiles and roots.
- `/usr/local/bin/devbox`: the prepared Devbox executable.

These paths describe a single-user Nix/Devbox CI layout. Check your image's actual links and roots;
copying only `/nix/store` or a profile symlink is not sufficient. Do not overlay the CI
distribution's entire filesystem, account files or package database onto distributed-sbx's base.

Pin both input images by digest. The CI digest must match the project's current toolchain inputs,
including `devbox.json` and `devbox.lock`. A multi-platform index must contain the matching Linux
platform for every node architecture you use, such as `linux/amd64` and `linux/arm64`. Build and
validate each matching pair; do not copy one architecture's store onto another architecture's base.
When pinning platform manifests instead of indexes, select both inputs for the same platform.

The binaries must also work with the destination distribution's loader, libraries and certificate
layout. Linked copies establish layer independence, not distribution compatibility. Validate the
actual tools on every supported platform.

## Project recipe

Use the project's companion Dockerfile, either saved in the hub's project settings or selected from
the repository as described in [Project configuration](sandboxing.md#project-configuration). Set the
`DEVBOX_IMAGE` build argument to your prepared CI image's full `registry/repository@sha256:…`
reference. It deliberately has no project-specific default below. `BASE_IMAGE` selects a pinned
distributed-sbx base; explicit saved build arguments override Dockerfile defaults, so pin those too.

```dockerfile
ARG BASE_IMAGE=ghcr.io/svenandbits/distributed-sandbox:3.0.0
ARG DEVBOX_IMAGE
FROM ${DEVBOX_IMAGE} AS toolchain
FROM ${BASE_IMAGE}

COPY --link --from=toolchain --chown=1000:1000 /nix /nix
COPY --link --from=toolchain --chown=1000:1000 /home/devbox /home/devbox
COPY --link --from=toolchain --chown=1000:1000 /code /code
COPY --link --from=toolchain /usr/local/bin/devbox /usr/local/bin/devbox

ENV PATH="/home/devbox/.nix-profile/bin:${PATH}" \
    NIX_CACHE_HOME=/home/devbox/.cache/nix \
    NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
```

The selected base runs as `agent`, UID/GID 1000. Numeric ownership makes its single-user Nix store,
database, profile and cache writable without depending on the CI image's account names. Keep that
base user and its working directory; do not switch to root or relocate the profile to `/root`.
Prepending the retained profile preserves the base's existing PATH entries and commands. The Devbox
binary remains at the base's `/usr/local/bin` location. Check ownership and executable permissions
in your prepared input.

Each copy is a separate linked layer. A change under `/nix` need not replace the `/code`, profile or
Devbox-binary layers. Keep expensive `RUN` instructions, installers and shell-environment
regeneration out of this final stage: they depend on the composed filesystem and couple preparation
to the destination base again.

## Activate in the fresh checkout

The retained `/code` keeps the prepared environment's absolute paths and GC roots valid. It does not
replace distributed-sbx's fresh guest checkout at `~/<repository name>`. Let that checkout's direnv
configuration activate the environment there, with the project's matching lockfile. Keep the baked
`NIX_CACHE_HOME` and point `NIX_SSL_CERT_FILE` at the destination base's CA bundle. Do not
regenerate the prepared shell environment as part of image composition.

Validate first and subsequent activation as the base's actual user in a new sandboxed topic. Check
required tool commands and representative executions, and test changed dependencies separately from
unchanged-lockfile activation. A writable retained store alone does not prove arbitrary new builds
will succeed.

## Network and transfer costs

Devbox can still issue narinfo HEAD requests to `cache.nixos.org` even with an unchanged lockfile
and all runtime tools retained. Allow that destination through the project's sandbox network rules;
prepared binaries do not guarantee fully offline activation. Other package managers and tool plugins
can require their own download hosts and caches independently of Nix.

Layer reuse avoids repeating toolchain preparation, not all image I/O. Input pulls, builder startup,
uncompressed OCI export, local staging, runtime import and VM startup remain distinct costs. A
base-only swap can reuse identical linked payload blobs while still transferring a nonempty archive.
Only a verified unchanged runtime-cache hit avoids export and import; do not treat a base update as
a manifest-only end-to-end operation.

## Install an agent in a project image

The default image carries no agent. A project image installs the agent as root, puts it on the
system `PATH` and returns to the image's user, and `harnesses` in `.distributed/sandbox.yaml` names
it. The node then checks the program on `PATH` at preparation and restart and brokers its logins.

```dockerfile
ARG BASE_IMAGE=ghcr.io/svenandbits/distributed-sandbox:3.0.0
FROM ${BASE_IMAGE}

USER root
RUN curl -fsSL https://claude.ai/install.sh | bash \
  && install -m 0755 /root/.local/bin/claude /usr/local/bin/claude \
  && rm -rf /root/.local /root/.claude* \
  && claude --version
USER agent
```

```yaml
build:
  dockerfile: .distributed/Dockerfile
harnesses:
  - claude-code
```

Install the agent into `/usr/local/bin` as root, not into the home of one user: a home-relative
install is not on the `PATH` of the user the node prepares the topic as. The installer resolves its
current version when the image is built; pin a version if builds must be reproducible. For OpenCode
install an `opencode` binary the same way and declare `opencode`. A declared harness whose binary is
not on `PATH` fails preparation. `harnesses` is valid only with `image` or `build`.
