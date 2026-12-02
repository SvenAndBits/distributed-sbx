# Require a signed contributor agreement before merging

Status: superseded by
[IDL 0117](0117-sign-the-contributor-agreement-by-pull-request-with-a-signed-commit.md) 2026-12-02

## The Problem

Under [ADR 0063](../adr/0063-license-under-agpl-3-0-and-grant-other-licences-individually.md) the
copyright holder grants licences other than the AGPL. A contribution from someone else arrives under
the AGPL only, and a sign-off that certifies origin grants nothing further. Without an agreement,
the first merged outside contribution ends the ability to license that code on other terms.

## Options Considered

- A hosted agreement service.
- A pull request by each contributor that adds their name to a file, verified by a check.
- **A workflow in the repository that asks for a signature as a pull request comment and records it
  in a file.**

## Rationale

A hosted service keeps the signatures outside the repository and adds a dependency. A pull request
per contributor leaves the clearest record but asks the most of them. The workflow keeps the record
in a file the copyright holder owns and costs one comment; it runs only when a pull request opens or
a comment arrives.

## Consequences

- `CLA.md` holds the agreement. It grants the copyright holder the right to license a contribution
  under other terms.
- A workflow fails its status check on a pull request whose authors have not all signed, and
  comments with the agreement and the sentence to post. Signatures are recorded in a file in the
  repository. The copyright holder and bots are exempt.
- The check blocks a merge only when branch protection requires it; setting that is a step for the
  repository's owner.
