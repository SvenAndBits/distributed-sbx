# Contributing

## Contributor agreement

Every author of a commit in a pull request signs the [contributor agreement](CLA.md) once. The
agreement grants the copyright holder a licence to your contribution, including the right to license
it under terms other than the repository's licence, `AGPL-3.0-only`. You keep the copyright.

To sign, post this sentence, alone, as a comment on your pull request:

```
I have read the CLA Document and I hereby sign the CLA
```

The `CLA` status of a pull request fails until every commit author has signed, and a pull request is
reviewed only after it passes. The check comments on the pull request with the agreement, the
sentence and the accounts that have not signed. Your signature is recorded with your GitHub account
in `signatures/cla.json` on the `cla-signatures` branch. Comment `recheck` to run the check again.

Each commit's author email must be linked to a GitHub account. The check fails on a commit whose
author email is not linked to any account.

## Changes

- Commit subjects and pull request titles are
  [Conventional Commits](https://www.conventionalcommits.org/) lines, for example `fix: stop sandbox
  VMs when the node stops`.
- Follow the rules and writing style in [`AGENTS.md`](AGENTS.md).
- Include a change file under `.changeset/`, as described in
  [`.agents/changes.md`](.agents/changes.md).
- Run `make ci` before opening a pull request.
