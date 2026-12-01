# The combined default Sandbox image: a neutral pinned Debian base with the
# supported installers for every shipped harness — Claude Code and OpenCode —
# published privately to ghcr.io/svenandbits/distributed-sandbox and pulled
# with the operator's exact-host ghcr.io credential.
#
# The strict image contract (daemon/sandbox/vm/layer.go, on the sandbox
# branch until the feature lands on main) is the recipe's
# checklist: `sh`, Git >=2.34, OpenSSH >=9.9 and `gh` on PATH, the `claude` and `opencode`
# binaries on PATH, and a non-root user with a home — preparation roots the
# clone and every seed in that home, and 5.x shipped a release whose only
# tested images ran as root.
#
# The base is pinned by digest, not by a tag somebody can move. The harness
# Claude installer resolves its current version; OpenCode is pinned to the native
# V2 baseline. Versions are recorded in the image at
# /etc/distributed-sandbox/versions and again as OCI labels by the publish
# workflow. An exact published tag is immutable; `latest` moves.
FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2 AS opencode
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
  && rm -rf /var/lib/apt/lists/*
COPY packaging/opencode/install.sh /tmp/install-opencode.sh
RUN bash /tmp/install-opencode.sh /usr/local/bin/opencode

FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2
COPY --from=opencode /usr/local/bin/opencode /usr/local/bin/opencode

# distributed-sbx-owned tools arrive on the node's read-only guest layer. Project
# images supply gcloud/Terraform themselves; neither is installed here.
ENV PATH="/opt/distributed/bin:${PATH}"

# The userland the contract names, plus what the installers themselves need:
# curl and certificates fetch them; unzip supports project archives. gh comes
# from GitHub's own apt repository — the distribution's is years behind.
#
# openssh-server and bubblewrap serve remote sessions: the node starts sshd itself on a
# loopback port, per guest. Nothing here starts it. The package's postinst generates host keys
# and enables ssh.service and ssh.socket, so the keys are deleted in this same layer (each
# guest generates its own, never one baked into a shared image) and both units are masked below.
#
# direnv is not on the strict contract and is deliberately not treated as if it
# were: a guest without it is a guest where no checkout declares an environment,
# which is an answer rather than a failure. It is here because this is the image
# the release chooses for a project that named none, and a sandboxed topic whose
# repository carries an `.envrc` should get what it declares. The distribution's
# comes from Debian's apt repository, like Git and OpenSSH. The base filesystem
# is digest-pinned; apt resolves current packages when the image is built.
# Native Debian utilities cover file inspection, editing, search, JSON, archives
# and network diagnostics without replacing GNU commands with BusyBox applets.
RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    ca-certificates \
    curl \
    direnv \
    dnsutils \
    file \
    fish \
    git \
    iproute2 \
    iputils-ping \
    jq \
    less \
    nano \
    openssh-client \
    openssh-server \
    bubblewrap \
    systemd-sysv \
    dbus \
    iptables \
    kmod \
    procps \
    ripgrep \
    util-linux \
    e2fsprogs \
    starship \
    unzip \
    zip \
    zsh \
  && curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg \
    -o /usr/share/keyrings/githubcli-archive-keyring.gpg \
  && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" \
    > /etc/apt/sources.list.d/github-cli.list \
  && apt-get update \
  && apt-get install -y --no-install-recommends gh \
  && rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_*

# The tested GitLab CLI baseline is shared with devbox. Verify native upstream
# archives rather than relying on a distribution's older glab package.
RUN set -eu; \
  arch="$(dpkg --print-architecture)"; \
  case "$arch" in \
    amd64) checksum=bc024819e7598b19429a199cd87f640d98b2b67416d8ad796f19e4260b57a7c7 ;; \
    arm64) checksum=60d0512085a8c1be7c5ef51aa7e4ee28213444cea0376b3260707d90489199ea ;; \
    *) echo "Unsupported GitLab CLI architecture: $arch" >&2; exit 1 ;; \
  esac; \
  curl -fsSL "https://gitlab.com/gitlab-org/cli/-/releases/v1.128.0/downloads/glab_1.128.0_linux_${arch}.tar.gz" -o /tmp/glab.tar.gz; \
  echo "$checksum  /tmp/glab.tar.gz" | sha256sum -c -; \
  tar -xzf /tmp/glab.tar.gz -C /usr/local bin/glab; \
  rm /tmp/glab.tar.gz

# Docker's repository supplies the current stable Engine, containerd and Compose.
# No guest network manager: the runtime owns network setup and DNS.
RUN curl -fsSL https://download.docker.com/linux/debian/gpg -o /usr/share/keyrings/docker.asc \
  && echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/docker.asc] https://download.docker.com/linux/debian trixie stable" > /etc/apt/sources.list.d/docker.list \
  && apt-get update \
  && apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-compose-plugin \
  && rm -rf /var/lib/apt/lists/*

# The stable apt repository trails the selected Buildx release. Install only the
# verified upstream plugin, in Docker's standard system-wide discovery directory.
ARG BUILDX_VERSION=0.38.2
ARG BUILDX_SHA256_AMD64=7992ec09413b80ff57ba4e081f56fc833d7bac1d5e71143c6c809e7e6065f6d6
ARG BUILDX_SHA256_ARM64=46c0f334772de3cb0b341cc415caf7339fb5cfc8b8438ebcb5a10e7f23800d36
# Platform selection: only reviewed amd64 and arm64 Buildx binaries are supported.
RUN set -eu; \
  arch="$(dpkg --print-architecture)"; \
  case "$arch" in \
    amd64) checksum="$BUILDX_SHA256_AMD64" ;; \
    arm64) checksum="$BUILDX_SHA256_ARM64" ;; \
    *) echo "Unsupported Buildx architecture: $arch" >&2; exit 1 ;; \
  esac; \
  curl -fsSL "https://github.com/docker/buildx/releases/download/v${BUILDX_VERSION}/buildx-v${BUILDX_VERSION}.linux-${arch}" -o /tmp/docker-buildx; \
  echo "$checksum  /tmp/docker-buildx" | sha256sum -c -; \
  install -Dm755 /tmp/docker-buildx /usr/local/lib/docker/cli-plugins/docker-buildx; \
  rm /tmp/docker-buildx; \
  docker buildx version

# Every shell the hub's terminal list can name — fish, zsh, bash, nu, sh — so a
# sandboxed terminal runs the operator's first choice rather than falling
# through to sh. fish, zsh and starship come from Debian's apt repository
# above. nushell is not in Debian: its upstream musl release is pinned by
# version and checksum, one per architecture, and lands where the others do.
ARG NU_VERSION=0.116.1
ARG NU_SHA256_AMD64=13ef75df08df30f8d7b031df538e82a52c6e74ce839b1a9091c3a3f1969c3742
ARG NU_SHA256_ARM64=b103770c00bf322c409caa007aad44882d1cc5d24d82f719f877812ac33d6ad1
RUN case "$(dpkg --print-architecture)" in \
      amd64) triple=x86_64-unknown-linux-musl; sha="$NU_SHA256_AMD64" ;; \
      arm64) triple=aarch64-unknown-linux-musl; sha="$NU_SHA256_ARM64" ;; \
      *) echo "no nushell release for $(dpkg --print-architecture)" >&2; exit 1 ;; \
    esac \
  && archive="nu-$NU_VERSION-$triple.tar.gz" \
  && curl -fsSL "https://github.com/nushell/nushell/releases/download/$NU_VERSION/$archive" -o "/tmp/$archive" \
  && echo "$sha  /tmp/$archive" | sha256sum -c - \
  && tar -xzf "/tmp/$archive" -C /tmp \
  && install -m 0755 "/tmp/nu-$NU_VERSION-$triple/nu" /usr/local/bin/nu \
  && rm -rf "/tmp/$archive" "/tmp/nu-$NU_VERSION-$triple"

# The harness binaries land on the system PATH, installed once as root, so
# they are the image's and not any one user's — a home-relative install would
# vanish under the non-root user preparation actually runs as.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN curl -fsSL https://claude.ai/install.sh | bash \
  && install -m 0755 /root/.local/bin/claude /usr/local/bin/claude \
  && rm -rf /root/.local /root/.claude* \
  && test "$(opencode --version)" = "opencode v2.2.6"

# rootfs carries /etc/skel too, so it lands before the user below is created.
COPY packaging/sandbox-image/rootfs/ /
COPY packaging/sandbox-image/VERSION /etc/distributed-sandbox/base-version
# The distributed-sbx prompt, /etc/starship.toml, in every shell but sh. Each
# interactive shell names the config and sources starship's init from its own
# system rc: fish from /etc/fish/conf.d, bash and zsh from the lines appended
# here — Debian's /etc/zsh/zprofile is comments only, so zsh never sees what
# /etc/profile would export. nushell autoloads whatever sits beside its binary
# under share/nushell/vendor/autoload, so its init is generated there once, at
# build, with the config path set inside it.
RUN printf '\n# The distributed-sbx prompt and checkout environment.\nexport STARSHIP_CONFIG=/etc/starship.toml\neval "$(starship init bash)"\neval "$(direnv hook bash)"\n' >> /etc/bash.bashrc \
  && printf '\n# The distributed-sbx prompt and checkout environment.\nexport STARSHIP_CONFIG=/etc/starship.toml\neval "$(starship init zsh)"\neval "$(direnv hook zsh)"\n' >> /etc/zsh/zshrc \
  && mkdir -p /usr/local/share/nushell/vendor/autoload \
  && { printf '$env.STARSHIP_CONFIG = "/etc/starship.toml"\n'; starship init nu; } \
    > /usr/local/share/nushell/vendor/autoload/starship.nu \
  && chmod 0755 /usr/local/libexec/distributed-* \
  && ln -sfn /run /var/run \
  && systemctl mask ssh.service ssh.socket docker.service docker.socket containerd.service systemd-networkd.service systemd-networkd.socket systemd-networkd-wait-online.service \
  && systemctl set-default multi-user.target

# What this build resolved, recorded where a shell inside the guest can read
# it back. The publish workflow reads the same file into the OCI labels.
# Each harness answers for itself here — a binary that installed but cannot
# run fails the build now, not a guest terminal later — and an empty answer is
# a failed build too.
#
# Each answer is captured whole and its first line read off it, rather than
# piped into `head -1`. Under the pipefail SHELL above that pipeline reports
# its own writer's death: head leaves as soon as it has the line and closes the
# pipe, a harness still writing dies of SIGPIPE, and pipefail fails the image
# build over a version string the harness printed perfectly well.
#
# `read` also trims whitespace around the line, which `head -1` did not. That
# is wanted here rather than tolerated: this file becomes OCI labels, and a
# label is not the place to carry a harness's padding.
#
# Hoisting gh out of the `echo` is the one behaviour change here. Inside
# `echo "gh=$(gh --version | head -1)"` its exit status reached nothing, so a
# gh that could not run wrote `gh=` and the build went green — the failure the
# comment above says this block exists to catch, in the one binary on the
# contract it was not catching it for. In the chain it fails the build.
RUN mkdir -p /etc/distributed-sandbox \
  && claude_answer="$(claude --version)" \
  && opencode_answer="$(opencode --version)" \
  && gh_answer="$(gh --version)" \
  && glab_answer="$(glab --version)" \
  && buildx_answer="$(docker buildx version)" \
  && fish_answer="$(fish --version)" \
  && zsh_answer="$(zsh --version)" \
  && nu_answer="$(nu --version)" \
  && starship_answer="$(starship --version)" \
  && ssh_answer="$(ssh -V 2>&1)" \
  && bwrap_answer="$(bwrap --version)" \
  && read -r claude_version <<<"$claude_answer" \
  && read -r opencode_version <<<"$opencode_answer" \
  && read -r gh_version <<<"$gh_answer" \
  && read -r glab_version <<<"$glab_answer" \
  && read -r starship_version <<<"$starship_answer" \
  && test -n "$claude_version" && test -n "$opencode_version" \
  && test -n "$glab_version" \
  && test -n "$fish_answer" && test -n "$zsh_answer" && test -n "$nu_answer" && test -n "$starship_version" \
  && { \
    echo "claude-code=$claude_version"; \
    echo "opencode=$opencode_version"; \
    echo "gh=$gh_version"; \
    echo "glab=$glab_version"; \
    echo "docker-buildx-plugin=$buildx_answer"; \
    echo "git=$(git --version)"; \
    echo "openssh=$ssh_answer"; \
    echo "bubblewrap=$bwrap_answer"; \
    echo "direnv=$(direnv version)"; \
    echo "fish=$fish_answer"; \
    echo "zsh=$zsh_answer"; \
    echo "nushell=$nu_answer"; \
    echo "starship=$starship_version"; \
    dpkg-query -W -f='${Package}=${Version}\n' openssh-server systemd docker-ce docker-ce-cli containerd.io docker-compose-plugin; \
  } > /etc/distributed-sandbox/versions \
  && cat /etc/distributed-sandbox/versions

# Every installed Debian package with the source package and version it was
# built from: what the source of a published image is fetched by
# (packaging/sandbox-image/README.md, Licences and source).
RUN dpkg-query -W -f='${binary:Package}\t${Version}\t${source:Package}\t${source:Version}\n' \
  > /etc/distributed-sandbox/packages

# The licence texts of the tools downloaded above outside apt, at their pinned
# versions, from packaging/sandbox-image/third-party-notices/: one file and one
# line per tool. check.sh fails when one of them has no entry.
COPY packaging/sandbox-image/third-party-notices/ /tmp/third-party-notices/
RUN { \
    echo 'Third-party software downloaded into the distributed-sandbox image outside apt'; \
    cat /tmp/third-party-notices/opencode; \
    cat /tmp/third-party-notices/glab; \
    cat /tmp/third-party-notices/docker-buildx; \
    cat /tmp/third-party-notices/nushell; \
  } > /etc/distributed-sandbox/THIRD_PARTY_NOTICES \
  && rm -r /tmp/third-party-notices

# The non-root user the contract's home-rooted preparation depends on. 1000,
# because it is the uid the runtime's own images use and nothing about this
# image should be the first to differ.
#
# useradd leaves the shadow password field as `!`, which sshd treats as a locked account and
# refuses even for public-key login when it runs without PAM. `*` means no usable password
# and not locked: key login works, password login stays impossible.
RUN useradd --create-home --uid 1000 --shell /bin/bash --groups docker --password '*' agent
USER agent
WORKDIR /home/agent

# The licence of distributed-sbx's own files in this image. The Debian packages
# and the tools installed above keep their own licences, the downloaded tools'
# texts in /etc/distributed-sandbox/THIRD_PARTY_NOTICES (README.md, Licences and
# source). The repository's licence change edits this value and the same
# label in packaging/docker/hubd.Dockerfile.
LABEL org.opencontainers.image.licenses="LicenseRef-Proprietary" \
  org.opencontainers.image.source="https://github.com/SvenAndBits/distributed-sbx"
