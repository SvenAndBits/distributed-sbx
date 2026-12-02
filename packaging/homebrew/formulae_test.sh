#!/usr/bin/env bash

set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
node_formula="$root/packaging/homebrew/distributed-node.rb.in"

# The Mac support minimum covers every component, including the pure-Go doctor.
for name in distributed distributed-node distributed-hubd distributed-doctor distributed-claude-desktop; do
  if ! grep -Fxq '  depends_on macos: :tahoe' "$root/packaging/homebrew/$name.rb.in"; then
    echo "$name must require macOS 26 or later" >&2
    exit 1
  fi
done

# Every archive carries the third-party notices of its binaries (IDL 0115); a
# formula that leaves them in the build directory drops them on install.
for name in distributed-node distributed-hubd distributed-doctor distributed-claude-desktop; do
  if ! grep -Fxq '    doc.install "THIRD_PARTY_NOTICES"' "$root/packaging/homebrew/$name.rb.in"; then
    echo "$name's Homebrew formula must install THIRD_PARTY_NOTICES" >&2
    exit 1
  fi
done

# Homebrew services run under launchd rather than the operator's shell. Without
# an explicit UTF-8 locale, terminal programs can decode UTF-8 as MacRoman and
# turn an em dash into "‚Äî" before it ever reaches the browser.
if ! grep -Eq '^[[:space:]]+LANG:[[:space:]]+"en_US.UTF-8",?$' "$node_formula"; then
  echo "distributed-node's Homebrew service must set a UTF-8 locale" >&2
  exit 1
fi

# The node stops its sandbox VMs before it exits; launchd must wait for that
# longer than its 20-second default (docs/idl/0112). The key is guarded:
# Homebrew older than 6.0.13 has no stop_timeout and raises NoMethodError.
if ! grep -Eq '^[[:space:]]+stop_timeout 30 if respond_to\?\(:stop_timeout\)$' "$node_formula"; then
  echo "distributed-node's Homebrew service must set stop_timeout 30 where Homebrew supports it" >&2
  exit 1
fi

# Each daemon's service reads the user-scope environment file `setup` writes —
# setup.Host.EnvPath names the same path — so its configuration survives the
# release that replaces the formula.
for pair in distributed-node:node.env distributed-hubd:hubd.env; do
  name=${pair%%:*}
  env_file=${pair#*:}
  formula="$root/packaging/homebrew/$name.rb.in"
  if ! grep -Fq "run [opt_bin/\"$name\", \"serve\", \"--env-file\", \"#{Dir.home}/.config/distributed/$env_file\"]" "$formula"; then
    echo "$name's Homebrew service must run serve --env-file ~/.config/distributed/$env_file" >&2
    exit 1
  fi
  if grep -q "DISTRIBUTED_" <(sed -n '/service do/,/^  end/p' "$formula"); then
    echo "$name's Homebrew service must not set DISTRIBUTED_* itself: launchd's would win over the env file" >&2
    exit 1
  fi
done

# The node's tarball carries its vault CLI and guest OpenCode
# login plugin too. Installing only the node would leave those capabilities
# missing while the daemon itself still starts, serves and enrols.
for file in distributed-vault share; do
  if ! grep -Fq "libexec.install \"$file\"" "$node_formula"; then
    echo "distributed-node's Homebrew formula does not install $file" >&2
    echo "The tarball carries it beside the binary and the node resolves it there." >&2
    exit 1
  fi
done

# A node runs every topic in a microVM, and the sandbox runtime has no Intel
# macOS build, so the node formula is Apple Silicon only.
if ! grep -Fxq '  depends_on arch: :arm64' "$node_formula" || grep -Eq 'on_intel|darwin_amd64|SHA_DARWIN_AMD64' "$node_formula"; then
  echo "distributed-node's Homebrew formula must be Apple Silicon only" >&2
  exit 1
fi

# The doctor's formula must not grow a service block.
#
# It is a command an operator runs, not a daemon Homebrew keeps alive, and the
# package, the .deb and the tap README all say so. A `service do` added here
# would start something on every Mac that installs it, and nothing else in this
# repository would notice.
doctor_formula="$root/packaging/homebrew/distributed-doctor.rb.in"
if grep -q "service do" "$doctor_formula"; then
  echo "distributed-doctor is not a daemon and must declare no Homebrew service" >&2
  exit 1
fi

# The Claude Desktop helper's service is `sync`, run as the operator: it writes
# the operator's ~/.claude/settings.json and ~/.ssh/config.
helper_formula="$root/packaging/homebrew/distributed-claude-desktop.rb.in"
if ! grep -Fq 'run [opt_bin/"distributed-claude-desktop", "sync"]' "$helper_formula"; then
  echo "distributed-claude-desktop's Homebrew service must run sync" >&2
  exit 1
fi
if grep -q "require_root" "$helper_formula"; then
  echo "distributed-claude-desktop's Homebrew service must run as the operator, not root" >&2
  exit 1
fi
