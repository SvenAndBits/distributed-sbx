# License under AGPL-3.0 and grant other licences individually

## Status

accepted 2026-12-01

## Context

The repository is confidential with all rights reserved. Its owner wants to publish it and keep the
ability to license it to individual parties on other terms. A licence audit found nothing linked
into a shipped binary, the app or the sandbox runtime whose licence prevents either; the two
obstacles were Claude Code in the sandbox image
([ADR 0062](0062-ship-no-agent-in-the-default-sandbox-image.md)) and the missing licence material
for bundled third-party components
([IDL 0115](../idl/0115-ship-third-party-notices-and-a-source-notice-for-the-bundled-kernel.md)).

## Decision

- The repository's own code is licensed under the GNU Affero General Public License, version 3
  only (`AGPL-3.0-only`).
- The copyright holder grants other licences individually. The README says so and names the
  contact.
- A contribution from anyone else is merged only after its author has signed a contributor
  agreement that lets the copyright holder license the contribution under other terms
  ([IDL 0116](../idl/0116-require-a-signed-contributor-agreement-before-merging.md)).
- Third-party components keep their own licences. Where a component offers a choice, the
  permissive one is taken (`dompurify`: Apache-2.0).

## Consequences

- Anyone may use, change and redistribute the product under the AGPL; running a changed version as
  a network service obliges them to offer its source to its users.
- "Version 3 only" keeps later licence versions a decision of the copyright holder.
- The right to grant other licences depends on every merged contribution being covered by the
  agreement; one uncovered contribution removes it for that code.
- Publishing the repository, its packages and its images is a separate step this record does not
  take.
