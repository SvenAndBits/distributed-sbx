#!/usr/bin/env bash
# The regression test for the macOS hub that could not start.
#
# v5.0.0 made encryption at rest mandatory and rooted the hub's key in the
# login Keychain, which is reached through cgo. The release tarballs are
# cross-compiled with CGO_ENABLED=0, including the darwin ones, so what Homebrew
# installed on a Mac was a hub whose Keychain provider was the stub — it printed
# its version happily and died on the first line of `serve`. Two releases went
# out that way.
#
# What makes that bug catchable is that Go records how a binary was built. So
# this builds a minimal binary with the shipped build settings — darwin,
# CGO_ENABLED=0 — and requires the verification to refuse it. The verifier
# reads build settings and load commands, not hub behavior.
#
# The accepting half cannot be tested here, because a genuine cgo darwin binary
# needs a Mac to build. The release job's macOS runner is what exercises it,
# every time it builds one.

set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

verify="$root/packaging/darwin-hubd-verify.sh"

# A file that is not there at all. The packaging path reaches this when an
# artifact failed to download, and it must not be mistaken for a clean run.
if "$verify" "$tmp/not-there" >/dev/null 2>&1; then
	echo 'darwin-hubd-verify accepted a binary that does not exist' >&2
	exit 1
fi

# The shipped bug's build settings: macOS without cgo.
stub="$tmp/distributed-hubd_darwin_arm64"
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 \
	go build -trimpath -o "$stub" "$root/packaging/testdata/binary"

if "$verify" "$stub" >/dev/null 2>&1; then
	echo 'darwin-hubd-verify accepted a CGO_ENABLED=0 darwin binary —' >&2
	echo 'these settings select the stub Keychain provider in hubd,' >&2
	echo 'as shipped in v5.0.0, which could not start.' >&2
	exit 1
fi

# And it says why, rather than just failing: the message is what an operator or
# a release engineer reads when the check fires.
#
# Only stderr is captured, and the string looked for is one only the refusal
# says. The script prints "built ... CGO_ENABLED=0" to stdout as a matter of
# course, so grepping stdout for that would pass with the whole explanation
# deleted. Captured rather than piped, because `pipefail` would report the
# refusal itself as the pipeline's failure and the grep's verdict would never
# be read — and the capture is then matched with a here-string rather than
# piped into grep, for the reason the whole of this sweep is about.
said=$("$verify" "$stub" 2>&1 >/dev/null || true)
if ! grep -q 'keychain_stub.go' <<<"$said"; then
	echo 'darwin-hubd-verify refused the stub without naming the reason. It said:' >&2
	printf '%s\n' "$said" >&2
	exit 1
fi

# A binary for another operating system. GOOS is named rather than left to the
# machine: on a Mac the host build *is* darwin with cgo on, which is what the
# check exists to accept, so a "host binary" case would fail on the one platform
# this all concerns.
linux="$tmp/linux-hubd"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
	go build -trimpath -o "$linux" "$root/packaging/testdata/binary"

if "$verify" "$linux" >/dev/null 2>&1; then
	echo 'darwin-hubd-verify accepted a binary that was not built for darwin' >&2
	exit 1
fi

# The /nix/store guard, and the pipeline that used to talk it out of firing.
#
# Reaching it needs a binary that is darwin and cgo, and building one of those
# needs a Mac — so the toolchain is stubbed rather than the binary faked: a `go`
# reporting the build record a real Mac hub carries, and an `otool` whose first
# line is a /nix/store path. Stubs, and named as such, because what is under
# test here is the shell around the tools rather than either tool.
#
# Handed over by name rather than put on PATH. The CI image sets BASH_ENV to
# devbox's shellenv, which re-prepends the toolchain to PATH inside the verify
# script's own bash, so a PATH stub loses to the real `go` there and passes here
# — a test that is green on the machine that wrote it and meaningless on the one
# that matters.
#
# The padding after that first line is the entire point. Written as
# `otool -L "$binary" | grep -q '/nix/store'`, `grep -q` left at line one with
# otool still blocked on a pipe nobody was draining; otool died of SIGPIPE, and
# `pipefail` handed that back as the pipeline's verdict — no /nix/store here,
# on a binary whose first load command was one. More than a pipe will hold
# makes that certain rather than a race, so this fails on the old script every
# time rather than most of the time.
stubs="$tmp/bin"
mkdir -p "$stubs"

cat >"$stubs/go" <<'EOF'
#!/usr/bin/env bash
printf '\tbuild\tGOOS=darwin\n\tbuild\tGOARCH=arm64\n\tbuild\tCGO_ENABLED=1\n'
EOF

cat >"$stubs/otool" <<'EOF'
#!/usr/bin/env bash
printf '\t/nix/store/uf2q-apple-framework/lib/libSystem.B.dylib (compatibility version 1.0.0)\n'
for i in $(seq 4000); do
	printf '\t/usr/lib/padding-%s.dylib (compatibility version 1.0.0)\n' "$i"
done
EOF

chmod +x "$stubs/go" "$stubs/otool"

nixed="$tmp/nix-linked-hubd"
: >"$nixed"

if DARWIN_HUBD_VERIFY_GO="$stubs/go" DARWIN_HUBD_VERIFY_OTOOL="$stubs/otool" \
	"$verify" "$nixed" >/dev/null 2>&1; then
	echo 'darwin-hubd-verify accepted a hub whose first load command is a' >&2
	echo '/nix/store path — the guard failed open, which is what it does when' >&2
	echo 'otool is piped into grep -q and dies before it has finished listing.' >&2
	exit 1
fi

# And it shows the load commands, rather than only asserting they are wrong.
#
# The needle is the dylib rather than `/nix/store`, which the headline of the
# refusal says by itself — an assertion on that would pass with the line that
# prints the listing deleted, which is the whole of what this checks.
said=$(DARWIN_HUBD_VERIFY_GO="$stubs/go" DARWIN_HUBD_VERIFY_OTOOL="$stubs/otool" \
	"$verify" "$nixed" 2>&1 >/dev/null || true)
if ! grep -q 'libSystem.B.dylib' <<<"$said"; then
	echo 'darwin-hubd-verify refused the nix-linked hub without naming a single' >&2
	echo 'load command. It said:' >&2
	printf '%s\n' "$said" >&2
	exit 1
fi

# The architecture check is deliberately not asserted here. Reaching it needs a
# binary that is darwin and cgo and the wrong architecture, and building one of
# those needs a Mac — so a case written here would pass on the CGO_ENABLED=0
# refusal above and prove nothing about the arch. The release job exercises it
# instead, where both halves are built and each is asked for its own.
echo 'darwin-hubd-verify refuses a hub that cannot reach the Keychain'
