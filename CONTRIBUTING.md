# Contributing

## Contributor agreement

Every author of a commit in a pull request signs the [contributor agreement](CLA.md) once. The
agreement grants the copyright holder a licence to your contribution, including the right to license
it under terms other than the AGPL. You keep the copyright.

To sign, post this sentence, alone, as a comment on your pull request:

```
I have read the CLA Document and I hereby sign the CLA
```

The `CLA` check fails until every commit author has signed. A pull request is reviewed only after
the check passes. The check comments on the pull request with the agreement and the sentence. After
you sign, it records your GitHub account in `signatures/cla.json` on the `cla-signatures` branch and
runs again. Comment `recheck` to run it again by hand.

Commits must be linked to your GitHub account through their author email, or the check cannot match
them to a signature.

## Changes

- Follow [`AGENTS.md`](AGENTS.md): its rules, writing style and commit conventions apply to every
  contribution.
- Include a change file under `.changeset/`, as described in
  [`.agents/changes.md`](.agents/changes.md).
- Run `make ci` before opening a pull request.
