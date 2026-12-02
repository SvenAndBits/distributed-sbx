# Contributing

## Contributor agreement

You sign the [contributor agreement](CLA.md) once, before your first contribution is reviewed. It
grants the copyright holder a licence to your contributions, including the right to license them
under terms other than the repository's licence, `AGPL-3.0-only`. You keep the copyright.

You sign it with a pull request that adds a signature file in a commit signed with your own key.
Every later commit of yours is checked against that signature.

### Set up commit signing

1. Set your Git committer email to an address of your GitHub account that GitHub shows as verified,
   for example your `noreply` address: `git config --global user.email <address>`.
2. Register a signing key on GitHub and tell Git to use it:
   - **SSH key:** add the public key under **Settings → SSH and GPG keys → New SSH key** with key
     type **Signing Key**, then run `git config --global gpg.format ssh` and `git config --global
     user.signingkey ~/.ssh/id_ed25519.pub` (the path of your public key).
   - **GPG key:** the key must contain your committer email. Add the output of `gpg --armor --export
     <key id>` under **Settings → SSH and GPG keys → New GPG key**, then run `git config --global
     user.signingkey <key id>`.
3. Sign every commit: `git config --global commit.gpgsign true`.

A commit shows as **Verified** on GitHub when the setup works.

### Sign

1. Find your numeric GitHub account ID: `gh api user --jq .id`, or the `id` field of
   `https://api.github.com/users/<login>`.
2. Create `.github/cla/signatures/<login>.md`, with your login in lowercase in the file name, and
   this content. Replace `<login>` with your login as GitHub shows it, `<id>` with your account ID
   and `<date>` with today's date as `YYYY-MM-DD`:

```markdown
# Contributor agreement signature

I have read the Individual Contributor Licence Agreement of distributed-sbx and I sign it.

- GitHub login: <login>
- GitHub account ID: <id>
- Agreement version: 1
- Agreement SHA-256: b4426f5b2411dd11745f50aac204580785f09da45af224aa0f01c973579b6096
- Date: <date>
```

3. Commit the file with a signed commit, made locally, not in GitHub's web editor, and open a pull
   request that changes nothing else. To bring the branch up to date, rebase it locally: GitHub's
   **Update branch** button adds a merge commit made in the web editor, which a signing pull request
   refuses.

The `CLA` check verifies the file against this template and the current `CLA.md`, and that every
commit in the pull request is signed with a key of your account, with commit data of at most 4096
bytes. The copyright holder merges the pull request; merging accepts the signature. The check then
stores the evidence on the `cla-signatures` branch: your account, the pull request, the signed
commit with its signature and signed data as GitHub reports them, and the agreement's version and
checksum. The project squash-merges, so this evidence keeps your own signature after the merge. A
signature file counts only together with this evidence: if the check cannot record it, it comments
on the merged pull request, and you open a new signing pull request.

The check comments on a pull request with the exact file content to add when you have not signed.

### Contribute

A pull request passes the `CLA` check when its author has signed the current agreement, with a
signature file on the default branch and its evidence on `cla-signatures`, and every commit in it
carries a signature GitHub shows as verified for:

- an account that has signed in the same way,
- the repository owner, or
- for a commit made in GitHub's web editor, which GitHub signs itself: an author account that is the
  pull request author.

Apart from web editor commits, the commit's author email decides nothing, because anyone can write
any email into a commit. A commit without a verified signature, or signed for an account that has
not signed, fails with the commit named. Co-authors in `Co-authored-by:` trailers cannot be
verified, and the pull request author vouches for them. The repository owner's own pull requests,
and those of the bots `github-actions[bot]` and `dependabot[bot]`, need no signature; a bot's commit
in someone else's pull request fails like any commit of an account that has not signed. Any other
GitHub App's account signs like a person.

Push to the pull request or edit its description to run the check again, for example after your
signing pull request was merged.

A new version of `CLA.md` is signed again, with a pull request that replaces your signature file; a
file for an earlier version no longer counts. A renamed GitHub account signs again under the new
login.

To withdraw, ask the copyright holder to remove your signature file. Pull requests of yours are not
accepted after that; the licences you granted for contributions already submitted stay in force, as
`CLA.md` states.

## Changes

- Commit subjects and pull request titles are
  [Conventional Commits](https://www.conventionalcommits.org/) lines, for example `fix: stop sandbox
  VMs when the node stops`.
- Follow the rules and writing style in [`AGENTS.md`](AGENTS.md).
- Include a change file under `.changeset/`, as described in
  [`.agents/changes.md`](.agents/changes.md).
- Run `make ci` before opening a pull request.
