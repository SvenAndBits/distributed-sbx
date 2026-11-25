# Keep the Distributed names as a convenience and version the edition on its own line

## Status

accepted 2026-11-24

## Context

The edition is copied from Distributed 8.17.0
([ADR 0054](0054-carve-the-sandbox-only-edition-out-of-distributed-8-17-0-as-an-independent-repository.md)).
Binary names, systemd and launchd units, data directories, configuration keys and
`.distributed/sandbox.yaml` appear throughout the code, packaging, tests and documentation. Renaming
them is a large mechanical change with no feature behind it.

The parent's Go module path is `github.com/gitii-labs/distributed/v8`. Go ties the `/v8` suffix to
major version 8, and the release tooling rewrites the suffix on a major release.

The operator decided that the edition has its own version number starting at 1, and that keeping the
names is only a convenience: the two repositories will diverge.

## Decision

- Binaries, units, data directories, configuration keys and `.distributed/sandbox.yaml` keep their
  Distributed names.
- Runtime identifiers that carry the parent owner's name stay as they are: the Keychain service
  names `com.github.gitii.distributed.*` and the launchd label `org.gitii.distributed.opencode`.
- The kept names promise no compatibility with the parent edition: its versions, wire protocol, REST
  API, configuration and database are not supported by this edition after the baseline.
- The two editions cannot be installed on the same machine.
- The edition is versioned on its own line. The first release is `1.0.0`.
- The Go module path is `github.com/SvenAndBits/distributed-sbx`, without a major-version suffix, as
  Go requires for a version 1.

Rejected: renaming binaries, units, data directories and configuration, because the operator wants
no rename work; continuing the parent's version line, because the editions diverge.

## Consequences

- An operator cannot tell the editions apart by binary or unit name. Release artifacts, the Homebrew
  tap and image paths name the edition's repository.
- Installing this edition on a machine with the parent edition replaces or conflicts with the
  parent's binaries, units and data directories.
- Every Go import changes once, in one mechanical commit.
- The release tooling must compute `1.0.0` without a prior tag and without a `/vN` module suffix.
