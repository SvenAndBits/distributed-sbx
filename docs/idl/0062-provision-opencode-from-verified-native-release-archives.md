# Provision OpenCode from verified native release archives

Status: accepted 2026-11-03

## The Problem

The repository provisions the OpenCode CLI through npm, alongside its TypeScript toolkit. The npm
package selects a native executable; Node and npm are not runtime requirements for that executable.
OpenCode 2.2.5's binary tarballs exceed the CI npm proxy's hard-coded 100 MiB download limit, so CLI
installation fails before native tests start. Newer proxy releases retain that limit.

## Options Considered

- Patch and deploy the proxy to accept larger binary packages.
- **Provision the CLI from version-pinned official standalone archives, verifying committed
  checksums before installing the executable. Keep TypeScript dependencies on npm.**

## Rationale

The operator chose the standalone distribution instead of expanding this feature into a proxy
repair. OpenCode publishes a native CLI independently of npm; the repository needs the executable,
not npm's platform-selection wrapper. Plugin, client and schema packages remain ordinary npm
dependencies. The version continues to match the baseline in ADR 0037 ("Archive opencode
conversations through the service api", deleted).

## Notes

- CI proofs, fixture generation and images use the same pinned version and verified artifact
  identities. Updating the baseline also updates the platform checksums.
- Downloads fail on HTTP or checksum errors; they do not fall back to an unverified or latest
  executable. Provisioning does not start or replace a running OpenCode service.
- The proxy and its cache volumes are unchanged. macOS runner privacy authorization is a separate
  infrastructure requirement, not addressed by changing CLI distribution.
