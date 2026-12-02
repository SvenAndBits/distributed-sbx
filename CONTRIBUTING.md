# Contributing

## Contributor agreement

The author of a pull request signs the [contributor agreement](CLA.md) once, and so does every other
account a commit in it is attributed to. The agreement grants the copyright holder a licence to your
contribution, including the right to license it under terms other than the repository's licence,
`AGPL-3.0-only`. You keep the copyright.

To sign, post this sentence, alone, as a comment on the pull request:

```
I have read the CLA Document and I hereby sign the CLA
```

The `CLA` status of a pull request fails until the agreement covers every commit, and a pull request
is reviewed only after it passes. The check comments on the pull request with the agreement, the
sentence and what is missing. A signature is recorded with your GitHub account in
`signatures/cla.json` on the `cla-signatures` branch, and counts for the agreement version you
signed; a new version of `CLA.md` is signed again. Comment `recheck` to run the check again.

GitHub attributes a commit to the account that owns its author email, which anyone can write into a
commit. The check therefore anchors on the pull request's author:

- Your own commits are covered by your signature.
- A commit attributed to another account counts once that account has signed.
- A commit attributed to the repository owner or a bot in your pull request needs a signature GitHub
  shows as verified.
- In every case, you have signed as the pull request author and vouch for every commit in it.
- A commit whose author email is not linked to any GitHub account fails.
- Co-authors in `Co-authored-by:` trailers cannot be verified, and you vouch for them. A co-author
  who wants to be recorded signs by posting the same comment.

The repository owner's and bots' own pull requests need no signature.

## Changes

- Commit subjects and pull request titles are
  [Conventional Commits](https://www.conventionalcommits.org/) lines, for example `fix: stop sandbox
  VMs when the node stops`.
- Follow the rules and writing style in [`AGENTS.md`](AGENTS.md).
- Include a change file under `.changeset/`, as described in
  [`.agents/changes.md`](.agents/changes.md).
- Run `make ci` before opening a pull request.
