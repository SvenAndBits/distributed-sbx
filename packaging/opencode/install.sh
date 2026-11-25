#!/usr/bin/env bash
# Standalone CLI digests recorded from GitHub's v2.2.6 release asset metadata:
# https://api.github.com/repos/anomalyco/opencode/releases/tags/v2.2.6
# Never fetch checksums at installation time. Updating the pin requires review.
set -euo pipefail

OPENCODE_VERSION=2.2.6

opencode_artifact() {
    local target=$1
    case "$target" in
        linux-x64-baseline) OPENCODE_SHA256=08bb21d6326ce740d91cce7ebe88a6536933f6e1e30353b91a06b01f25da306c ;;
        linux-arm64) OPENCODE_SHA256=f2d27600c367e45057d6a16f6a5c2aa8d77b41a9b10d4bc3d849c2f88870e944 ;;
        linux-x64-baseline-musl) OPENCODE_SHA256=97ce1345a1fdbfb105d9cdf23c57385ac30ed1495ef329dbdbf09c917b479f21 ;;
        linux-arm64-musl) OPENCODE_SHA256=ef1907a3ac88f92669fbbe4f7a94b7117208b63b5cc02b2cc2db29243e744291 ;;
        darwin-x64-baseline) OPENCODE_SHA256=6db2362690c2cf1fcebd165cc6ab303adcc2023e6d78e179563d94339c81bcaf ;;
        darwin-arm64) OPENCODE_SHA256=15491608f6b0bc4debe5eac35eab629a2b07ea9a1fbac68ad53bcea59fcc4b45 ;;
        # Caller validation: only reviewed platform artifacts may be installed.
        *) echo "Unsupported OpenCode target: $target" >&2; return 1 ;;
    esac
    OPENCODE_ARCHIVE="opencode-$target.tar.gz"
    if [[ $target == darwin-* ]]; then OPENCODE_ARCHIVE="opencode-$target.zip"; fi
    OPENCODE_URL="https://github.com/anomalyco/opencode/releases/download/v$OPENCODE_VERSION/$OPENCODE_ARCHIVE"
}

opencode_target() {
    local os=$1 arch=$2 libc=$3
    case "$os" in Linux|linux) os=linux ;; Darwin|darwin) os=darwin ;; esac
    # Baseline x64 also runs on AVX2 CPUs and under emulation.
    case "$arch" in x86_64|amd64|x64) arch=x64-baseline ;; aarch64|arm64) arch=arm64 ;; esac
    local target="$os-$arch"
    if [[ $os == linux && $libc == musl ]]; then target="$target-musl"; fi
    opencode_artifact "$target"
    printf '%s\n' "$target"
}

opencode_install() (
    local destination=$1 target=$2 url=$3 digest=$4
    local directory temporary
    directory=$(dirname "$destination")
    mkdir -p "$directory"
    temporary=$(mktemp -d "$directory/.opencode-download.XXXXXXXX")
    trap 'rm -rf "$temporary"' EXIT
    curl --fail --silent --show-error --location "$url" -o "$temporary/archive"
    # Disk integrity: verify the reviewed archive before extracting or executing it.
    if command -v sha256sum >/dev/null 2>&1; then
        printf '%s  %s\n' "$digest" "$temporary/archive" | sha256sum -c -
    else
        printf '%s  %s\n' "$digest" "$temporary/archive" | shasum -a 256 -c -
    fi
    if [[ $target == darwin-* ]]; then
        unzip -q "$temporary/archive" opencode -d "$temporary"
    else
        tar -xzf "$temporary/archive" -C "$temporary" opencode
    fi
    chmod 0755 "$temporary/opencode"
    # Version handling: reject a verified artifact that does not match the pin.
    local version
    version=$("$temporary/opencode" --version)
    if [[ $version != "opencode v$OPENCODE_VERSION" ]]; then
        echo "OpenCode version must be $OPENCODE_VERSION; received: $version" >&2
        return 1
    fi
    mv -f "$temporary/opencode" "$destination"
)

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    if [[ ${1:-} == --version ]]; then printf '%s\n' "$OPENCODE_VERSION"; exit 0; fi
    # Caller validation: require an explicit destination; never change shell PATH or services.
    if [[ $# -lt 1 || $# -gt 2 ]]; then echo "Usage: $0 DESTINATION [TARGET]" >&2; exit 1; fi
    target=${2:-}
    if [[ -z $target ]]; then
        libc=glibc
        if [[ -e /etc/alpine-release ]]; then libc=musl; fi
        for loader in /lib/ld-musl-*.so.1; do
            if [[ -e $loader ]]; then libc=musl; fi
        done
        target=$(opencode_target "$(uname -s)" "$(uname -m)" "$libc")
    fi
    opencode_artifact "$target"
    opencode_install "$1" "$target" "$OPENCODE_URL" "$OPENCODE_SHA256"
fi
