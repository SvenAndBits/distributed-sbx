#!/usr/bin/env bash
# Run on each native architecture before publishing or accepting a recipe change.
set -euo pipefail
candidate="${1:?usage: check.sh <candidate-image>}"
docker run --rm -i "$candidate" bash -seuo pipefail <<'CHECK'
for tool in sh bash fish zsh nu starship direnv git gh glab ssh sshd bwrap ssh-keygen ssh-agent ssh-add less file nano rg jq ip ss ping dig nslookup zip unzip; do
  command -v "$tool" >/dev/null
done
test "$(id -u)" != 0
test -w "$HOME"
[[ " $(id -Gn) " == *' docker '* ]]
for tool in distributed-init distributed-docker-storage distributed-docker-root distributed-docker-check; do
  bash -n "/usr/local/libexec/$tool"
done
test "$(readlink -f /var/run)" = /run
grep -qx 'version = 3' /etc/containerd/config.toml
for unit in docker.service docker.socket containerd.service; do
  test "$(readlink "/etc/systemd/system/$unit")" = /dev/null
done
for unit in ssh.service ssh.socket; do
  test "$(readlink "/etc/systemd/system/$unit")" = /dev/null
done
# Host keys are generated per guest; one baked into the image would be shared by all of them.
if compgen -G '/etc/ssh/ssh_host_*' >/dev/null; then
  echo 'image carries an SSH host key' >&2
  exit 1
fi
# The default image ships no agent (ADR 0062): a project image installs its own.
for agent in claude opencode; do
  if command -v "$agent" >/dev/null; then
    echo "image carries $agent on PATH" >&2
    exit 1
  fi
done
glab_version="$(glab --version)"
# Version handling: GitLab preparation and placeholder proofs use this CLI baseline.
[[ "$glab_version" == "glab 1.128.0 "* ]]
buildx_version="$(docker buildx version)"
# Version handling: use the verified upstream plugin, not the older apt package.
[[ "$buildx_version" == "github.com/docker/buildx v0.38.2 "* ]]
# Version handling: shell integration must run with the selected Nushell release.
test "$(nu --version)" = 0.116.1
git_version="$(git --version)"
git_version="${git_version#git version }"
ssh_version="$(ssh -V 2>&1)"
ssh_version="${ssh_version#OpenSSH_}"
ssh_version="${ssh_version%% *}"
ssh_version="${ssh_version%%p*}"
# Defend the image userland: older OpenSSH cannot satisfy the managed-agent proof.
dpkg --compare-versions "$git_version" ge 2.34
dpkg --compare-versions "$ssh_version" ge 9.9
sshd_version="$(sshd -V 2>&1 || true)"
sshd_version="${sshd_version#OpenSSH_}"
sshd_version="${sshd_version%% *}"
sshd_version="${sshd_version%%p*}"
dpkg --compare-versions "$sshd_version" ge 9.9
cat /etc/distributed-sandbox/versions
# The versions file becomes OCI labels: one line per component.
duplicates="$(cut -d= -f1 /etc/distributed-sandbox/versions | sort | uniq -d)"
if [ -n "$duplicates" ]; then
  echo "versions file lists a component more than once: $duplicates" >&2
  exit 1
fi
# Every installed Debian package with its source package and version, which is
# what the source of a published image is fetched by (README.md, Licences and
# source).
if [ "$(cut -f1 /etc/distributed-sandbox/packages)" != "$(dpkg-query -W -f='${binary:Package}\n')" ]; then
  echo '/etc/distributed-sandbox/packages differs from the installed Debian packages' >&2
  exit 1
fi
if awk -F'\t' 'NF != 4 || $3 == "" || $4 == ""' /etc/distributed-sandbox/packages | grep -q .; then
  echo 'packages manifest has a line without a source package and version' >&2
  exit 1
fi
# The licence text of every tool downloaded outside apt, at the version this
# check expects above (README.md, Licences and source).
notice() {
  if ! grep -qxF "$1" /etc/distributed-sandbox/THIRD_PARTY_NOTICES; then
    echo "/etc/distributed-sandbox/THIRD_PARTY_NOTICES has no entry for $1" >&2
    exit 1
  fi
}
notice 'glab 1.128.0'
notice 'docker-buildx 0.38.2'
notice 'nushell 0.116.1'
# The licence of distributed-sbx's own files, beside the notices.
if ! grep -q 'GNU AFFERO GENERAL PUBLIC LICENSE' /etc/distributed-sandbox/LICENSE 2>/dev/null; then
  echo '/etc/distributed-sandbox/LICENSE is not the AGPL-3.0 text' >&2
  exit 1
fi
# The image's prompt: the file is there, starship 1.22 renders it without a
# warning (a missing file is silently the stock prompt, so the file is asked
# for by name), and a login shell of each kind draws it on a real PTY —
# `script` gives one; -c never would, and zsh's new-user wizard only shows up
# on a terminal. The directory segment's background, color_bg2, is the byte
# sequence that proves the image's config and not starship's default was drawn.
# sh has no prompt of its own and is not asked.
test -f /etc/starship.toml
test -z "$(STARSHIP_CONFIG=/etc/starship.toml starship prompt 2>&1 >/dev/null)"
directory_segment='48;2;43;90;77'
for shell in bash zsh fish; do
  drawn="$(printf 'exit\n' | timeout 30 script -qec "$shell -l" /dev/null)"
  case "$drawn" in
    *zsh-newuser-install*) echo "$shell -l opened zsh's new-user wizard" >&2; exit 1 ;;
  esac
  case "$drawn" in
    *"$directory_segment"*) ;;
    *) echo "$shell -l did not draw the distributed-sbx prompt" >&2; exit 1 ;;
  esac
done
# nushell's line editor asks the terminal where the cursor is and waits for an
# answer `script` never gives, so it is asked from inside its REPL instead: -e
# enters one and loads the vendor autoload that -c never does. starship then
# renders with the environment nu set up.
case "$(nu -l -e 'starship prompt | print; exit')" in
  *"$directory_segment"*) ;;
  *) echo 'nu -l did not set up the distributed-sbx prompt' >&2; exit 1 ;;
esac

work=$(mktemp -d)
eval "$(ssh-agent -s)"
trap 'ssh-agent -k; rm -rf "$work"' EXIT
# Exercise the utility baseline as the image's non-root user, without relying on
# external network access. Service/VM proofs are not needed for userland tools.
less --version
nano --version
ping -V
dig -v
nslookup -version
ip -o link show lo
ss -lnt
printf '{"sandbox":"utility-proof"}\n' > "$work/utility.json"
test "$(jq -r .sandbox "$work/utility.json")" = utility-proof
rg --fixed-strings 'utility-proof' "$work/utility.json"
test "$(file --brief --mime-type "$work/utility.json")" = application/json
zip -j "$work/utility.zip" "$work/utility.json"
unzip -p "$work/utility.zip" utility.json > "$work/utility-restored.json"
cmp "$work/utility.json" "$work/utility-restored.json"
# Real interactive shells must load an approved checkout after changing directory.
# Separate prompt lines matter: direnv runs between cd and the assertion.
mkdir -p "$work/checkout/bin"
printf 'export DISTRIBUTED_DIRENV_PROOF=approved-checkout\nexport PATH="$PWD/bin:$PATH"\n' > "$work/checkout/.envrc"
direnv allow "$work/checkout"
test -z "${DISTRIBUTED_DIRENV_PROOF-}"
for shell in bash zsh fish; do
  loaded="$(printf 'cd %s\nprintf "DIRENV_PROOF=%%s" "$DISTRIBUTED_DIRENV_PROOF"\nexit\n' "$work/checkout" \
    | timeout 30 script -qec "$shell -l" /dev/null)"
  case "$loaded" in
    *DIRENV_PROOF=approved-checkout*) ;;
    *) echo "$shell -l did not load the approved checkout environment" >&2; exit 1 ;;
  esac
done
# -e enters nu's REPL. Its real PWD and pre_prompt hooks run before the line
# editor asks for a cursor position. exec propagates the assertion's exit status
# directly (nu 0.115.1 does not support exit inside a hook closure).
cat > "$work/config.nu" <<'NU_CONFIG'
$env.config.hooks.env_change.PWD = [{|| $env.DISTRIBUTED_USER_HOOK = "preserved" }]
$env.config.hooks.pre_prompt ++= [{||
  if ($env.DISTRIBUTED_DIRENV_PROOF? != "approved-checkout") or ($env.DISTRIBUTED_USER_HOOK? != "preserved") {
    print --stderr "nu did not load the checkout environment and preserve the user hook"
    exec false
  }
  if (($env.PATH | describe) != "list<string>") or (($env.PATH | first) != ($env.PWD | path join "bin")) {
    print --stderr "nu PATH is not a list"
    exec false
  }
  exec true
}]
NU_CONFIG
timeout 30 script -qec "nu -l --config '$work/config.nu' -e \"cd '$work/checkout'\"" /dev/null < /dev/null
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
for algorithm in ed25519 rsa; do
  directory="$work/$algorithm"
  mkdir "$directory"
  ssh-keygen -q -t "$algorithm" -N '' -f "$directory/key"
  ssh-add "$directory/key"
  # Only the public identity stays on disk: SSHSIG must reach the agent.
  rm "$directory/key"
  printf 'proof@example.test %s\n' "$(cat "$directory/key.pub")" > "$directory/allowed"
  printf 'image SSHSIG proof\n' > "$directory/message"
  ssh-keygen -Y sign -f "$directory/key.pub" -n git "$directory/message"
  ssh-keygen -Y verify -f "$directory/allowed" -I proof@example.test -n git \
    -s "$directory/message.sig" < "$directory/message"
  git -C "$directory" init -q
  git -C "$directory" -c user.name=Proof -c user.email=proof@example.test \
    -c gpg.format=ssh -c user.signingkey="$directory/key.pub" \
    -c commit.gpgsign=true commit --allow-empty -m 'image signing proof'
  git -C "$directory" -c gpg.ssh.allowedSignersFile="$directory/allowed" verify-commit HEAD
done
CHECK
# The node's own contract script, the single source of the managed contract,
# run against the real candidate as the node runs it: guest root.
docker run --rm --user root -i "$candidate" bash -s < daemon/sandbox/vm/managed_contract.sh
docker run --rm --user root -i "$candidate" bash -seuo pipefail <<'ROOT_CHECK'
# Defend the disk contract: no mounts must be a hard failure, never root storage.
if /usr/local/libexec/distributed-docker-storage; then
  echo 'storage guard accepted an image with no attached disks' >&2
  exit 1
fi
# A locked shadow entry (`!` or `!!`) makes sshd refuse key login when it runs without PAM; the
# image user's field is `*` (no password, not locked).
agent_hash="$(getent shadow agent | cut -d: -f2)"
test -n "$agent_hash"
case "$agent_hash" in
  '!'*) echo "agent's shadow entry is locked" >&2; exit 1 ;;
esac
systemctl --root=/ unmask docker.service docker.socket containerd.service
systemd-analyze verify docker.service docker.socket containerd.service distributed-docker-storage.service
ROOT_CHECK
# The licence and source labels (README.md, Licences and source).
test "$(docker inspect -f '{{index .Config.Labels "org.opencontainers.image.source"}}' "$candidate")" = \
  https://github.com/SvenAndBits/distributed-sbx
test "$(docker inspect -f '{{index .Config.Labels "org.opencontainers.image.licenses"}}' "$candidate")" = \
  AGPL-3.0-only
