# Require macOS 26 for all Mac components

Status: accepted 2026-11-07

## The Problem

Updating the toolchain and desktop shell changes platform requirements while native build scripts
still advertise macOS 11.

## Options Considered

- Retain older dependency lines to preserve older Mac support.
- Adopt the dependency-imposed macOS 13 floor.
- **Require macOS 26 for all Mac components.**

## Rationale

The operator chose macOS 26 rather than preserving older Mac compatibility during the dependency
refresh. One Mac floor covers the node, hubd, doctor and desktop hub; host mounts already require
macOS 26.

## Notes

- Align native deployment targets, desktop package metadata, checks, tests and operator
  documentation when implementing the update. This record does not claim those changes have already
  landed.
- Homebrew formulae and desktop package metadata declare the floor; native cgo builds set the
  deployment target. Pure-Go cross-compiled tarballs carry the documented support minimum and are
  checked in the packaging proof. Do not introduce a new runtime OS-version guard merely to make a
  pure-Go executable refuse older systems.
- Existing supported architectures and host/sandbox placement remain unchanged. Intel macOS does not
  gain sandbox support.
- Required local fixes and operator-data preservation are unaffected by the raised platform floor.
