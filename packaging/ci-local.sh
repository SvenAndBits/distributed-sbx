#!/usr/bin/env bash
# Run what the ci.yml job runs — `make setup`, `make ci`, the clean-checkout
# check — for this worktree inside an Ubuntu container sized like a private
# GitHub-hosted runner (2 CPU, 7 GB). macOS cannot pass `make ci`, so this is
# how a Mac runs CI's checks.
#
# Usage: packaging/ci-local.sh [make target ...]   (default: ci)
#
# The tree goes into the container as a tar stream of tracked and untracked,
# not ignored, files, so nothing the run builds lands in the host worktree.
# Named Docker volumes keep the Nix store, Go caches and pnpm store between
# runs; `docker volume rm` them to start cold.
set -euo pipefail

root="$(git rev-parse --show-toplevel)"
cd "$root"

image=distributed-ci-local:ubuntu-24.04
targets=("${@:-ci}")

# The image: Ubuntu, single-user Nix and the devbox launcher, run as an
# unprivileged user as on a hosted runner. The cache directories exist in the
# image so Docker seeds each empty named volume with the runner user's ownership.
docker build --quiet --tag "$image" - >/dev/null <<'DOCKERFILE'
FROM ubuntu:24.04
RUN apt-get update -qq && apt-get install -y -qq --no-install-recommends \
      curl ca-certificates xz-utils git sudo bash procps build-essential python3 \
      fontconfig fonts-liberation fonts-dejavu-core xvfb \
      libgtk-3-0t64 libnss3 libasound2t64 libgbm1 openssh-client unzip zstd \
    && rm -rf /var/lib/apt/lists/*
RUN mkdir -p /etc/nix \
    && printf 'build-users-group =\nsandbox = false\nexperimental-features = nix-command flakes\nfilter-syscalls = false\n' > /etc/nix/nix.conf
RUN useradd -m -s /bin/bash runner \
    && echo 'runner ALL=(ALL) NOPASSWD:ALL' > /etc/sudoers.d/runner \
    && install -d -o runner -g runner /nix
RUN curl -fsSL https://get.jetify.com/devbox -o /tmp/devbox.sh \
    && FORCE=1 bash /tmp/devbox.sh && chmod 0755 /usr/local/bin/devbox && rm /tmp/devbox.sh
USER runner
ENV USER=runner HOME=/home/runner DEVBOX_USE_VERSION=0.19.0 \
    PATH=/home/runner/.nix-profile/bin:/usr/local/bin:/usr/bin:/bin
RUN curl -fsSL https://releases.nixos.org/nix/nix-2.35.4/install -o /tmp/nix-install.sh \
    && sh /tmp/nix-install.sh --no-daemon && rm /tmp/nix-install.sh
RUN mkdir -p /home/runner/.cache/go-build /home/runner/go /home/runner/.local/share/pnpm /home/runner/work
WORKDIR /home/runner/work
DOCKERFILE

# Inside the container: unpack, commit the tree so the build has a revision to
# stamp, then the job.
# Single quotes on purpose: the container's shell expands this script.
# shellcheck disable=SC2016
inner='
set -euo pipefail
tar -xf -
git init -q --initial-branch=chore/ci-validation
git add -A
git -c user.name=ci-local -c user.email=ci-local@example.invalid commit -q -m "ci-local snapshot"
devbox install
devbox run -- make setup
start=$(date +%s)
status=0
devbox run -- make "$@" || status=$?
echo "ci-local: make $* finished with status $status after $(( $(date +%s) - start ))s"
if [ "$status" -ne 0 ]; then exit "$status"; fi
bash packaging/clean-worktree.sh
'

# Tracked and untracked files that exist; deleted tracked files are skipped.
# macOS tar would otherwise add AppleDouble files and extended attributes.
tar_flags=()
if [ "$(uname -s)" = Darwin ]; then
	tar_flags=(--no-xattrs --no-mac-metadata)
fi
git ls-files -z --cached --others --exclude-standard \
  | while IFS= read -r -d '' path; do
      if [ -e "$path" ]; then printf '%s\0' "$path"; fi
    done \
  | COPYFILE_DISABLE=1 tar "${tar_flags[@]}" --null -T - -cf - \
  | docker run --rm -i --init --cpus 2 --memory 7g --shm-size 2g \
      --env CI=true --env GO_TEST_FLAGS=-count=1 --env RACE=0 \
      --volume distributed-ci-local-nix:/nix \
      --volume distributed-ci-local-gocache:/home/runner/.cache/go-build \
      --volume distributed-ci-local-gopath:/home/runner/go \
      --volume distributed-ci-local-pnpm:/home/runner/.local/share/pnpm \
      "$image" bash -c "$inner" ci-local "${targets[@]}"
