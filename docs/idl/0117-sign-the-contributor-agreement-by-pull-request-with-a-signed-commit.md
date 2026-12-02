# Sign the contributor agreement by pull request with a signed commit

Status: accepted 2026-12-02, supersedes
[IDL 0116](0116-require-a-signed-contributor-agreement-before-merging.md)

## The Problem

[IDL 0116](0116-require-a-signed-contributor-agreement-before-merging.md) had contributors sign
`CLA.md` with a pull request comment. A comment shows only that someone who controlled the account
at that moment typed a sentence, and the record of it lives in GitHub's comment store. Commits were
attributed by their author email, which anyone can write into a commit, so a commit's account was an
assertion, not a proof. The copyright holder relies on the agreement to license contributions on
other terms
([ADR 0063](../adr/0063-license-under-agpl-3-0-and-grant-other-licences-individually.md)) and wants
evidence that holds up without GitHub and authorship of every commit that GitHub has verified.

## Options Considered

- **A signing comment on a pull request**, recorded by a workflow (IDL 0116).
- **A pull request that adds a signature file in a commit signed with the contributor's own key, and
  verified signatures on every later commit.**

## Rationale

A signed commit binds the signature file to a key the contributor registered on their account; the
signature and the signed commit data can be verified by anyone, later and outside GitHub. Requiring
verified signatures on every later commit makes the account a commit counts for the one whose key
signed it, instead of the one whose email it carries. The project squash-merges, which replaces the
contributor's signed commit on the default branch by one GitHub signs, so the check copies the
signature and the signed data to the `cla-signatures` branch when it passes the signing pull
request.

The cost is a setup step, commit signing with an SSH or GPG key registered on GitHub, and one extra
pull request for each new contributor and for each new agreement version. Comment-based signing
costs one comment and no setup, and gives weaker evidence and no verified authorship. The
contributors the project expects are few, so the stronger evidence is worth the effort.

## Consequences

- A signer adds `.github/cla/signatures/<login>.md` in a pull request that changes nothing else. The
  file follows a fixed template with the login, account ID, agreement version, the SHA-256 of
  `CLA.md`, the date and the sentence of assent from `CLA.md`. Every commit in that pull request
  must be verified and committed by the pull request author, with signature and commit data of at
  most 4096 bytes each; commits made in GitHub's web editor are signed by GitHub, not by the
  signer's key, and are refused. Merging the pull request accepts the signature.
- When a valid signing pull request is merged, the check stores the account, the pull request
  number, the head commit, its signature and signed data as the API reports them, the verification
  time, the agreement version, its checksum and the object ID of `CLA.md` in a file of its own,
  `signatures/<login>/<commit>.json`, on the `cla-signatures` branch. Open pull requests are only
  checked, so they cannot fill the branch. A merged signing pull request that fails the check when
  it is merged is not recorded: the run fails and comments that a new signing pull request is
  needed.
- A signature counts only with its evidence: a signature file on the default branch for the current
  version, and a record on `cla-signatures` for the same account, agreement version and checksum
  whose stored file text equals that file.
- Every other pull request passes when its author has signed and every commit is verified for an
  account that has signed or for the repository owner; a commit made in GitHub's web editor counts
  only when its author account is the pull request author, because the documentation does not say
  whether a commit created through the API with a chosen author is also signed by GitHub. The owner,
  named by account ID in the script, and the bots `github-actions[bot]` and `dependabot[bot]`,
  listed by account ID, are exempt as pull request authors; a bot's commit in someone else's pull
  request does not count, and any other GitHub App signs like a person. Signature files are read
  only from the default branch.
- A new agreement version needs a new signing pull request; files for older versions stop counting.
- Removing a signature file stops future contributions from that account; licences granted for
  earlier contributions stay in force under `CLA.md`.
- The comment trigger and the `recheck` command are gone. The check runs on `pull_request_target`
  when a pull request into the default branch is opened, reopened, pushed to, marked ready, edited
  or merged, so editing the description re-runs it without write access.
- `.github/CODEOWNERS` makes the owner the code owner of all of `.github/`, `CLA.md` and `LICENSE`,
  because a workflow added in a pull request could set the `CLA` status itself; this requests the
  owner's review but blocks a merge only under a ruleset that requires code owner review, which
  `.github/rulesets/main.json` defines for when the repository can use rulesets.
- The status binds outside contributors only. Accounts with write access can write to
  `cla-signatures` and run workflows of their own, so write access goes only to trusted signers.
