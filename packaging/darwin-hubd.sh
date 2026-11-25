#!/usr/bin/env bash
# Build the macOS hub daemon against the native Keychain.
#
# The hub needs cgo for native Keychain access. On macOS it
# roots its data encryption key in a key generated inside the login
# Keychain, and it reaches the Keychain through cgo against the Security
# framework. `hubd/store/crypt/keychain_darwin.go` is compiled only under
# `darwin && cgo`; every other build compiles `keychain_stub.go`, whose
# OpenKeychainProvider refuses at construction.
#
# That refusal is fatal at startup — `resolveCipher` turns it into "load the
# encryption key: open the login Keychain: ...". So a darwin hub built the way
# the rest of the tarballs are built is a hub that cannot boot at all, which is
# exactly what shipped in v5.0.0 and v5.1.0: the Homebrew formula installs that
# tarball, and `brew services start distributed-hubd` on a Mac has been dying on
# the first line since encryption became mandatory.
#
# So this runs on a Mac, with cgo on, and the binaries it produces are handed to
# `packaging/tarballs.sh`, which refuses to invent them itself.
#
# Run from the repository root, or through `make darwin-hubd`.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
out="${OUT:-dist/darwin-hubd}"

if [ "$(uname -s)" != "Darwin" ]; then
	echo "darwin-hubd.sh builds with cgo against the Security framework, so it runs on a Mac." >&2
	echo "It is a Mac's job precisely because this is the binary that cannot be cross-compiled." >&2
	exit 1
fi

# The platform's own clang, not whatever is first on PATH. Inside devbox that is
# nix's, and a binary linked by it carries /nix/store paths that exist on the
# build machine and nowhere else — the same failure `packaging/app.sh` guards
# the desktop app against, for the same reason. The verification below asks the
# binary rather than trusting this line.
export CC=/usr/bin/clang

# All Mac components require macOS 26 (IDL 0072). Pin the native deployment
# target so the build machine's SDK does not silently change that minimum.
export MACOSX_DEPLOYMENT_TARGET=26.0

rm -rf "$out"
mkdir -p "$out"

for arch in arm64 amd64; do
	binary="$out/distributed-hubd_darwin_$arch"

	# What clang calls the architecture GOARCH just named. An arm64 Mac builds
	# the x86_64 half through clang's own cross support, which is why both come
	# off one runner.
	#
	# A `case` rather than an associative array: this script runs on macOS, whose
	# /bin/bash is 3.2, where `declare -A` is a hard error.
	case "$arch" in
	arm64) carch=arm64 ;;
	amd64) carch=x86_64 ;;
	*)
		echo "no clang name for GOARCH $arch" >&2
		exit 1
		;;
	esac

	# -trimpath and the ldflags match tarballs.sh exactly: these binaries land in
	# the same archives, under the same names, and differ only in how they reach
	# the Keychain.
	CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
		CGO_CFLAGS="-arch $carch" CGO_LDFLAGS="-arch $carch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$binary" ./hubd/cmd/distributed-hubd

	packaging/darwin-hubd-verify.sh "$binary" "$arch"
done

ls -1 "$out"
