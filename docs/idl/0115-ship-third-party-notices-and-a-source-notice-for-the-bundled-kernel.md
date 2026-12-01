# Ship third-party notices and a source notice for the bundled kernel

Status: accepted 2026-12-01

## The Problem

The packages carry third-party code and none of its licence material. The `.deb`s, tarballs and
Homebrew archives install only the repository's own licence file. The Go modules and the Go runtime
linked into the binaries, three Apache `NOTICE` files, and the Rust crates in the sandbox runtime
require their notices to travel with the binary. The runtime's `libkrunfw` bundles a Linux kernel
under GPL-2.0-only, with library code under LGPL-2.1-only, and must be accompanied by its source or
an offer of it. The app does not ship the licences of its fonts and icons, and the container images
carry GPL programs from their Debian base.

## Options Considered

- Hand-maintained notice files.
- Attaching the kernel source archive to every release.
- **Generated notices per artefact, and a source notice that names the exact fork commit.**

## Rationale

A generated file cannot fall behind `go.sum` or the lockfiles; a hand-maintained one will. The fork
that builds the runtime is public, and the packages already pin the runtime release they carry, so a
notice naming that release's commit gives the same access as the download.

## Consequences

- The build generates a third-party notices file for each artefact from the modules and packages
  actually linked into it, and fails when a component has no licence text or a licence outside an
  allowlist. `.deb`s, tarballs, Homebrew archives, the app and both images carry it.
- Files copied in outside a dependency graph (fonts, icons, the PDF viewer's assets, the tools the
  sandbox image downloads) are declared by hand with the licence their own file states. The build
  fails on a copied file without a declaration; the allowlist does not apply to them.
- Every package with the runtime carries the GPL-2.0 and LGPL-2.1 texts and a notice naming the
  runtime release, the fork commit of the kernel and its patches, and where to get them. The fork's
  runtime archive gains the same texts.
- The app build copies the font and icon licences into the bundle.
- The image documentation says where the source of the Debian packages in an image is obtained.
- The copyright holder keeps the fork commit of every released runtime available.
