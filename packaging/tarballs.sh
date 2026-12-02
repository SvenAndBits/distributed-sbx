#!/usr/bin/env bash
# Build the release tarballs: a binary archive per daemon, for the doctor and for
# the Claude Desktop helper, per platform. The web app ships inside the desktop
# app.
#
# This is what a release page holds and what a Homebrew formula downloads. The
# .deb is built by `packaging/debs.sh` and is a different shape of the same
# binaries; nothing here knows about it.
#
# Run from the repository root, or through `make tarball`.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
out="dist/tarballs"

# Linux for the machines nodes run on, macOS for the laptop an operator drives
# them from. Both architectures on both, because an Apple laptop and a
# Raspberry Pi are arm64 and everything else is not. Intel macOS gets the hub
# and the doctor but no node: a node runs every topic in a microVM, and the
# sandbox runtime has no Intel macOS build.
#
# PLATFORMS narrows it, the way SANDBOX_ARCHES below narrows which of them get a
# sandbox-capable node, and narrowing is announced. It is for a build that holds
# one platform's hand-ins and wants that platform's tarball out of them — and
# never for a release, which ships every platform it claims.
read -ra platforms <<<"${PLATFORMS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64}"
if [ -n "${PLATFORMS:-}" ]; then
	echo "NARROWED: PLATFORMS is ${PLATFORMS}."
	echo "NARROWED: this is not every platform a release ships, and must not be one."
fi

# The name of the archive, and the command inside it.
declare -A commands=(
	[distributed-node]=./daemon/cmd/distributed-node
	[distributed-hubd]=./hubd/cmd/distributed-hubd
	[distributed-doctor]=./doctor/cmd/distributed-doctor
	[distributed-claude-desktop]=./claudedesktop/cmd/distributed-claude-desktop
)

# What travels inside the node's tarball beside the node: the vault CLI and
# the guest OpenCode login plugin. A tarball is untarred onto a PATH by hand
# or by a Homebrew formula, and `sharedir.Dir` looks for
# `share/distributed` beside the binary for exactly this shape — the same way
# the sandbox runtime travels.
#
# The helpers are built here, per platform, because they are pure Go and static
# on every one of them. The plugin is handed in: it is esbuild's output over
# TypeScript, built once by `make plugins` and architecture-independent.
plugins="${PLUGIN_DIR:-bin/share/distributed}"

stage_node_support() {
	local os="$1" arch="$2" into="$3"

	# The vault CLI and sandbox guest tooling travel on the node's release schedule.
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$into/distributed-vault" ./vault/cmd/distributed-vault
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$into/distributed-fleet" ./fleet/cmd/distributed-fleet

	mkdir -p "$into/share/distributed/opencode-login"
	chmod 0755 "$into/share" "$into/share/distributed" "$into/share/distributed/opencode-login"
	for bundle in opencode-login/index.js opencode-login/package.json opencode-login/THIRD_PARTY_NOTICES.txt; do
		if [ ! -f "$plugins/$bundle" ]; then
			echo "$plugins/$bundle is missing, and this script will not bundle one." >&2
			echo "The guest OpenCode login plugin is esbuild's output over" >&2
			echo "daemon/sandbox/opencodelogin/src;" >&2
			echo "run 'make plugins', or point PLUGIN_DIR at what it produced." >&2
			exit 1
		fi
		install -m 0644 "$plugins/$bundle" "$into/share/distributed/$bundle"
	done
}

# The licence and notice texts of every Go module linked into the archive's
# binaries, read out of the binaries themselves: the command, and for the node
# the helpers that travel with it.
write_notices() {
	local name="$1" binaries=("$staged/$1")
	if [ "$name" = distributed-node ]; then
		binaries+=("$staged/distributed-vault" "$staged/distributed-fleet")
	fi
	packaging/third-party-notices.sh "$staged/THIRD_PARTY_NOTICES" "${binaries[@]}"
}

rm -rf "$out"
mkdir -p "$out"

staged="dist/staged-tarball"

# The doctor takes none of the exceptions below. It is pure Go on every platform
# — no cgo, no runtime beside it, no guest image — so it is cross-compiled here
# for all four and needs nothing handed in. That is the reason it can be the
# thing an operator installs first on a machine they are trying to fix.

# The one exception to "every platform, from here": the macOS hub. It reaches
# the login Keychain through cgo against the Security framework, so a
# CGO_ENABLED=0 cross-compile of it compiles the stub provider and produces a
# hub that installs cleanly and dies on the first line of `serve`.
# `packaging/darwin-hubd.sh` builds those two binaries on a Mac and leaves them
# here; this script will not invent them.
darwin_hubd="${DARWIN_HUBD_DIR:-dist/darwin-hubd}"

# PACKAGING_REHEARSAL=1 says this run is a check that the packaging still
# builds, not a release. That check runs on Linux, which cannot build the macOS
# hub at all, and without it the check would fail for a reason no change caused.
#
# So the rehearsal cross-compiles the macOS hub the old way and says out loud,
# twice, that what it produced cannot be shipped. This is a narrowing of what a
# green tick means, which is why it is named and printed. A release never sets
# it, and `packaging/darwin-hubd-verify.sh` refuses the result if it ever did.
rehearsal="${PACKAGING_REHEARSAL:-0}"

# The second exception, and the other place "static Go binary" stops being true:
# the sandbox-capable node, now on both Linux architectures and on Apple Silicon
# macOS. It is a cgo binary — the microsandbox SDK reaches its runtime through
# an FFI — so it is dynamically linked, built natively per platform, and built
# outside devbox against the machine's own system libraries. `packaging/sandbox-node.sh` builds one on a runner that has no nix on
# it; this script will not invent one either, for the same reason it will not
# invent the macOS hub. The rehearsal above covers it too: inside devbox the
# only node that can be produced is the untagged static one, and saying so is
# better than shipping a node bound to the builder.
sandbox_node="${SANDBOX_NODE_DIR:-dist/sandbox-node}"

# And the guest side of it: the raw read-only filesystem image mounted at
# /opt/distributed in every sandboxed topic's VM. Built by
# `packaging/guest-image.sh` — which, unlike the node, is safe to run inside
# devbox, since an ext4 image is data and carries nothing of its builder — and
# handed in here rather than built in the middle of the loop, so there is one
# step that makes it and one that verifies it.
#
# It travels in the node's own tarball rather than one of its own. A tarball is
# untarred onto a PATH by hand or by a Homebrew formula, and the node has to
# find the image next to itself; two downloads that have to meet is a way for
# them not to.
guest_image="${GUEST_IMAGE_DIR:-dist/guest-image}"

# And the third hand-in: the fork microsandbox runtime — msb, libkrunfw and the
# Go FFI — which a node needs and cannot build for itself any more than it can
# build its own guest image.
#
# Fetched from the pinned fork release by `packaging/runtime-fetch.sh`.
# It travels inside the node's own tarball, in a `runtime/` directory beside the
# binary, because a tarball is untarred onto a PATH by hand and the node looks
# there (`setup.LocateRuntime`) after the packaged path.
runtime_dir="${RUNTIME_DIR:-dist/runtime}"

# The architectures whose node package is the sandbox-capable one. A package for
# an architecture on this list is built out of three hand-ins — the node, the
# guest image and the runtime — and a missing one fails the build rather than
# quietly producing the untagged static node under the same filename.
#
# SANDBOX_ARCHES narrows it, and narrowing is announced twice wherever it takes
# effect. It is for a job that has one architecture's hand-ins and wants a
# package out of them — a machine that can build only its own architecture's
# cgo node — and never for a release, which builds every architecture it ships.
read -ra sandbox_architectures <<<"${SANDBOX_ARCHES:-amd64 arm64}"

for platform in "${platforms[@]}"; do
	os="${platform%/*}"
	arch="${platform#*/}"

	for name in "${!commands[@]}"; do
		rm -rf "$staged"
		mkdir -p "$staged"
		archive_files=("$name" THIRD_PARTY_NOTICES)
		# Pure-Go helpers and the doctor share the supported macOS minimum even
		# though their binaries do not enforce it at runtime (IDL 0072).
		if [ "$os" = darwin ]; then
			cp packaging/darwin-support.json "$staged/distributed-platform.json"
			archive_files+=(distributed-platform.json)
		fi

		if [ "$os" = darwin ] && [ "$name" = distributed-hubd ]; then
			if [ "$rehearsal" = 1 ]; then
				echo "REHEARSAL: cross-compiling $name for darwin/$arch with cgo off."
				echo "REHEARSAL: it cannot reach the login Keychain and must not be shipped."
				CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" \
					go build -trimpath -ldflags "-s -w -X main.version=$version" \
					-o "$staged/$name" "${commands[$name]}"
				write_notices "$name"
				tar -czf "$out/${name}_${version}_${os}_${arch}.tar.gz" -C "$staged" "${archive_files[@]}"
				continue
			fi

			# Handed in, not built. Verified again here, with the architecture it is
			# supposed to be: it travelled from another machine as a CI artifact, and
			# this is the last place that can tell a real one from a stub — or one
			# artifact from the other — before it becomes a download.
			prebuilt="$darwin_hubd/distributed-hubd_darwin_$arch"
			if [ ! -f "$prebuilt" ]; then
				echo "$prebuilt is missing, and it cannot be built here." >&2
				echo "The macOS hub links the Security framework for the login Keychain, so" >&2
				echo "it is built on a Mac by packaging/darwin-hubd.sh. Run 'make darwin-hubd'" >&2
				echo "there, or point DARWIN_HUBD_DIR at the artifact it produced. A" >&2
				echo "cross-compiled one would install and never start." >&2
				exit 1
			fi
			packaging/darwin-hubd-verify.sh "$prebuilt" "$arch"

			cp "$prebuilt" "$staged/$name"
			chmod +x "$staged/$name"
			write_notices "$name"
			tar -czf "$out/${name}_${version}_${os}_${arch}.tar.gz" -C "$staged" "${archive_files[@]}"
			continue
		fi

		if [ "$os/$arch/$name" = darwin/amd64/distributed-node ]; then
			continue
		fi
		# The Claude Desktop helper is pure Go like the doctor and ships for
		# macOS only: it lists topics in Claude Desktop on the operator's Mac
		# (ADR 0061).
		if [ "$os" = linux ] && [ "$name" = distributed-claude-desktop ]; then
			continue
		fi

		sandbox_arch=0
		for candidate in "${sandbox_architectures[@]}"; do
			if [ "$arch" = "$candidate" ]; then
				sandbox_arch=1
			fi
		done

		# Apple Silicon macOS is a sandbox platform too, and it is not on the
		# SANDBOX_ARCHES list because that list is about which Linux runners a
		# job happens to hold artifacts from.
		if [ "$os" = darwin ] && [ "$arch" = arm64 ]; then
			sandbox_arch=1
		fi

		if [ "$os" = linux ] && [ "$sandbox_arch" = 0 ] && [ "$name" = distributed-node ]; then
			# Narrowed by SANDBOX_ARCHES: this tarball is the untagged static
			# node, on purpose, and a release must never be built this way.
			echo "NARROWED: SANDBOX_ARCHES leaves linux/$arch out."
			echo "NARROWED: its tarball has no sandbox support and must not be shipped."
		fi

		if [ "$sandbox_arch" = 1 ] && [ "$name" = distributed-node ]; then
			if [ "$rehearsal" = 1 ]; then
				echo "REHEARSAL: building the untagged static node for $os/$arch."
				echo "REHEARSAL: it has no sandbox support and must not be shipped."
			else
				prebuilt="$sandbox_node/distributed-node_${os}_$arch"
				if [ ! -f "$prebuilt" ]; then
					echo "$prebuilt is missing, and it cannot be built here." >&2
					echo "The sandbox-capable node is a cgo binary linked against the target's" >&2
					echo "own system libraries, so it is built natively and outside devbox by" >&2
					echo "packaging/sandbox-node.sh. Run 'make sandbox-node' there, or point" >&2
					echo "SANDBOX_NODE_DIR at the artifact it produced. A build from inside" >&2
					echo "devbox would run on the builder and on no other machine." >&2
					exit 1
				fi
				# Verified again here, with the architecture it is supposed to
				# be: it travelled from another machine as a CI artifact, and
				# this is the last place that can tell a sandbox-capable node
				# from an untagged one before it becomes a download.
				packaging/node-verify.sh "$prebuilt" "$arch"

				# Always a Linux guest image, on the architecture this host
				# virtualizes: microsandbox virtualizes the native architecture
				# rather than emulating one, so an Apple Silicon Mac mounts the
				# linux/arm64 guest — the very image the linux/arm64 package
				# carries.
				image="$guest_image/distributed-guest_linux_$arch.img"
				if [ ! -f "$image" ]; then
					echo "$image is missing, and this script will not invent one." >&2
					echo "It is the raw /opt/distributed guest filesystem image, built by" >&2
					echo "packaging/guest-image.sh. Run 'make guest-image', or point" >&2
					echo "GUEST_IMAGE_DIR at the artifact it produced. Without it the node" >&2
					echo "unpacks, reports unhealthy, and can sandbox nothing." >&2
					exit 1
				fi
				# Read again here, with the architecture it is supposed to be,
				# for the same reason the node is: this is the last step that
				# can tell a guest layer from any other ext4 image before it
				# becomes a download.
				packaging/guest-image-verify.sh "$image" "$arch"

				if [ ! -f "$runtime_dir/${os}_$arch/distributed-runtime.commit" ]; then
					echo "$runtime_dir/${os}_$arch holds no sandbox runtime, and this script will not" >&2
					echo "fetch one. It is msb, libkrunfw and the Go FFI from the pinned fork" >&2
					echo "release. Run 'packaging/runtime-fetch.sh $os $arch', or point" >&2
					echo "RUNTIME_DIR at a tree it produced. Without it the node unpacks," >&2
					echo "reports unhealthy, and can sandbox nothing." >&2
					exit 1
				fi
				# Read again here for the same reason the node and the image
				# are: this is the last step that can tell a runtime at the
				# pinned commit — and one that will run off its builder — from
				# any other pile of ELFs before it becomes a download.
				packaging/runtime-verify.sh "$runtime_dir/${os}_$arch" "$arch"

				install -m 0755 "$prebuilt" "$staged/$name"
				install -m 0644 "$image" "$staged/"
				cp -R "$runtime_dir/${os}_$arch" "$staged/runtime"
				stage_node_support "$os" "$arch" "$staged"
				write_notices "$name"
				tar -czf "$out/${name}_${version}_${os}_${arch}.tar.gz" -C "$staged" .
				continue
			fi
		fi

		# Static, so the archive runs on whatever the machine has rather than on
		# what the builder had. Trimmed, so the binary does not carry the path it
		# happened to be built in.
		CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
			go build -trimpath -ldflags "-s -w -X main.version=$version" \
			-o "$staged/$name" "${commands[$name]}"

		# The hub's archive is the binary alone, at the top: it is untarred onto
		# a PATH, by a Homebrew formula or by hand, and a directory to descend
		# into first would only be in the way. The node's carries its glue and
		# its plugins, which it resolves relative to itself.
		if [ "$name" != distributed-node ]; then
			write_notices "$name"
			tar -czf "$out/${name}_${version}_${os}_${arch}.tar.gz" -C "$staged" "${archive_files[@]}"
			continue
		fi

		stage_node_support "$os" "$arch" "$staged"
		write_notices "$name"
		tar -czf "$out/${name}_${version}_${os}_${arch}.tar.gz" -C "$staged" .
	done
done

rm -rf "$staged"

# Verify the archive, not just the staging tree: every packaging branch must
# retain the support minimum, including pure-Go binaries without an OS guard.
for archive in "$out"/*_darwin_*.tar.gz; do
	# Linux-only package jobs leave this glob unmatched.
	if [ -f "$archive" ]; then
		python3 packaging/tarball-platform-verify.py "$archive"
	fi
done

# One file to check them all against, because a release page offers downloads
# over a network and nothing else on it says what should have arrived.
(cd "$out" && sha256sum ./*.tar.gz >SHA256SUMS)

ls -1 "$out"
