# Provision pnpm from complete native release archives

Status: accepted 2026-11-08

## The Problem

The native pnpm source package brings Rust vendoring, optimized compilation and fat link-time
optimization into a cold development or CI toolchain installation. The selected stable pnpm release
also publishes native archives independently of npm's platform-selection launcher.

## Options Considered

- Build the selected release from its Rust sources through nixpkgs.
- Use an older pnpm release available in the package index.
- **Package the selected release's complete official native archives through the existing Nix
  output, with verified archive checksums.**

## Rationale

Official native archives avoid rebuilding the package manager while retaining the selected stable
version. Nix still owns downloading, verification and installation; no host toolchain or shared
cache service is changed. An older indexed release would not satisfy the dependency target.

This choice changes artifact packaging, not source optimizations, test settings or package-install
approvals. It does not depend on diagnosing a compiler defect.

## Notes

- Linux uses upstream's static musl executables; Apple Silicon uses the native macOS archive.
  Preserve executable bytes and Mac signatures rather than rewriting loaders or linking paths.
- Keep the complete adjacent `dist/` payload. The native executable locates its bundled node-gyp at
  `<executable directory>/dist/node-gyp-bin`; copying only the executable is incomplete.
- Preserve aliases and shell completions. Node-gyp and lifecycle scripts use the selected Node on
  PATH; the package manager does not add another Node runtime.
- Archive versions and checksums change together. HTTP or checksum errors fail installation without
  falling back to a source build, an npm launcher or another version.
- The prepared toolchain remains available to CI and repository sandbox consumers as described in
  [IDL 0064](0064-compose-prepared-ci-toolchains-with-independent-layers.md). Host and sandbox
  product placement and product release architectures are unchanged.
- Package checks exercise the real native CLI, frozen local dependencies, approved native addon
  compilation and explicit build refusal. Platform evaluation does not replace native execution.
