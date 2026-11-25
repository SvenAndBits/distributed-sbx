#!/usr/bin/env python3
"""Ask a Mach-O file the questions a macOS runtime has to answer, from any host.

The macOS sandbox runtime is built on a Mac by the fork's release and packaged
on a Linux runner: `packaging/tarballs.sh` runs inside devbox on ubuntu and is
the last step that can refuse a bad artifact before it becomes a download. Apple's own tools are
not there, and `otool`/`codesign` are the usual way to ask any of this.

So the file is read instead. Everything below is in the Mach-O header and its
load commands, which are the same bytes on every host:

  * the CPU type, because an x86_64 runtime in the Apple Silicon tarball
    packages perfectly and dies at exec;
  * LC_CODE_SIGNATURE, because an unsigned `msb` cannot open the Hypervisor
    framework and fails at the first VM — it is the entitlement that matters and
    the signature is what carries it, so its absence is decisive even though the
    entitlement's contents need `codesign` to read;
  * LC_RPATH and LC_LOAD_DYLIB, because an absolute path outside the system
    prefixes is the builder's own filesystem written into the artifact — the
    macOS shape of the `/nix/store` RUNPATH failure `packaging/node-verify.sh`
    refuses on Linux;
  * LC_ID_DYLIB and the first section's file offset, because Homebrew rewrites a
    dylib's install name to its opt path when it installs the node, and refuses
    the install when the longer load command does not fit before the first
    section.

Usage: macho-check.py <file> <expected-arch: arm64|amd64> [--require-signature]
                      [--require-macos26]
"""

import struct
import sys

MH_MAGIC_64 = 0xFEEDFACF
MH_CIGAM_64 = 0xCFFAEDFE
FAT_MAGIC = 0xCAFEBABE
FAT_CIGAM = 0xBEBAFECA

CPU_TYPE_X86_64 = 0x01000007
CPU_TYPE_ARM64 = 0x0100000C

LC_LOAD_DYLIB = 0x0C
LC_ID_DYLIB = 0x0D
LC_SEGMENT_64 = 0x19
LC_RPATH = 0x8000001C
LC_CODE_SIGNATURE = 0x1D
LC_VERSION_MIN_MACOSX = 0x24
LC_BUILD_VERSION = 0x32
PLATFORM_MACOS = 1
MACOS_MINIMUM = 26 << 16

MACH_HEADER_64_SIZE = 32
SEGMENT_COMMAND_64_SIZE = 72
SECTION_64_SIZE = 80
DYLIB_COMMAND_SIZE = 24
SECTION_TYPE_MASK = 0xFF
# S_ZEROFILL and S_THREAD_LOCAL_ZEROFILL: the section types ruby-macho skips
# when it finds where the load commands must end (MachOFile#low_fileoff).
ZEROFILL_SECTION_TYPES = {0x01, 0x12}

# The directory the distributed-node formula installs the runtime's libraries
# into, as Homebrew names it in the install name it writes.
HOMEBREW_RUNTIME_LIB = "/opt/homebrew/opt/distributed-node/libexec/runtime/lib"

ARCHES = {"amd64": CPU_TYPE_X86_64, "arm64": CPU_TYPE_ARM64}
CPU_NAMES = {CPU_TYPE_X86_64: "x86_64", CPU_TYPE_ARM64: "arm64"}

# Where a dylib may legitimately live by absolute path. Everything else is the
# build machine's own layout: a Homebrew cellar, a cargo target directory, a
# runner's work directory, a /nix/store.
SYSTEM_PREFIXES = ("/usr/lib/", "/System/Library/", "/Library/Frameworks/")


def fail(message):
    print(message, file=sys.stderr)
    raise SystemExit(1)


def read_string(data, start):
    end = data.index(b"\0", start)
    return data[start:end].decode("utf-8", "replace")


def main():
    args = [a for a in sys.argv[1:] if not a.startswith("--")]
    flags = {a for a in sys.argv[1:] if a.startswith("--")}
    if len(args) != 2:
        fail(
            "usage: macho-check.py <file> <arm64|amd64> "
            "[--require-signature] [--require-macos26]"
        )
    path, want_arch = args

    if want_arch not in ARCHES:
        fail(f"macho-check.py does not know the CPU type for {want_arch}")

    with open(path, "rb") as handle:
        data = handle.read()

    if len(data) < 32:
        fail(f"{path} is too short to be a Mach-O file")

    magic = struct.unpack("<I", data[:4])[0]
    if magic in (FAT_MAGIC, FAT_CIGAM):
        fail(
            f"{path} is a universal (fat) binary. The runtime ships one architecture "
            "per tarball, and a fat artifact here means the build was not the native "
            "one this platform's package claims."
        )
    if magic == MH_CIGAM_64:
        fail(f"{path} is a big-endian Mach-O, which is no platform this ships for")
    if magic != MH_MAGIC_64:
        fail(
            f"{path} is not a 64-bit Mach-O file (magic {magic:#x}). "
            "A macOS runtime tree holds Mach-O binaries; an ELF here means a Linux "
            "tree was handed in as the macOS one."
        )

    cputype, _, _, ncmds, _, _ = struct.unpack("<IIIIII", data[4:28])
    got = CPU_NAMES.get(cputype, f"cputype {cputype:#x}")
    if cputype != ARCHES[want_arch]:
        fail(
            f"{path} is {got}, not the {want_arch} it was asked for. microsandbox "
            "virtualizes the native architecture rather than emulating one."
        )

    offset = 32
    signed = False
    absolute = []
    macos_versions = []
    identity_size = 0
    first_section = len(data)
    for _ in range(ncmds):
        if offset + 8 > len(data):
            fail(f"{path} has a load command running past the end of the file")
        cmd, cmdsize = struct.unpack("<II", data[offset : offset + 8])
        if cmdsize < 8 or offset + cmdsize > len(data):
            fail(f"{path} has a load command with an impossible size")

        if cmd == LC_CODE_SIGNATURE:
            signed = True
        elif cmd == LC_ID_DYLIB:
            identity_size = cmdsize
        elif cmd == LC_SEGMENT_64:
            (nsects,) = struct.unpack_from("<I", data, offset + 64)
            for index in range(nsects):
                section = offset + SEGMENT_COMMAND_64_SIZE + index * SECTION_64_SIZE
                (size,) = struct.unpack_from("<Q", data, section + 40)
                (file_offset,) = struct.unpack_from("<I", data, section + 48)
                (section_flags,) = struct.unpack_from("<I", data, section + 64)
                if size and section_flags & SECTION_TYPE_MASK not in ZEROFILL_SECTION_TYPES:
                    first_section = min(first_section, file_offset)
        elif cmd == LC_BUILD_VERSION:
            # Validate artifact version metadata, not the OS running this check.
            if cmdsize < 24:
                fail(f"{path} has a truncated LC_BUILD_VERSION command")
            platform, minimum = struct.unpack_from("<II", data, offset + 8)
            if platform == PLATFORM_MACOS:
                macos_versions.append(minimum)
        elif cmd == LC_VERSION_MIN_MACOSX:
            if cmdsize < 16:
                fail(f"{path} has a truncated LC_VERSION_MIN_MACOSX command")
            macos_versions.append(struct.unpack_from("<I", data, offset + 8)[0])
        elif cmd in (LC_RPATH, LC_LOAD_DYLIB):
            # Both carry a lc_str union whose offset is counted from the start
            # of the command: at +8 for LC_RPATH, at +8 for a dylib_command too
            # (the dylib struct leads with its name offset).
            (name_offset,) = struct.unpack("<I", data[offset + 8 : offset + 12])
            if 8 <= name_offset < cmdsize:
                value = read_string(data, offset + name_offset)
                if value.startswith("/") and not value.startswith(SYSTEM_PREFIXES):
                    absolute.append(value)

        offset += cmdsize

    print(f"  {path.split('/')[-1]} {got}, {'signed' if signed else 'unsigned'}")

    # An executable has no install name for Homebrew to rewrite.
    if identity_size:
        (sizeofcmds,) = struct.unpack_from("<I", data, 20)
        name = f"{HOMEBREW_RUNTIME_LIB}/{path.split('/')[-1]}".encode()
        rewritten = (DYLIB_COMMAND_SIZE + len(name) + 1 + 7) // 8 * 8
        shortfall = (
            MACH_HEADER_64_SIZE + sizeofcmds - identity_size + rewritten - first_section
        )
        if shortfall > 0:
            fail(
                f"{path} has {shortfall} bytes too little Mach-O header space for the "
                f"install name Homebrew writes ({name.decode()}), so "
                "`brew install distributed-node` fails. The fork's release must link "
                "it with -headerpad_max_install_names."
            )

    # Native cgo artifacts must declare the agreed exact deployment target. A
    # higher value silently drops supported Macs; a lower value misstates support.
    if "--require-macos26" in flags and macos_versions != [MACOS_MINIMUM]:
        versions = ", ".join(
            f"{version >> 16}.{(version >> 8) & 0xFF}.{version & 0xFF}"
            for version in macos_versions
        )
        fail(
            f"{path} must declare exactly one macOS deployment target of 26.0; "
            f"got {versions or 'none'}"
        )

    if absolute:
        for value in absolute:
            print(f"    absolute path: {value}", file=sys.stderr)
        fail(
            f"{path} names absolute library paths outside the system prefixes, which "
            "tie it to the machine that built it. The fork's release must link it "
            "against the platform's own libraries."
        )

    if "--require-signature" in flags and not signed:
        fail(
            f"{path} carries no code signature. msb needs an ad-hoc signature with "
            "com.apple.security.hypervisor (msb-entitlements.plist) or it cannot open "
            "the Hypervisor framework: it installs, reports healthy, and fails at the "
            "first VM. The fork's release signs it."
        )


if __name__ == "__main__":
    main()
