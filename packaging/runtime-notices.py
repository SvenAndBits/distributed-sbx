#!/usr/bin/env python3
"""Regenerate packaging/runtime-notices/, the licence material of the sandbox runtime.

The runtime is a release archive of the fork gitii-labs/microsandbox: `msb`
with the guest agent `agentd` embedded, the Go FFI library, and `libkrunfw`,
which bundles a GPL-2.0-only Linux kernel and is itself LGPL-2.1-only. The
archive carries no licence files, so `packaging/runtime-fetch.sh` adds the
files written here to every runtime tree it fetches (IDL 0115):

  LICENSE                       the fork's Apache-2.0 licence
  LICENSE-GPL-2.0-only          the kernel's licence, from the libkrunfw fork
  LICENSE-LGPL-2.1-only         libkrunfw's licence, from the libkrunfw fork
  SOURCE                        the release, the fork commits, the kernel
                                version and patches, and where their source is
  THIRD_PARTY_NOTICES           the Rust crates linked into msb, agentd and the
                                FFI library, with their licence and notice texts
  COPYRIGHT-rust-library.html   the Rust standard library's notices (with musl,
                                which agentd links statically), from the toolchain

Everything is read from the fork at the commit `setup/microsandbox.go` pins,
never written down here: the libkrunfw submodule commit, its kernel version and
patch series, the Rust toolchain and cargo invocations of the fork's
runtime-release workflow, and the crates `cargo tree` resolves for them. The
crate list is computed by cargo in the Rust toolchain's own container image, so
this needs Docker and network access; it is run by hand after the pin moves,
and `packaging/runtime-notices_test.sh` fails until it has been.

Fails when a crate's licence is outside the allowlist below.

Usage: packaging/runtime-notices.py   (from the repository root)
"""

import json
import os
import re
import shutil
import subprocess
import sys
import tempfile

FORK = "gitii-labs/microsandbox"
OUT = "packaging/runtime-notices"

# The cargo builds of the fork's runtime-release workflow, as
# (package, cargo flags, targets). Each flag string must appear in the workflow
# at the pinned commit, so a changed invocation fails here instead of yielding a
# crate list for a build nobody runs. agentd is built for musl and embedded in
# msb (`embed-binaries`).
BUILDS = [
    (
        "microsandbox-cli",
        "--no-default-features --features net,ssh,embed-binaries -p microsandbox-cli",
        ["x86_64-unknown-linux-gnu", "aarch64-unknown-linux-gnu", "aarch64-apple-darwin"],
    ),
    (
        "microsandbox-go",
        "-p microsandbox-go",
        ["x86_64-unknown-linux-gnu", "aarch64-unknown-linux-gnu", "aarch64-apple-darwin"],
    ),
    (
        "microsandbox-agentd",
        "-p microsandbox-agentd",
        ["x86_64-unknown-linux-musl", "aarch64-unknown-linux-musl"],
    ),
]

# Permissive licences, as SPDX identifiers: what the repository's own licence
# and individual licences (ADR 0063) can both carry.
ALLOWED = {
    "0BSD", "Apache-2.0", "Apache-2.0 WITH LLVM-exception", "BSD-2-Clause",
    "BSD-3-Clause", "BSL-1.0", "CC0-1.0", "CDLA-Permissive-2.0", "ISC", "MIT",
    "MIT-0", "Unicode-3.0", "Unlicense", "Zlib",
}

# Weak-copyleft crates accepted by name. MPL-2.0 is file-scoped: it asks that
# recipients of the binary are told where the crate's source is, which every
# crate's section in THIRD_PARTY_NOTICES does.
ACCEPTED = {("option-ext", "MPL-2.0")}

NOTICE_FILE = re.compile(r"^(licen[cs]e|copying|notice|patents|unlicense)([-._].*)?$", re.I)

# Files of the libkrun fork (the VMM statically linked into msb) that carry the
# licences of what it embeds besides its own code: the EDK2 firmware on arm64
# and the jsmn parser compiled into the guest init. Paths at its checkout root.
LIBKRUN_EXTRA = ["edk2/License.txt", "edk2/Sources.txt"]
LIBKRUN_JSMN = "init/jsmn.h"

RULE = "=" * 80


def run(*args, cwd=None):
    return subprocess.run(args, cwd=cwd, check=True, capture_output=True, text=True).stdout


def pin():
    text = open("setup/microsandbox.go").read()
    tag = re.search(r'MicrosandboxRuntimeTag = "([^"]+)"', text).group(1)
    ref = re.search(r'MicrosandboxForkRef = "([0-9a-f]{40})"', text).group(1)
    return tag, ref


def checkout(work, ref):
    src = os.path.join(work, "src")
    os.makedirs(src)
    run("git", "init", "-q", cwd=src)
    run("git", "remote", "add", "origin", f"https://github.com/{FORK}.git", cwd=src)
    run("git", "fetch", "-q", "--depth", "1", "origin", ref, cwd=src)
    run("git", "checkout", "-q", "FETCH_HEAD", cwd=src)
    run("git", "submodule", "update", "-q", "--init", "--depth", "1", "vendor/libkrunfw", cwd=src)
    return src


def spdx_terms(expr):
    """Returns the alternatives of an SPDX expression, each a list of licences
    that apply together. `/` is the old spelling of OR; operators are matched
    without regard to case. Raises ValueError for an expression that does not
    parse completely: a licence check that read only part of it would pass
    licences it never looked at."""
    tokens = re.findall(r"\(|\)|/|[^\s()/]+(?:\s+(?i:WITH)\s+[^\s()/]+)?", expr)
    pos = 0

    def peek():
        return tokens[pos].upper() if pos < len(tokens) else None

    def parse_or():
        nonlocal pos
        alts = parse_and()
        while peek() in ("OR", "/"):
            pos += 1
            alts = alts + parse_and()
        return alts

    def parse_and():
        nonlocal pos
        alts = parse_atom()
        while peek() == "AND":
            pos += 1
            right = parse_atom()
            alts = [a + b for a in alts for b in right]
        return alts

    def parse_atom():
        nonlocal pos
        token = peek()
        if token in (None, ")", "/", "OR", "AND", "WITH"):
            raise ValueError(f"unparsable licence expression {expr!r}")
        pos += 1
        if token == "(":
            alts = parse_or()
            if peek() != ")":
                raise ValueError(f"unparsable licence expression {expr!r}")
            pos += 1
            return alts
        return [[re.sub(r"\s+(?i:WITH)\s+", " WITH ", tokens[pos - 1])]]

    alts = parse_or()
    if pos != len(tokens):
        raise ValueError(f"unparsable licence expression {expr!r}")
    return alts


def allowed_terms(name, expr):
    """The alternatives of the expression whose licences are all allowed; none
    for an expression that does not parse."""
    try:
        alts = spdx_terms(expr)
    except ValueError:
        return []
    return [alt for alt in alts if all(lic in ALLOWED or (name, lic) in ACCEPTED for lic in alt)]


def standard_text(docs, lic):
    """The path of a licence's standard text in the Rust toolchain's docs."""
    return os.path.join(docs, "licenses", lic.split(" WITH ")[0] + ".txt")


def notice_files(directory):
    return sorted(
        os.path.join(directory, f)
        for f in os.listdir(directory)
        if NOTICE_FILE.match(f) and os.path.isfile(os.path.join(directory, f))
    )


def main():
    tag, ref = pin()
    work = tempfile.mkdtemp(prefix="runtime-notices.")
    try:
        generate(work, tag, ref)
    finally:
        shutil.rmtree(work, ignore_errors=True)


def generate(work, tag, ref):
    src = checkout(work, ref)
    krunfw = os.path.join(src, "vendor/libkrunfw")
    krunfw_ref = run("git", "rev-parse", "HEAD:vendor/libkrunfw", cwd=src).strip()
    krunfw_url = re.search(
        r'\[submodule "vendor/libkrunfw"\][^\[]*url = (\S+)', open(os.path.join(src, ".gitmodules")).read()
    ).group(1).removesuffix(".git")

    workflow = open(os.path.join(src, ".github/workflows/runtime-release.yml")).read()
    toolchain = re.search(r'RUST_TOOLCHAIN: "?([0-9.]+)"?', workflow).group(1)
    krunfw_version = re.search(r'LIBKRUNFW_VERSION: "([^"]+)"', workflow).group(1)
    for _, flags, _ in BUILDS:
        if flags not in workflow:
            sys.exit(f"runtime-release.yml at {ref} no longer runs `cargo build ... {flags}`; update BUILDS.")

    makefile = open(os.path.join(krunfw, "Makefile")).read()
    kernel = re.search(r"^KERNEL_VERSION = (\S+)", makefile, re.M).group(1)
    kernel_url = f"https://cdn.kernel.org/pub/linux/kernel/v{kernel.split('-')[1].split('.')[0]}.x/{kernel}.tar.gz"
    kernel_sha = None
    for line in open(os.path.join(src, ".github/kernel-tarballs.sha256")):
        fields = line.split()
        if len(fields) == 2 and fields[1] == f"{kernel}.tar.gz":
            kernel_sha = fields[0]
    if not kernel_sha:
        sys.exit(f".github/kernel-tarballs.sha256 at {ref} has no digest for {kernel}.tar.gz")
    patches = sorted(p for p in os.listdir(os.path.join(krunfw, "patches")) if re.match(r"0.*\.patch$", p))

    # cargo runs in the toolchain's image with the checkout and its cargo home
    # at the same paths as here, so the manifest paths it prints are paths here.
    cargo_home = os.path.join(work, "cargo")
    toolchain_docs = os.path.join(work, "rust-doc")
    os.makedirs(cargo_home)
    os.makedirs(toolchain_docs)
    trees = []
    for _, flags, targets in BUILDS:
        for target in targets:
            trees.append(
                f"cargo tree --locked -e normal --prefix none --format '{{p}}\t{{l}}' --target {target} {flags}"
            )
    script = "set -euo pipefail\n" + "\n".join(
        [
            f"cargo metadata --locked --format-version 1 >{work}/metadata.json",
            "{ " + "; ".join(trees) + f"; }} >{work}/tree.txt",
            f'cp -R "$(rustc --print sysroot)/share/doc/rust/." {toolchain_docs}/',
        ]
    )
    subprocess.run(
        [
            "docker", "run", "--rm", "-v", f"{work}:{work}", "-w", src, "-e", f"CARGO_HOME={cargo_home}",
            "--user", f"{os.getuid()}:{os.getgid()}",
            f"rust:{toolchain}-slim", "bash", "-c", script,
        ],
        check=True,
    )

    metadata = json.load(open(os.path.join(work, "metadata.json")))
    packages = {(p["name"], p["version"]): p for p in metadata["packages"]}

    # Linked crates: proc-macros run in the compiler and are not linked.
    linked = set()
    for line in open(os.path.join(work, "tree.txt")):
        head = line.rstrip("\n").split("\t")[0]
        if not head or "(proc-macro)" in head:
            continue
        name, version = head.split()[:2]
        linked.add((name, version.removeprefix("v")))

    failures = []
    fallback_texts = set()
    summary = []
    sections = []
    libkrun_root = None
    for name, version in sorted(linked):
        package = packages[(name, version)]
        expr = package.get("license") or ""
        alts = allowed_terms(name, expr) if expr else []
        if not alts:
            failures.append(f"{name} {version}: licence '{expr or 'none declared'}' is not allowed")
            continue
        directory = os.path.dirname(package["manifest_path"])
        source = package.get("source")
        if source is None:
            origin = f"https://github.com/{FORK}/tree/{ref}/{os.path.relpath(directory, src)}"
        elif source.startswith("git+"):
            repo, rev = re.match(r"git\+([^?#]+)\?rev=[^#]*#([0-9a-f]+)", source).groups()
            origin = f"{repo}/tree/{rev}"
        else:
            origin = f"https://crates.io/crates/{name}/{version}"

        files = notice_files(directory)
        note = ""
        if not files and source is None:
            # A crate of the fork's own workspace, under the fork's licence.
            note = "Licence text: LICENSE, the fork's Apache-2.0 licence, in this directory."
        if not files and not note and source and source.startswith("git+"):
            # A crate of a git repository: the repository root holds the licence.
            root = directory
            while root != cargo_home and not os.path.exists(os.path.join(root, ".cargo-ok")):
                root = os.path.dirname(root)
            files = notice_files(root)
            if "gitii-labs/libkrun" in source:
                libkrun_root = root
        if not files and not note:
            # Take the first allowed alternative the toolchain has the texts of.
            texts = [alt for alt in alts if all(os.path.isfile(standard_text(toolchain_docs, lic)) for lic in alt)]
            if not texts:
                failures.append(f"{name} {version}: no licence file, and no standard text of '{expr}' to stand in")
                continue
            note = "The crate carries no licence file; the standard text of " + " and ".join(texts[0]) + " is below."
            fallback_texts.update(texts[0])
        summary.append(f"{name + ' ' + version:<52} {expr}")
        sections.append((name, version, expr, origin, files, note))

    if failures:
        sys.exit("Runtime crate licence check failed:\n  " + "\n  ".join(failures))

    licence_texts = {}
    for lic in sorted(fallback_texts):
        licence_texts[lic] = open(standard_text(toolchain_docs, lic)).read()

    out = []
    out.append(f"Third-party software in the sandbox runtime {tag}")
    out.append(f"Runtime release: {tag} ({FORK} commit {ref})")
    out.append("")
    out.append("bin/msb (with the guest agent agentd embedded) and the Go FFI library in lib/ are")
    out.append("built from the Rust crates listed below, as resolved by the fork's Cargo.lock for")
    out.append("the runtime release's builds. Their licence and notice texts follow the list.")
    out.append("The Rust standard library's notices are in COPYRIGHT-rust-library.html; libkrunfw")
    out.append("and the Linux kernel are described in SOURCE.")
    out.append("")
    out.extend(summary)
    printed = {}
    for name, version, expr, origin, files, note in sections:
        out += ["", RULE, f"{name} {version}", f"Licence: {expr}", f"Source: {origin}"]
        if note:
            out.append(note)
        for path in files:
            text = open(path, errors="replace").read().rstrip("\n")
            # A text already printed for another crate is named, not repeated:
            # most crates carry the same Apache-2.0 and MIT texts.
            first = printed.setdefault(text, f"{os.path.basename(path)} of {name} {version}")
            if first.endswith(f" of {name} {version}"):
                out += ["", f"--- {os.path.basename(path)} ---", text]
            else:
                out += ["", f"--- {os.path.basename(path)}: the same text as the {first} above ---"]
        if libkrun_root and name == "msb_krun":
            for rel in LIBKRUN_EXTRA:
                out += ["", f"--- {rel} ---", open(os.path.join(libkrun_root, rel)).read().rstrip("\n")]
            jsmn = open(os.path.join(libkrun_root, LIBKRUN_JSMN)).read()
            out += ["", f"--- {LIBKRUN_JSMN} (licence header) ---", jsmn[: jsmn.index("*/") + 2]]
    if licence_texts:
        out += ["", RULE, "Standard licence texts, for the crates above that carry no licence file"]
        for lic, text in licence_texts.items():
            out += ["", f"--- {lic} ---", text.rstrip("\n")]

    if os.path.isdir(OUT):
        shutil.rmtree(OUT)
    os.makedirs(OUT)
    with open(os.path.join(OUT, "THIRD_PARTY_NOTICES"), "w") as f:
        f.write("\n".join(out) + "\n")
    shutil.copyfile(os.path.join(src, "LICENSE"), os.path.join(OUT, "LICENSE"))
    shutil.copyfile(os.path.join(krunfw, "LICENSE-GPL-2.0-only"), os.path.join(OUT, "LICENSE-GPL-2.0-only"))
    shutil.copyfile(os.path.join(krunfw, "LICENSE-LGPL-2.1-only"), os.path.join(OUT, "LICENSE-LGPL-2.1-only"))
    shutil.copyfile(
        os.path.join(toolchain_docs, "COPYRIGHT-library.html"), os.path.join(OUT, "COPYRIGHT-rust-library.html")
    )

    patch_lines = [f"  patches/{p}" for p in patches]
    source_notice = f"""Source of the sandbox runtime
Runtime release: {tag} ({FORK} commit {ref})

This directory is the sandbox runtime of release {tag} of {FORK},
https://github.com/{FORK}/releases/tag/{tag}
built from commit {ref}:
https://github.com/{FORK}/tree/{ref}

bin/msb, the guest agent embedded in it and lib/libmicrosandbox_go_ffi are
licensed under Apache-2.0 (LICENSE). The Rust crates they link are listed with
their licences in THIRD_PARTY_NOTICES.

lib/libkrunfw is libkrunfw {krunfw_version}, licensed under LGPL-2.1-only
(LICENSE-LGPL-2.1-only). It contains a Linux kernel, licensed under
GPL-2.0-only (LICENSE-GPL-2.0-only). Both are built from commit
{krunfw_ref} of {krunfw_url},
the libkrunfw submodule (vendor/libkrunfw) of the microsandbox commit above:
{krunfw_url}/tree/{krunfw_ref}
Source archive: {krunfw_url}/archive/{krunfw_ref}.tar.gz

The kernel is Linux {kernel.removeprefix('linux-')}, from
{kernel_url}
SHA-256 {kernel_sha}
with these patches of that libkrunfw commit applied in order by
scripts/apply-kernel-patches.sh, and configured by config-libkrunfw_x86_64
(amd64) or config-libkrunfw_aarch64 (arm64, also for Apple Silicon):
{chr(10).join(patch_lines)}

The build steps are the runtime-release workflow of the microsandbox commit
above (.github/workflows/runtime-release.yml): `make` in vendor/libkrunfw.
"""
    with open(os.path.join(OUT, "SOURCE"), "w") as f:
        f.write(source_notice)
    print(f"wrote {OUT} for {tag}: {len(sections)} crates, kernel {kernel}, {len(patches)} patches")


if __name__ == "__main__":
    main()
