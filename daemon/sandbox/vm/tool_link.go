package vm

// guestToolLinkScript exposes a read-only guest tool through the conventional
// local command directory. Login shells rebuild PATH, so an image ENV alone
// cannot make a mounted binary available to terminals and harness subprocesses.
// The caller runs this as guest root; the harness installer still runs as the
// image user. `$0` is the tool's name, for the messages; the arguments are the
// mounted executable and its command link.
//
// The vault CLI, browser helper and Docker credential helper share it. Their
// command names must resolve from a login shell's PATH.
const guestToolLinkScript = `set -eu
source=$1
target=$2
# Defend the installed guest layer: a missing or non-executable tool is an error.
if [ ! -x "$source" ]; then
  printf 'the mounted %s executable is unavailable\n' "$0" >&2
  exit 1
fi
# Defend user disk state: only our existing link is safe to retain.
if [ -L "$target" ] && [ "$(readlink "$target")" = "$source" ]; then
  exit 0
fi
if [ -e "$target" ] || [ -L "$target" ]; then
  printf 'the %s command path is occupied: %s\n' "$0" "$target" >&2
  exit 1
fi
mkdir -p "${target%/*}"
ln -s "$source" "$target"
`

const guestVaultCommand = "/usr/local/bin/distributed-vault"

const guestBrowserCommand = "/usr/local/bin/distributed-browser"

// guestDockerCredentialCommand is where Docker finds the helper. The Docker CLI
// resolves a `credHelpers` value by execing `docker-credential-<value>` off the
// PATH, so the link's basename is part of the contract, not a preference.
const guestDockerCredentialCommand = "/usr/local/bin/docker-credential-distributed"
