#!/usr/bin/env bash
# Build a .deb of each daemon, and of the doctor, for each architecture we ship.
#
# A shell script rather than more Makefile, because this is a nested loop and a
# Makefile expressing one is a Makefile nobody can read. Everything about what
# goes *into* a package is in `packaging/nfpm/*.yaml`; this only decides what to
# build and what to call it.
#
# One claim in here stopped being true for the node. "Static, so it runs on
# every distribution old enough to have systemd" still describes the hub; both
# Linux node packages are the sandbox-capable cgo build now, dynamically linked,
# and carry a Rust runtime beside them — so they run on every distribution whose
# glibc is new enough. The floor is read out of the artifacts rather than
# written here, and it is the higher of what the node and the runtime ask for,
# so nobody has to remember to re-measure after a toolchain bump on either
# builder.
#
# Run from the repository root, or through `make deb`.
set -euo pipefail

version="${VERSION:?VERSION is set by the Makefile}"
out="dist/deb"

# amd64 and arm64 because that is what a Linux machine somebody would put a node
# on actually is: a server, a spare desktop, or a Raspberry Pi.
architectures=(amd64 arm64)

# The nfpm config, and the command it packages.
declare -A commands=(
	[node]=./daemon/cmd/distributed-node
	[hubd]=./hubd/cmd/distributed-hubd
	[doctor]=./doctor/cmd/distributed-doctor
)

rm -rf "$out"
mkdir -p "$out"

# Where the binary being packaged right now is put. One path rather than one per
# architecture, because it is what the nfpm configs name and they cannot be told
# a different one — see the note at the top of `packaging/nfpm/node.yaml`.
staged="dist/staged"

# The one exception to "static, cross-compiled, from here": the amd64 node.
#
# A node that can sandbox a topic is a cgo binary — the microsandbox SDK reaches
# its runtime through an FFI — so it is dynamically linked, it is built natively
# per architecture, and it is built outside devbox against the machine's own
# glibc. `packaging/sandbox-node.sh` is what builds one and it cannot run here:
# packaging runs inside devbox, where the linker would write nix's glibc into the
# artifact's RUNPATH and produce a node that runs on the builder alone.
#
# So it is handed in, exactly as the macOS hub is handed in to the tarballs, and
# this script will not invent one. Both Linux architectures now: each is built
# on a runner of its own architecture. macOS and the container images stay
# untagged static nodes and say so on every capability poll.
sandbox_node="${SANDBOX_NODE_DIR:-dist/sandbox-node}"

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

# The guest side of the same package, and the second hand-in: the raw read-only
# filesystem image mounted at /opt/distributed in every sandboxed topic's VM.
#
# Handed in rather than built here for a different reason than the node — this
# one CAN be built inside devbox, since an ext4 image is data and carries
# nothing of the builder — but it is still one artifact produced by one step
# (`make guest-image`) and verified before it goes in, rather than a build
# inlined into the middle of a packaging loop. `packaging/guest-image-verify.sh`
# opens it and reads what is inside; this script will not invent one.
guest_image="${GUEST_IMAGE_DIR:-dist/guest-image}"

# And the third: the fork microsandbox runtime — msb, libkrunfw and the Go FFI
# from the pinned fork release. Handed in for the same reason the node is: a
# package that carries this sandboxes a topic on install, with no Rust build on
# the operator's machine and no provisioning step. Fetched by
# `packaging/runtime-fetch.sh`; `packaging/runtime-verify.sh` refuses one at
# the wrong commit or bound to its builder.
runtime_dir="${RUNTIME_DIR:-dist/runtime}"

# PACKAGING_REHEARSAL=1 says this run is a check that the packaging still
# builds, not a release — the same flag that lets `packaging/tarballs.sh` stand
# in for the macOS hub. That check
# runs inside devbox, which is the environment that cannot produce a shippable
# sandbox node, so the rehearsal packages the old static untagged one and says
# out loud, twice, that what it produced has no sandbox support.
rehearsal="${PACKAGING_REHEARSAL:-0}"

for arch in "${architectures[@]}"; do
	rm -rf "$staged"
	# What lands under /usr/lib/distributed: the guest filesystem image and the
	# sandbox runtime tree. It always exists and is empty for a package that
	# carries neither — `node.yaml` copies it as a tree, and nfpm has no way to
	# say "this directory, if there is one".
	mkdir -p "$staged/lib"

	# Vault CLI for sandbox guests, packaged with the node, not as a service.
	CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$staged/distributed-vault" ./vault/cmd/distributed-vault
	CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
		go build -trimpath -ldflags "-s -w -X main.version=$version" \
		-o "$staged/distributed-fleet" ./fleet/cmd/distributed-fleet

	# And the guest OpenCode login plugin, which is data the node copies into a
	# sandboxed topic's guest. Built by `make plugins` — esbuild over
	# TypeScript — and handed in here rather than bundled in the middle of a
	# packaging loop, like every other artifact this script takes.
	# `sharedir.Dir` finds it at /usr/share/distributed, which is what
	# `node.yaml` maps this directory to.
	plugins="${PLUGIN_DIR:-bin/share/distributed}"
	mkdir -p "$staged/share/distributed/opencode-login"
	chmod 0755 "$staged/share" "$staged/share/distributed" "$staged/share/distributed/opencode-login"
	for bundle in opencode-login/index.js opencode-login/package.json opencode-login/THIRD_PARTY_NOTICES.txt; do
		if [ ! -f "$plugins/$bundle" ]; then
			echo "$plugins/$bundle is missing, and this script will not bundle one." >&2
			echo "The guest OpenCode login plugin is esbuild's output over" >&2
			echo "daemon/sandbox/opencodelogin/src;" >&2
			echo "run 'make plugins', or point PLUGIN_DIR at what it produced." >&2
			exit 1
		fi
		install -m 0644 "$plugins/$bundle" "$staged/share/distributed/$bundle"
	done

	for package in "${!commands[@]}"; do
		# What a .deb declares it needs of libc. The static builds need nothing
		# at all and say `libc6` — which every Debian machine has — while the
		# sandbox-capable node names the floor read out of the binary itself,
		# below. Measured rather than written down: a number in a config is a
		# number nobody re-measures after a toolchain bump, and the failure it
		# hides is a package that installs and cannot start.
		libc="libc6"

		sandbox_arch=0
		for candidate in "${sandbox_architectures[@]}"; do
			if [ "$arch" = "$candidate" ]; then
				sandbox_arch=1
			fi
		done

		if [ "$package" = node ] && [ "$sandbox_arch" = 1 ] && [ "$rehearsal" != 1 ]; then
			prebuilt="$sandbox_node/distributed-node_linux_$arch"
			if [ ! -f "$prebuilt" ]; then
				echo "$prebuilt is missing, and it cannot be built here." >&2
				echo "The sandbox-capable node is a cgo binary linked against the target's" >&2
				echo "own glibc, so it is built natively and outside devbox by" >&2
				echo "packaging/sandbox-node.sh. Run 'make sandbox-node' there, or point" >&2
				echo "SANDBOX_NODE_DIR at the artifact it produced. A build from inside" >&2
				echo "devbox would run on the builder and on no other machine." >&2
				exit 1
			fi
			# Verified again here, with the architecture it is supposed to be: it
			# travelled from another machine as a CI artifact, and this is the
			# last place that can tell a sandbox-capable node from an untagged
			# one before it becomes a package.
			packaging/node-verify.sh "$prebuilt" "$arch"

			install -m 0755 "$prebuilt" "$staged/distributed-node"

			# The guest image goes in beside it, and only beside it: a package
			# whose node cannot sandbox has no use for one, and an image
			# shipped where nothing mounts it is 40MB of the operator's disk
			# spent on a claim the node then denies on every capability poll.
			image="$guest_image/distributed-guest_linux_$arch.img"
			if [ ! -f "$image" ]; then
				echo "$image is missing, and this script will not invent one." >&2
				echo "It is the raw /opt/distributed guest filesystem image, built by" >&2
				echo "packaging/guest-image.sh. Run 'make guest-image', or point" >&2
				echo "GUEST_IMAGE_DIR at the artifact it produced. Without it the node" >&2
				echo "installs, reports unhealthy, and can sandbox nothing." >&2
				exit 1
			fi
			# Read again here, with the architecture it is supposed to be, for
			# the same reason the node is: it may have travelled from another
			# machine, and this is the last step that can tell a guest layer
			# from any other ext4 image before it becomes a package.
			packaging/guest-image-verify.sh "$image" "$arch"
			install -m 0644 "$image" "$staged/lib/"

			# And the runtime, which is what makes the installed package
			# sandbox-capable without the operator building anything. The node
			# finds it at /usr/lib/distributed/runtime
			# (`setup.PackagedRuntimeDir`) before it looks anywhere else.
			if [ ! -f "$runtime_dir/linux_$arch/distributed-runtime.commit" ]; then
				echo "$runtime_dir/linux_$arch holds no sandbox runtime, and this script will not" >&2
				echo "fetch one. It is msb, libkrunfw and the Go FFI from the pinned fork" >&2
				echo "release. Run 'packaging/runtime-fetch.sh linux $arch', or point" >&2
				echo "RUNTIME_DIR at a tree it produced. Without it the package installs a" >&2
				echo "node that reports unhealthy and can sandbox nothing." >&2
				exit 1
			fi
			# Read again here, with the architecture it is supposed to be: this
			# is the last place that can tell a runtime at the pin — and one
			# that will run off its builder — from any other pile of ELFs.
			packaging/runtime-verify.sh "$runtime_dir/linux_$arch" "$arch"
			cp -R "$runtime_dir/linux_$arch" "$staged/lib/runtime"

			# The floor the machine has to meet is the higher of the node's and
			# the runtime's: the runtime is Rust and asks for more recent glibc
			# symbols than a cgo Go binary does. Measured from both rather than
			# written down, so a toolchain bump on either runner moves the
			# package's dependency by itself.
			runtime_libc=$(packaging/runtime-verify.sh --print-glibc "$runtime_dir/linux_$arch")
			node_libc=$(packaging/node-verify.sh --print-glibc "$prebuilt")
			floor=$(printf '%s\n%s\n' "$node_libc" "$runtime_libc" | sort -V | tail -1)
			libc="libc6 (>= $floor)"
		else
			if [ "$package" = node ] && [ "$sandbox_arch" = 1 ]; then
				echo "REHEARSAL: packaging the untagged static node for linux/$arch."
				echo "REHEARSAL: it has no sandbox support and must not be shipped."
			elif [ "$package" = node ]; then
				# Narrowed by SANDBOX_ARCHES: this architecture's package is the
				# untagged static node, on purpose, and a release must never be
				# built this way.
				echo "NARROWED: SANDBOX_ARCHES leaves linux/$arch out."
				echo "NARROWED: its package has no sandbox support and must not be shipped."
			fi

			# Static, so one .deb runs on every distribution old enough to have
			# systemd rather than only on the one it was built on. Trimmed, so
			# the binary does not carry the path it happened to be built in.
			CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
				go build -trimpath -ldflags "-s -w -X main.version=$version" \
				-o "$staged/" "${commands[$package]}"
		fi

		# The licence and notice texts of every Go module linked into the
		# package's binaries, read out of the binaries themselves.
		binaries=("$staged/distributed-$package")
		if [ "$package" = node ]; then
			binaries+=("$staged/distributed-vault" "$staged/distributed-fleet")
		fi
		packaging/third-party-notices.sh "$staged/THIRD_PARTY_NOTICES" "${binaries[@]}"

		ARCH="$arch" VERSION="$version" NODE_LIBC="$libc" \
			nfpm package --config "packaging/nfpm/$package.yaml" --packager deb --target "$out"
	done
done

ls -1 "$out"
