#!/usr/bin/env bash
# Ask a staged sandbox runtime whether it is the one this node can boot a topic
# with, and whether it will run anywhere but the machine that built it.
#
# This is `packaging/node-verify.sh` and `packaging/guest-image-verify.sh`
# pointed at the third artifact packaging takes as a hand-in. The failures are
# the same shape and just as invisible from the outside:
#
#   * A runtime from the wrong fork commit. The FFI the node dlopens and
#     the msb it spawns have to come from one commit — the node's own build is
#     pinned to it in `setup/microsandbox.go` — and a mismatch is a package that
#     installs, reports healthy on the strength of a marker, and boots a VM
#     against a launch schema its runtime does not speak. The marker is what
#     `setup.LocateRuntime` reads, so it is what is checked here.
#
#   * A runtime linked inside nix. It is a perfectly good set of ELFs whose
#     program interpreter is `/nix/store/…/ld-linux-x86-64.so.2` — it runs on
#     the builder and on no other machine. That is not hypothetical: it is
#     what the fork's own `just` recipes produce when run through its devbox,
#     which is how the runtime was first built.
#
# `ldd` is no use for asking, for the reason `node-verify.sh` writes out: it
# answers about the environment it is run in. The ELF's own headers are read
# instead.
#
# The macOS half of this asks the same questions of a Mach-O tree, and asks them
# by reading the file rather than by running `otool` and `codesign`: the macOS
# runtime is built on a Mac by the fork's release and PACKAGED on a Linux
# runner, so the last step that can refuse it has no Apple tools.
# `packaging/macho-check.py` is that reader. What it cannot do is read the
# entitlement out of a signature — so what is required here is that `msb` is
# signed at all, and the entitlement it is signed with is the fork release's
# business, on the machine that has `codesign`.
#
# Usage: runtime-verify.sh <dir> <expected-GOARCH>
#        runtime-verify.sh --print-glibc <dir>   # the glibc floor, for packaging
set -euo pipefail

if [ "${1:-}" = --print-glibc ]; then
	print_glibc=1
	dir="${2:?usage: runtime-verify.sh --print-glibc <dir>}"
	want_arch=""
else
	print_glibc=0
	dir="${1:?usage: runtime-verify.sh <dir> <arch>}"
	want_arch="${2:?usage: runtime-verify.sh <dir> <arch>}"
fi

marker="$dir/distributed-runtime.commit"
msb="$dir/bin/msb"

# Which platform's tree this is, read off what is in it rather than off the
# machine running this: a macOS runtime is verified from Linux at packaging
# time, and `uname` there would answer about the wrong computer.
if [ -f "$dir/lib/libmicrosandbox_go_ffi.dylib" ]; then
	goos=darwin
	ffi="$dir/lib/libmicrosandbox_go_ffi.dylib"
	krunfw_glob='libkrunfw*.dylib'
else
	goos=linux
	ffi="$dir/lib/libmicrosandbox_go_ffi.so"
	krunfw_glob='libkrunfw.so.*'
fi

# Globbed rather than named: the kernel bundle's version belongs to the fork,
# and a version written down here is one that goes stale when the fork moves.
#
# Sorted whole, then read: `| head -1` leaves `sort` writing into a closed pipe,
# and `pipefail` returns that SIGPIPE as this assignment's status.
krunfws=$({ find "$dir/lib" -maxdepth 1 -name "$krunfw_glob" -type f 2>/dev/null || true; } | sort)
read -r krunfw <<<"$krunfws"

artifacts=("$msb" "$ffi")
if [ -n "$krunfw" ]; then
	artifacts+=("$krunfw")
fi

# The floor a machine has to meet to run this runtime: the highest GLIBC_ symbol
# version any of the three asks for. Read out of the artifacts rather than
# written into a config nobody re-measures — `packaging/debs.sh` takes it from
# here and raises the package's libc dependency to it when the runtime asks for
# more than the node does.
glibc_floor() {
	local floor
	floor=$(readelf --dyn-syms -W "${artifacts[@]}" 2>/dev/null |
		grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/^GLIBC_//' | sort -uV | tail -1)
	printf '%s\n' "$floor"
}

if [ "$print_glibc" = 1 ] && [ "$goos" = darwin ]; then
	echo "a macOS runtime has no glibc floor to print: it is packaged in a tarball," >&2
	echo "which declares no dependencies. Only the .deb asks this." >&2
	exit 1
fi

if [ "$print_glibc" = 1 ]; then
	if ! command -v readelf >/dev/null; then
		echo "readelf is not on PATH, and the glibc floor is read out of the ELFs." >&2
		exit 1
	fi
	floor=$(glibc_floor)
	if [ -z "$floor" ]; then
		echo "$dir asks for no versioned glibc symbol at all, which no build of this" >&2
		echo "runtime produces. Check that $dir is a staged runtime." >&2
		exit 1
	fi
	printf '%s\n' "$floor"
	exit 0
fi

echo "checking $dir is the pinned fork $goos runtime and runs off the builder"

if [ "$goos" = linux ] && ! command -v readelf >/dev/null; then
	echo "readelf is not on PATH, and what the ELFs carry is what this reads." >&2
	echo "Install binutils on the machine that packages." >&2
	exit 1
fi

if [ "$goos" = darwin ] && ! command -v python3 >/dev/null; then
	echo "python3 is not on PATH, and it is what reads a Mach-O file's header on a" >&2
	echo "machine with no Apple tools. devbox.json pins one." >&2
	exit 1
fi

# Every file the node needs, present. A tree missing one of them is a node that
# installs, reports healthy on whatever is left, and fails at the first VM —
# which is the whole reason `setup.LocateRuntime` refuses an incomplete tree
# too. Checked in both places on purpose: this one keeps it out of the package,
# that one keeps a half-deleted install honest.
if [ ! -f "$marker" ]; then
	echo "Missing runtime version marker $marker; cannot verify the fork commit." >&2
	echo "Fetch the runtime with packaging/runtime-fetch.sh." >&2
	exit 1
fi
if [ -z "$krunfw" ]; then
	echo "$dir/lib holds no libkrunfw, so the runtime has no kernel to boot a VM with." >&2
	exit 1
fi
for artifact in "${artifacts[@]}"; do
	if [ ! -f "$artifact" ]; then
		echo "$artifact is not there, so $dir is not a complete runtime." >&2
		exit 1
	fi
done

want_ref=$(grep -oE 'MicrosandboxForkRef = "[0-9a-f]{40}"' setup/microsandbox.go | cut -d'"' -f2)
got_ref=$(tr -d '[:space:]' <"$marker")
if [ "$got_ref" != "$want_ref" ]; then
	echo "$dir was built from ${got_ref:0:12}, and this tree's node is built against" >&2
	echo "${want_ref:0:12} (setup/microsandbox.go). The FFI the node dlopens and the msb" >&2
	echo "it spawns have to come from one commit: a mismatch boots a VM against a" >&2
	echo "launch schema the runtime does not speak. Fetch it again with packaging/runtime-fetch.sh." >&2
	exit 1
fi
echo "  fork commit ${got_ref:0:12}"

# The licence material of the runtime (IDL 0115): the release archive carries
# none, so `packaging/runtime-fetch.sh` adds the files of
# `packaging/runtime-notices/` to the tree, and every package that copies the
# tree carries them. The notices name the release and commit they were written
# for; a tree whose notices name another one would ship the wrong kernel source
# notice.
want_tag=$(grep -oE 'MicrosandboxRuntimeTag = "[^"]+"' setup/microsandbox.go | cut -d'"' -f2)
release_line="Runtime release: $want_tag (gitii-labs/microsandbox commit $want_ref)"
for notice in LICENSE LICENSE-GPL-2.0-only LICENSE-LGPL-2.1-only SOURCE THIRD_PARTY_NOTICES COPYRIGHT-rust-library.html; do
	if [ ! -f "$dir/$notice" ]; then
		echo "$dir/$notice is missing: a runtime tree carries the licence texts and source" >&2
		echo "notice of packaging/runtime-notices/. Fetch it with packaging/runtime-fetch.sh." >&2
		exit 1
	fi
done
for notice in SOURCE THIRD_PARTY_NOTICES; do
	if ! grep -Fxq "$release_line" "$dir/$notice"; then
		echo "$dir/$notice does not name the pinned runtime: it lacks the line" >&2
		echo "  $release_line" >&2
		echo "Regenerate packaging/runtime-notices/ with packaging/runtime-notices.py." >&2
		exit 1
	fi
done
echo "  licence texts and source notice for $want_tag"

if [ ! -x "$msb" ]; then
	echo "$msb is not executable, and the runtime spawns it." >&2
	exit 1
fi


# The SONAME chain beside the kernel bundle, and whether it is still a chain.
#
# This is the check that catches a boundary quietly reshaping the tree. A copy
# or an artifact hop that does not preserve symlinks (`actions/upload-artifact`
# preserves neither file modes nor symlinks) comes back either with no links at
# all — and a loader asking for `libkrunfw.so.5` finds nothing — or with three
# copies of a twenty-megabyte kernel that every operator then downloads. Both
# pass a check that only asks whether a file of that name exists, so this asks
# what kind of file it is.
chain_link() {
	local link="$dir/lib/$1" want="$2" target
	if [ ! -L "$link" ]; then
		if [ -e "$link" ]; then
			echo "$link is a real file where the runtime's own install puts a symlink" >&2
			echo "to $want, so this tree carries the same kernel more than once." >&2
			echo "A copy that does not preserve symlinks dereferences links like that." >&2
		else
			echo "$link is missing: libkrunfw ships as a versioned file with the SONAME" >&2
			echo "and unversioned names pointing at it, and a loader asking for $1" >&2
			echo "would find nothing here. A copy that does not preserve symlinks" >&2
			echo "drops them; the release tarball carries them." >&2
		fi
		exit 1
	fi
	target=$(readlink "$link")
	if [ "$target" != "$want" ]; then
		echo "$link points at $target, and the runtime's install points it at $want." >&2
		exit 1
	fi
	if [ ! -e "$link" ]; then
		echo "$link is a broken symlink: $target is not there." >&2
		exit 1
	fi
	echo "  $1 -> $target"
}

# The macOS half: the Mach-O header, read from wherever this is running. msb
# must additionally be signed — unsigned, it cannot open the Hypervisor
# framework and every VM fails at create.
if [ "$goos" = darwin ]; then
	python3 packaging/macho-check.py "$msb" "$want_arch" --require-signature
	python3 packaging/macho-check.py "$ffi" "$want_arch"
	python3 packaging/macho-check.py "$krunfw" "$want_arch"

	chain_link "libkrunfw.dylib" "$(basename "$krunfw")"

	echo "  $(du -sh "$dir" | cut -f1) on disk"
	echo "  ok"
	exit 0
fi

# The architecture, asked of the ELF. A runtime for the wrong one packages
# perfectly and fails at exec, which is the same bug the guest image's verify
# exists for.
case "$want_arch" in
amd64) want_machine="X86-64" ;;
arm64) want_machine="AArch64" ;;
*)
	echo "runtime-verify.sh does not know what ELF machine $want_arch is." >&2
	exit 1
	;;
esac

for artifact in "${artifacts[@]}"; do
	name=$(basename "$artifact")
	machine=$(readelf -h -W "$artifact" 2>/dev/null | sed -n 's/^ *Machine: *//p')
	case "$machine" in
	*"$want_machine"*) ;;
	*)
		echo "$artifact is $machine, not the $want_arch ($want_machine) it was asked for." >&2
		echo "microsandbox virtualises the native architecture rather than emulating" >&2
		echo "one, so a runtime of another arch would never run." >&2
		exit 1
		;;
	esac

	# The program interpreter, for the one artifact that has one. A .so has
	# none, and asking for it there proves nothing.
	#
	# The first line comes off a captured value rather than through `| head -1`.
	# `head` leaves the moment it has its line and closes the pipe; the producer
	# dies of SIGPIPE, and `pipefail` hands that back as the assignment's status,
	# so a `set -e` script ends on a read that worked. It takes the producer
	# still writing at that moment, which these short outputs have not managed
	# yet — the shape is the problem, not today's output length.
	interps=$(readelf -l -W "$artifact" 2>/dev/null |
		sed -n 's/.*Requesting program interpreter: \(.*\)\]/\1/p')
	read -r interp <<<"$interps"
	if [ -n "$interp" ]; then
		echo "  $name interpreter $interp"
		case "$interp" in
		/nix/store/*)
			echo "$artifact's program interpreter is $interp, which exists on no machine" >&2
			echo "but the one that built it. It was linked inside nix; the fork's" >&2
			echo "release builds the runtime with the machine's own toolchain." >&2
			exit 1
			;;
		esac
	fi

	# The library search path. Unlike the node, this artifact legitimately
	# carries one: the fork links msb and the FFI with an $ORIGIN-relative
	# runpath so the tree can be moved about, which is exactly what a packaged
	# runtime is. What it must not carry is an ABSOLUTE entry — that is the
	# builder's own filesystem written into the artifact, whether it names
	# /nix/store or a workspace directory.
	runpaths=$(readelf -d -W "$artifact" 2>/dev/null |
		sed -n 's/.*R\(UN\)\?PATH.*\[\(.*\)\].*/\2/p')
	read -r runpath <<<"$runpaths"
	if [ -n "$runpath" ]; then
		echo "  $name runpath $runpath"
		IFS=: read -ra entries <<<"$runpath"
		for entry in "${entries[@]}"; do
			case "$entry" in
			/*)
				echo "$artifact's runpath names the absolute path $entry, which ties it to" >&2
				echo "the machine that built it. The fork's release must link it with" >&2
				echo "only \$ORIGIN entries." >&2
				exit 1
				;;
			esac
		done
	fi
done

# `libkrunfw.so.<version>` is the real file; the ABI major and the bare name
# point at it in turn. The ABI is read off the real file's own name rather than
# written down here, so a fork that moves libkrunfw moves this with it.
krunfw_name=$(basename "$krunfw")
krunfw_abi=${krunfw_name#libkrunfw.so.}
krunfw_abi=${krunfw_abi%%.*}
chain_link "libkrunfw.so.$krunfw_abi" "$krunfw_name"
chain_link "libkrunfw.so" "libkrunfw.so.$krunfw_abi"

echo "  glibc $(glibc_floor) or newer"
echo "  $(du -sh "$dir" | cut -f1) on disk"
echo "  ok"
