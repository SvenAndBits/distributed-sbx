# Extend the shipped guest so managed Docker and guest init retain the same
# contract as ordinary sandboxed projects. The default image carries no agent
# (docs/adr/0062-ship-no-agent-in-the-default-sandbox-image.md): this project
# image installs Claude Code and OpenCode itself and declares both in
# .distributed/sandbox.yaml.
ARG BASE_IMAGE=ghcr.io/svenandbits/distributed-sandbox:3.0.0
FROM ${BASE_IMAGE} AS base
# Read the guest's updated trust store, including its per-boot proxy CA.
ENV NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
ENV NODE_EXTRA_CA_CERTS=/etc/ssl/certs/ca-certificates.crt
USER root
RUN apt-get update && apt-get install -y --no-install-recommends \
      build-essential xz-utils fontconfig fonts-liberation fonts-dejavu-core \
      fakeroot dpkg xdg-utils libgtk-3-0t64 libnotify4 libnss3 libxss1 \
      libxtst6 libatspi2.0-0t64 libsecret-1-0 libgbm1 libasound2t64 \
    && rm -rf /var/lib/apt/lists/* \
    && fc-cache -f \
    && mkdir -p /etc/nix \
    && printf 'build-users-group =\nsandbox = false\nexperimental-features = nix-command flakes\nfilter-syscalls = false\n' > /etc/nix/nix.conf

# The agents land on the system PATH, installed once as root, so they are the
# image's and not any one user's: a home-relative install would vanish under
# the non-root user preparation runs as. OpenCode is the checksum-pinned native
# CLI; the Claude installer resolves its current version.
COPY packaging/opencode/install.sh /tmp/install-opencode.sh
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN bash /tmp/install-opencode.sh /usr/local/bin/opencode \
    && rm /tmp/install-opencode.sh \
    && curl -fsSL https://claude.ai/install.sh | bash \
    && install -m 0755 /root/.local/bin/claude /usr/local/bin/claude \
    && rm -rf /root/.local /root/.claude*

# Match the CI runner's pinned installers. Populate Nix as the guest user;
# copying its store into the final stage avoids retaining installer layers.
FROM base AS toolchain
ARG NIX_VERSION=2.35.4
ARG NIX_INSTALLER_SHA256=118c3dfa04bdc946b3f577365b9a295607142c9b920e2c07b184e266d62b1ee1
ARG DEVBOX_INSTALLER_SHA256=0bfcbdbef3fcbf3a07f135540b3b518e68a2fa3a8d08477c5496e726d71ed075
ENV DEVBOX_USE_VERSION=0.19.0
RUN install -d -o agent -g agent /nix /toolchain \
    && curl -fsSL "https://releases.nixos.org/nix/nix-${NIX_VERSION}/install" -o /tmp/nix-install.sh \
    && echo "${NIX_INSTALLER_SHA256}  /tmp/nix-install.sh" | sha256sum -c - \
    && curl -fsSL https://get.jetify.com/devbox -o /tmp/devbox.sh \
    && echo "${DEVBOX_INSTALLER_SHA256}  /tmp/devbox.sh" | sha256sum -c - \
    && FORCE=1 bash /tmp/devbox.sh \
    && chmod 0755 /usr/local/bin/devbox
USER agent
ENV USER=agent HOME=/home/agent
ENV PATH="/home/agent/.nix-profile/bin:${PATH}"
RUN sh /tmp/nix-install.sh --no-daemon
WORKDIR /toolchain
COPY --chown=agent:agent devbox.json devbox.lock ./
COPY --chown=agent:agent packaging/devbox/ ./packaging/devbox/
RUN devbox install && devbox run -- true && nix-store --optimise

FROM base
COPY --from=toolchain /usr/local/bin/devbox /usr/local/bin/devbox
COPY --from=toolchain --chown=agent:agent /nix /nix
COPY --from=toolchain --chown=agent:agent /toolchain /toolchain
COPY --from=toolchain --chown=agent:agent /home/agent /home/agent
USER agent
ENV USER=agent HOME=/home/agent DEVBOX_USE_VERSION=0.19.0
ENV PATH="/home/agent/.nix-profile/bin:${PATH}"
# The checkout's .envrc activates the complete Devbox environment for each session.
WORKDIR /home/agent
RUN devbox run --config /toolchain -- make --version \
    && devbox run --config /toolchain -- go version \
    && devbox run --config /toolchain -- node --version \
    && devbox run --config /toolchain -- pnpm --version \
    && claude --version && opencode --version
