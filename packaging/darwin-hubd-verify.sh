#!/usr/bin/env bash
# Verify cgo and native library paths for macOS Keychain-enabled binaries.
#
# The bug this exists to catch is invisible. A hub cross-compiled for darwin
# with CGO_ENABLED=0 is a perfectly good Mach-O binary of the right
# architecture. It installs from Homebrew, prints its version, and then dies on
# the first line of `serve`, because the Keychain provider compiled into it is
# the stub from `keychain_stub.go` and `resolveCipher` treats its refusal as
# fatal. Two releases shipped that way.
#
# It is worth saying what does NOT tell the two apart, because both look like
# they should. The framework paths are no use: a Go binary for darwin declares
# CoreFoundation and Security as load commands whether or not cgo was on — the
# runtime loads them itself — so `otool -L` prints the same four dylibs for a
# real hub and for a stub, and the strings are in the file either way. Measured
# on both, not assumed.
#
# What does answer it is the toolchain's own record. Go embeds the settings a
# binary was built with, `go version -m` reads them back, and CGO_ENABLED is one
# of them. Since `keychain_darwin.go` is gated on `darwin && cgo`, GOOS=darwin
# plus CGO_ENABLED=1 is exactly the condition under which the real provider was
# compiled. It is also pure Go tooling, so the Linux job that packages the
# tarballs can ask the same question of a binary a Mac built and sent it.
#
# Usage: darwin-hubd-verify.sh <binary> [expected-GOARCH]
set -euo pipefail

binary="${1:?usage: darwin-hubd-verify.sh <binary> [arch]}"
want_arch="${2:-}"

if [ ! -f "$binary" ]; then
	echo "$binary is not there" >&2
	exit 1
fi

echo "checking $binary reaches the login Keychain"

# The two tools this asks, named rather than looked up, so the regression test
# can put its own in front of them. A stub earlier on PATH is not enough while
# BASH_ENV re-prepends the toolchain: the CI image points BASH_ENV at devbox's
# shellenv, which runs inside every bash it starts — this script included — and
# the real `go` then wins whatever the caller put first. Clearing BASH_ENV is
# the other way out; a named tool is the seam here.
go_tool="${DARWIN_HUBD_VERIFY_GO:-go}"
otool_tool="${DARWIN_HUBD_VERIFY_OTOOL:-otool}"

# One read of the build record; every question below is asked of this.
if ! command -v "$go_tool" >/dev/null; then
	echo "go is not on PATH, and the build record is what this reads." >&2
	exit 1
fi

if ! settings=$("$go_tool" version -m "$binary" 2>&1); then
	echo "$binary is not a Go binary the toolchain can read:" >&2
	printf '%s\n' "$settings" >&2
	exit 1
fi

setting() {
	printf '%s\n' "$settings" | awk -v key="$1" '$1 == "build" && $2 ~ "^" key "=" { sub(key "=", "", $2); print $2 }'
}

got_os=$(setting GOOS)
got_arch=$(setting GOARCH)
got_cgo=$(setting CGO_ENABLED)

echo "  built GOOS=$got_os GOARCH=$got_arch CGO_ENABLED=$got_cgo"

if [ "$got_os" != darwin ]; then
	echo "$binary was built for $got_os, not darwin." >&2
	exit 1
fi

if [ "$got_cgo" != 1 ]; then
	echo "$binary was built with CGO_ENABLED=$got_cgo, so its Keychain provider" >&2
	echo "is the stub from keychain_stub.go (hub) or claude_keychain_stub.go (node)." >&2
	echo "Build it with packaging/darwin-hubd.sh on a Mac," >&2
	echo "not with the CGO_ENABLED=0 cross-compile the other tarballs use." >&2
	exit 1
fi

if [ -n "$want_arch" ] && [ "$got_arch" != "$want_arch" ]; then
	echo "$binary is $got_arch, not the $want_arch it was asked for. The" >&2
	echo "cross-compile to the other architecture did not take: check that" >&2
	echo "CGO_CFLAGS and CGO_LDFLAGS carry -arch." >&2
	exit 1
fi

# A cgo binary is linked, so it can be bound to the machine that linked it —
# the trap packaging/app.sh guards the desktop app against, where a build inside
# devbox writes /nix/store paths no other Mac has. This asks the load commands
# only, because a Go binary built with nix's toolchain carries store paths in
# its embedded data (tzdata, mime types) whatever it was linked against, and
# searching the whole file would refuse every honest binary.
#
# It runs where the Mach-O tools are, which is the Mac that built it.
if command -v "$otool_tool" >/dev/null; then
	# Captured, then matched. Piped into `grep -q` this guard failed open: `-q`
	# exits at its first match and closes the pipe under otool, which then dies
	# of SIGPIPE, and `pipefail` turns that 141 into a false — "no /nix/store
	# here", the one answer this check exists to disbelieve. The more store
	# paths a binary carried, the earlier the match and the likelier the guard
	# waved it through.
	# Asked, rather than assumed: an otool that cannot read the binary used to
	# fall through to "no nix paths here" and print ok.
	if ! loads="$("$otool_tool" -L "$binary")"; then
		echo "otool could not read $binary, so nothing here knows what it links." >&2
		exit 1
	fi
	if grep -q '/nix/store' <<<"$loads"; then
		echo "$binary loads libraries from /nix/store, which no other Mac has:" >&2
		grep '/nix/store' <<<"$loads" >&2
		echo "it was linked with nix's clang; darwin-hubd.sh sets CC=/usr/bin/clang." >&2
		exit 1
	fi
fi

python3 packaging/macho-check.py "$binary" "$got_arch" --require-macos26

echo "  ok"
