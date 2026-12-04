# Releasing

A release is cut by hand: in the repository's **Actions** tab, select **Release** and **Run
workflow** on `main`. `.github/workflows/release.yml` runs only on that dispatch, only from `main`,
and one run at a time. It builds on GitHub-hosted runners, boots no VM and runs no smoke suite.

## What a run does

1. **Prepare and tag.** `check-push-token` first checks `RELEASE_PUSH_TOKEN` (see
   [The release push token](#the-release-push-token)). Then `prepare` runs knope's `prepare-release`
   workflow (`knope.toml`): it reads `.changeset/`, computes the version, writes a `## X.Y.Z
   (YYYY-MM-DD)` section at the top of `CHANGELOG.md` (that heading shape is how the next release
   finds the insertion point), deletes the change files and writes the versioned manifests.
   `prepare` commits that as `chore: release vX.Y.Z`, tags it `vX.Y.Z` and hands both to `push` as a
   git bundle; `push` checks them and pushes both atomically to `main`. This is the only commit the
   workflow adds; every later job builds the tag. A run without change files fails in `prepare` and
   publishes nothing.
2. **Build.** Each artifact is built on the cheapest runner that can produce it:
   - The sandbox-capable Linux node (`make sandbox-node`) is a cgo binary linked against the
     target's glibc, so it is built outside devbox on a runner of its own architecture
     (`ubuntu-24.04`, `ubuntu-24.04-arm`), in an `ubuntu:22.04` container that keeps the node
     package's glibc floor at 2.35.
   - One `macos-26` runner (Apple Silicon, macOS 26 SDK) builds the Apple Silicon node, the macOS
     hubd for arm64 and amd64 (`make darwin-hubd`, cgo against the Security framework) and the
     desktop app's `.dmg` (`make app`).
   - One `ubuntu-24.04` job packages everything inside devbox: it fetches the sandbox runtimes
     (`packaging/runtime-fetch.sh`), builds the guest image for amd64 and arm64 (`make
     guest-image`), then runs `make deb`, `make tarball`, `make brew` and `make app` for the Linux
     desktop app. Every hand-in from the other runners is verified again before it is packaged.
3. **Images.** The hubd image for `linux/amd64` and `linux/arm64`, and the sandbox image when its
   version is new (see [The sandbox image](#the-sandbox-image)).
4. **Publish.** Once every asset and the hubd image are built: `SHA256SUMS` over all assets, the
   desktop cask (`packaging/homebrew/cask.sh`), the GitHub release for the tag with the changelog
   section as its notes, the hubd image's `latest` tag, and the formulae and cask pushed to the tap.

If `push` fails, **Re-run failed jobs** runs it again with the bundle `prepare` uploaded, which is
kept for 7 days. A push that reached GitHub before the job failed is repeated without change. When
`main` has moved since the dispatch, the push is refused because it is not a fast-forward; then
dispatch a new release, which prepares the same version on the new `main`. The same applies once the
bundle has expired.

If a job fails after the tag is pushed, use **Re-run failed jobs** on the same run: only the failed
jobs and the jobs that depend on them run again, from the tag. Every step of the publish job can be
repeated: an existing release gets its assets replaced (`gh release upload --clobber`) and its
title, notes and latest mark set again, the hubd image's `latest` is written again, and a tap that
already holds the rendered files is left as it is. **Re-run all jobs** instead runs prepare again on
the commit the run was dispatched from, which still has the change files: knope prepares the same
version again and, once the tag was pushed, the job fails creating the tag, which already exists, so
nothing is pushed or rebuilt. If the tag was never pushed, the run prepares and pushes the release
as a new run would. Nothing is public until the publish job creates the release.

`PACKAGING_REHEARSAL=1` builds packages without the hand-ins, with nodes that cannot sandbox; a
release never sets it.

## What is published where

| What                                                                                                                    | Where                                                  |
| ----------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| `.deb` for node, hubd and doctor (amd64, arm64); desktop app `.deb` (amd64)                                             | the GitHub release `vX.Y.Z`                            |
| Tarballs for node (Linux amd64/arm64, macOS arm64), hubd and doctor (Linux and macOS), Claude Desktop helper (macOS)    | the GitHub release                                     |
| Desktop app `.dmg` and `.app.tar.gz` (Apple Silicon)                                                                    | the GitHub release                                     |
| `SHA256SUMS` over every asset                                                                                           | the GitHub release                                     |
| hubd image, `X.Y.Z` and `latest`                                                                                        | `ghcr.io/svenandbits/distributed-sbx/distributed-hubd` |
| Sandbox image, `X.Y.Z`, `X.Y.Z-amd64`, `X.Y.Z-arm64` and `latest`                                                       | `ghcr.io/svenandbits/distributed-sandbox`              |
| Formulae `distributed-node`, `distributed-hubd`, `distributed-doctor`, `distributed-claude-desktop`; cask `distributed` | the tap `SvenAndBits/homebrew-distributed-sbx`         |

The repository, the tap and both container packages are public.

The doctor asks the GitHub REST API for a release without a credential
(`repos/SvenAndBits/distributed-sbx/releases/latest`, or `releases/tags/<tag>`; `ReleaseRepo` in
`doctor/update.go`): the latest is the release GitHub marks latest. GitHub answers 60 such requests
an hour from one address. On Linux the doctor downloads the `.deb`s and `SHA256SUMS` over HTTPS from
the release and checks each package against `SHA256SUMS` before installing; on macOS it installs
from the tap, which it derives from the same name with `homebrew-` before the repository. Container
installs pull `distributed-hubd` at the release's version. The formulae and the cask name the
release assets' public URLs with their SHA-256, which Homebrew downloads and checks itself. An
operator needs no GitHub account: `brew tap`, `brew trust` for the tap, and `docker pull` work
without a login.

## Secrets and settings

The workflow refuses to run in a repository other than `ReleaseRepo`: the formulae, the doctor and
the image names all point there.

| Secret or setting                                                  | Purpose                                                                                                                                                                                                                                                                                                                                  |
| ------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `RELEASE_PUSH_TOKEN` (repository secret)                           | Pushes the release commit to `main` and the `vX.Y.Z` tag. A fine-grained token of the repository admin; see [The release push token](#the-release-push-token). The `check-push-token` job checks before anything is built that the secret is set and that Git can push with it.                                                          |
| `TAP_TOKEN` (repository secret)                                    | Pushes the formulae and the cask to the tap, which the workflow's own token cannot write. A fine-grained token for `SvenAndBits/homebrew-distributed-sbx` only, with **Contents: read and write**. Prepare checks before anything is tagged that the token can push to the tap repository (`gh api repos/<tap> --jq .permissions.push`). |
| The tap repository `SvenAndBits/homebrew-distributed-sbx`          | Must exist, public; it may be empty. The workflow replaces `Formula/`, `Casks/` and `README.md` and pushes to `main`.                                                                                                                                                                                                                    |
| `GITHUB_TOKEN` permissions                                         | Requested per job in the workflow: `contents: write` to push the `sandbox-image/*` tags and to create the release; `packages: write` to push the images. `prepare` and `push` only read with it. No repository default needs changing.                                                                                                   |
| Branch and tag rules on `main` and `v*`                            | The release commit goes straight to `main` with `RELEASE_PUSH_TOKEN`, which the ruleset lets through by the admin role bypass. The `v*` and `sandbox-image/*` tags are created without a tag ruleset; one that restricts tag creation would refuse the `sandbox-image/*` push made with the workflow token.                              |
| Actions minutes                                                    | The repository is public, so jobs on GitHub's standard hosted runners are not billed.                                                                                                                                                                                                                                                    |
| Package access for `distributed-sandbox`, if it was pushed by hand | A package created outside this workflow is not linked to the repository. Grant the repository **Write** under the package's **Manage Actions access**, or the push is refused.                                                                                                                                                           |

The sandbox runtime comes from the public `gitii-labs/microsandbox` release that
`setup/microsandbox.go` pins, and its Go SDK from the public module proxy; neither needs a token.

### The contributor agreement check

`.github/workflows/cla.yml` sets the commit status `CLA` on every pull request into the default
branch ([CONTRIBUTING.md](../CONTRIBUTING.md)). `pull_request_target` runs the workflow file of the
pull request's base branch, so the job runs only when the base is the default branch; a pull request
into another branch gets no `CLA` status. Code from such a branch reaches `main` only through a pull
request into `main`, which is checked; when the owner opens it, the owner is exempt and vouches for
its commits.

GitHub blocks `pull_request_target` on public repositories unless an Actions policy allows it; a
blocked run ends as a startup failure and sets no `CLA` status. `.github/actions-policies/cla.json`
defines the policy for `.github/workflows/cla.yml`, and it is applied to the repository. The policy
allows `pull_request_target` and no other event for that workflow. GitHub's documentation does not
state whether its default block still applies to the other workflows once a repository has a policy;
code owner review of `.github/` covers a workflow that adds the trigger. The command that applies
the policy:

```
gh api --method POST repos/SvenAndBits/distributed-sbx/actions/policies --input .github/actions-policies/cla.json
```

Signature files live in `.github/cla/signatures/` on the default branch. When a signing pull request
is merged, the workflow stores its evidence as one file per signing commit on the `cla-signatures`
branch, which it creates with the first one; that branch must stay without rules and outside every
ruleset, because the workflow's token commits to it. A signature file counts only with matching
evidence.

If the evidence write fails after a merge, the run on the `closed` event fails. Re-run the failed
job from the Actions tab: it reads the merged pull request again and writes the evidence, once per
commit. Recovery this way is impossible when the signed commit no longer verifies (the key was
removed from the account before GitHub stored the verification record), when the contributor's
account was renamed or deleted, or when the default branch's check or `CLA.md` changed since the
merge. Then the contributor opens a new signing pull request that replaces the signature file. A
merged signing pull request that fails the check is not recorded either: the run fails and comments
on the pull request that a new signing pull request is needed.

`.github/CODEOWNERS` names the owner as code owner of everything under `.github/` (every workflow,
the check, the signature files, the ruleset, the Actions policy and the `CODEOWNERS` file itself),
`CLA.md` and `LICENSE`, and of nothing else. Any workflow can set a commit status, so a workflow
added in a pull request could set `CLA` itself; code owner review of `.github/` covers that. GitHub
requests the owner's review on every pull request that changes these paths. It blocks a merge only
under a rule that requires review from code owners, which rulesets provide.

The `CLA` status binds outside contributors. Anyone with write access to the repository is trusted:
they can push to `cla-signatures`, push branches that run workflows of their own and set statuses.
Write access is therefore given only to people who have signed and are trusted.

`.github/rulesets/main.json` defines the ruleset for the default branch, and it is applied to the
repository: the `CLA` status and the code owner review block a merge. The command that applies it:

```
gh api --method POST repos/SvenAndBits/distributed-sbx/rulesets --input .github/rulesets/main.json
```

The same file can be imported under **Settings → Rules → Rulesets → New ruleset → Import a
ruleset**. It requires a pull request with review from code owners and squash merges only, the
status `CLA` from the GitHub Actions app, and forbids force pushes and deleting the branch. A test
in `.github/cla/check.test.mjs` keeps the required status equal to the one the workflow sets.

Who the ruleset blocks:

- The owner is the only code owner and cannot approve their own pull request. The ruleset lets the
  repository admin role bypass it (`RepositoryRole` with ID 5, the ID GitHub uses for the admin
  role; the REST documentation does not list it, so check the bypass list in the settings after
  applying).
- The release workflow pushes the release commit straight to `main`: a push is not a pull request
  and carries no `CLA` status, so the ruleset refuses the workflow token. The push uses
  `RELEASE_PUSH_TOKEN`, a token of the owner, which passes through the admin role bypass.

GitHub's "Require signed commits" rule is not part of the ruleset. Added later, it also applies to
the release workflow's push to `main`, whose release commit the workflow makes with `git` and does
not sign, and to the squash commits GitHub creates, which GitHub signs.

### The release push token

`RELEASE_PUSH_TOKEN` is a fine-grained personal access token that the owner (the repository admin)
creates under **Settings → Developer settings → Personal access tokens → Fine-grained tokens**:

- **Repository access:** only `SvenAndBits/distributed-sbx`.
- **Permissions:** **Contents: read and write**; **Metadata: read** is added automatically. No other
  permission, in particular not **Workflows**, the permission to edit workflow files
  ([Managing your personal access tokens](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens)).
- **Expiration:** a date, not "No expiration". Before it passes, regenerate the token and replace
  the secret.

Store it as the repository secret `RELEASE_PUSH_TOKEN`.

Two jobs receive the secret. `check-push-token` runs only the runner's `git`; `push` runs only
`actions/checkout`, `actions/download-artifact` and `packaging/release/check-release-commit.sh` with
the `rewrite-module-path.pl` beside it, both from its checkout of the dispatched commit, which is
already on `main`:

- `check-push-token` runs first and fails the release before anything is built when the secret is
  missing or Git cannot push with it. The check is a dry-run push to a branch name that does not
  exist: Git asks the repository's receive-pack for its refs and sends nothing, so no ref is created
  or changed. It fails for a missing, expired or revoked token and for one without access to the
  repository. That GitHub also refuses the dry run for a token with read access only is observed
  behaviour that GitHub does not document.
- `push` downloads the bundle `prepare` built, requires it to hold only the release commit and its
  tag, and runs `check-release-commit.sh` on them. The script accepts one commit whose only parent
  is the dispatched commit, with the subject `chore: release vX.Y.Z`, tagged `vX.Y.Z` with the
  message `vX.Y.Z` for the version `prepare` computed, and with these changes only:
  - each versioned manifest of `knope.toml`: its `"version"` line, replaced in place, to `X.Y.Z`;
  - `CHANGELOG.md`: added lines;
  - `.changeset/*.md`: deleted;
  - `go.mod` and Go files: only when `X` is above the major of the module path, and then each
    changed line only with the module path rewritten to the new major
    (`packaging/release/prepare-go-major.sh`). The module line must name the new path, and no Go
    file may still name the old path in quotes.

  The version is `X.Y.Z` without a pre-release suffix, which `prepare-go-major.sh` refuses as well.
  No changed file may contain a NUL byte, no file changes mode and no other file is added, changed
  or removed. The lines added to `CHANGELOG.md` are free text and pass unchecked. Then the job
  pushes the commit to `main` and the tag in one atomic, unforced push.

`prepare` never sees the secret. It runs devbox, the web package's install scripts and knope, and
any of those could otherwise reach a secret of a later step in the same job through `$GITHUB_ENV`,
`$GITHUB_PATH`, the git configuration and its hooks, or a process left running. The checkouts do not
persist the workflow token in `.git/config` (`persist-credentials: false`), and the push hands the
token to the one `git push` through `GIT_CONFIG_*` environment variables.
`packaging/release/release_push_test.py` and `packaging/release/check-release-commit_test.sh` keep
these properties.

Why this token passes the ruleset: a ruleset's bypass list can name repository roles, teams, GitHub
Apps, Dependabot, deploy keys and, on repository rulesets, individual users
([Creating rulesets for a repository](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository),
[REST API: repository rules, `bypass_actors`](https://docs.github.com/en/rest/repos/rules),
[deploy keys as bypass actors](https://blog.github.com/changelog/2024-04-30-repository-updates-april-30th-2024/),
[users as bypass actors](https://blog.github.com/changelog/2026-05-07-repository-rulesets-user-bypass-and-branch-renaming/)).
A personal access token has the capabilities of its owner, limited by its permissions
([Managing your personal access tokens](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens)),
and `.github/rulesets/main.json` lets the repository admin role bypass. That a push with the admin's
fine-grained token therefore bypasses the ruleset follows from these pages; none of them states it.
The first release after the ruleset is applied confirms it. If GitHub refuses that push, add the
owner as a `User` bypass actor (`{"actor_type": "User", "actor_id": <owner's user ID>,
"bypass_mode": "always"}`) or switch to the GitHub App below with an `Integration` bypass actor. The
workflow token is not a user with a role and passes no bypass in the file.

Leaked, the token lets its holder push any commit to `main` and to any branch past every rule of the
ruleset (pull request, code owner review, `CLA`, force push and deletion), create and delete tags
and releases, and read the repository. It cannot edit workflow files, settings, secrets or other
repositories. Code pushed with it runs in the next workflow run on `main`, with that workflow's
permissions and secrets. Revoke it on the token's settings page.

Alternatives, for which the workflow is not written:

- **A GitHub App** installed on this repository only, with **Contents: read and write**. Its
  installation tokens expire after an hour and do not act as the owner
  ([Authenticating as a GitHub App installation](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation)).
  The owner creates and installs the app, stores its ID and private key as secrets, and adds it to
  `bypass_actors` as `{"actor_type": "Integration", "actor_id": <app ID>, "bypass_mode": "always"}`;
  the workflow then mints the push token with `actions/create-github-app-token`.
- **A deploy key** with write access: an SSH key for this repository only, with no API access and no
  expiry
  ([Managing deploy keys](https://docs.github.com/en/authentication/connecting-to-github-with-ssh/managing-deploy-keys)).
  It needs `{"actor_type": "DeployKey", "actor_id": null, "bypass_mode": "always"}` in
  `bypass_actors`, which lets every write deploy key of the repository bypass, and an SSH push in
  the workflow.

Pushes made with a personal access token start workflows, unlike pushes with the workflow token
([Triggering a workflow](https://docs.github.com/en/actions/writing-workflows/choosing-when-your-workflow-runs/triggering-a-workflow)).
The release commit therefore starts one `ci.yml` run on `main`, which cancels a `ci.yml` run on
`main` still in progress. The tag starts nothing, and the release workflow runs only on dispatch, so
the push starts no further release.

## Versioning

**Versioned manifests.** `web/package.json`, `app/package.json` and the Claude Code plugin's
`plugin.json` are in `versioned_files`; knope writes them together and refuses a release where they
disagree. Nothing is built from them — binaries take their version from `git describe` via the
Makefile, and the workflow passes the tag's version explicitly; they exist so a build outside `make`
does not say `0.0.0`. The release takes the greater of the newest tag and the manifests, so a
manifest ahead of the tag silently decides the next version: `check-version-base.sh` requires
`web/package.json` to equal the newest tag before preparing. Hence version fields change only in the
release commit.

**First release.** Before the first release there is no `v*` tag and the manifests hold
`1.0.0-alpha.0`. Knope takes a stable release from a pre-release of 1.0.0 to `1.0.0` whatever the
change types; from a `0.x` base it would bump a major change to the next minor instead.
`check-version-base.sh` accepts exactly this base while no tag is reachable. To see what a run would
do, run `knope prepare-release --dry-run` in a clone of `main`.

**`go.mod` stays out of `versioned_files`.** Knope would append `// vX.Y.Z` to the module line,
guarding nothing, and `knope --validate` in `make lint` would then resolve the version from tags and
fail in every shallow checkout. Instead `packaging/release/prepare-go-major.sh` runs during
`prepare-release`: when the next major differs from the module path (a path without a `/vN` suffix
is major 1), pinned `gomajor` rewrites `go.mod` and imports,
`packaging/release/rewrite-module-path.pl` rewrites the old path in the remaining quoted strings of
Go files (package paths for `go run`, Go source embedded in tests), and its own postconditions (new
module line, no old path in any tracked Go file) decide validity, since `gomajor`'s exit codes are
not reliable. See [The protocol contract](../ARCHITECTURE.md#the-protocol-contract) for when the
path carries a major suffix.

## The sandbox image

The default sandbox image has its own version line: `packaging/sandbox-image/VERSION` names the
version the recipe publishes as. The tag `sandbox-image/vX.Y.Z` marks a published version: the
workflow pushes it only after `X.Y.Z` and `latest` point at the multi-architecture index on the
registry. A release publishes the image only when that tag does not exist yet
(`packaging/sandbox-image/publication.sh decide`); otherwise the image jobs are skipped. A `VERSION`
below the newest published version fails the image jobs. Publishing builds and checks each
architecture on a runner of that architecture (`check.sh` on both, the managed-service proof
`prove.sh` on amd64), pushes `X.Y.Z-amd64` and `X.Y.Z-arm64`, points `X.Y.Z` and `latest` at the
index of both, and then pushes the tag (`publication.sh record`).

A failure in these jobs does not hold the release back. **Re-run failed jobs** completes the
publication: the per-architecture pushes, the index and the tag can be repeated by the same run. If
the run is not re-run, the version stays unpublished and the next release builds and publishes it. A
version another run already published is never pushed again. To publish a rebuilt image, raise
`VERSION` in a pull request before the release.

## Licences and source of the images

Both images carry the labels `org.opencontainers.image.source`, the repository, and
`org.opencontainers.image.licenses`, `AGPL-3.0-only`, the licence of distributed-sbx's own software
in the image, whose text is `/usr/share/doc/distributed-hubd/LICENSE` in the hubd image and
`/etc/distributed-sandbox/LICENSE` in the sandbox image. Everything else in them keeps its own
licence: the Go modules linked into hubd are listed with their licence texts in
`/usr/share/doc/distributed-hubd/THIRD_PARTY_NOTICES`, and each Debian package's licence is in
`/usr/share/doc/<package>/copyright`.

The build records every installed Debian package, one per line with tabs between the package, its
version, its source package and the source version: `/usr/share/doc/distributed-hubd/packages` in
the hubd image, `/etc/distributed-sandbox/packages` in the sandbox image. Read it from a published
image:

```sh
docker run --rm --entrypoint cat ghcr.io/svenandbits/distributed-sbx/distributed-hubd:X.Y.Z \
  /usr/share/doc/distributed-hubd/packages
docker run --rm ghcr.io/svenandbits/distributed-sandbox:X.Y.Z cat /etc/distributed-sandbox/packages
```

The source of a package from Debian is fetched by its source package and source version, with
`apt-get source <source>=<version>` or from
`https://snapshot.debian.org/package/<source>/<version>/`, which keeps every version Debian has
published. The sandbox image also installs `gh` from GitHub's and Docker Engine from Docker's apt
repository; their source is in those projects' repositories at the recorded version. The tools it
downloads outside apt are listed with their versions in `/etc/distributed-sandbox/versions`, and the
licence texts of those pinned by version in `/etc/distributed-sandbox/THIRD_PARTY_NOTICES`.

## Builds

All Mac components require macOS 26 or later, including the pure-Go doctor, the Claude Desktop
helper and tarball helpers. Every Mac tarball declares this support minimum in
`distributed-platform.json`. The Mac node ships for Apple Silicon only; Intel macOS gets hubd, the
doctor and the Claude Desktop helper. The Claude Desktop helper ships for macOS only.

**macOS hubd** is built on a Mac with cgo — `make darwin-hubd`. `packaging/tarballs.sh` will not
produce those binaries itself and `packaging/darwin-hubd-verify.sh` refuses a `CGO_ENABLED=0` one.

**The sandbox runtime** is not built here. The microsandbox fork publishes it as a release, one
tarball per platform; `setup/microsandbox.go` pins the tag (`MicrosandboxRuntimeTag`) and the commit
it was built from (`MicrosandboxForkRef`), `packaging/runtime.sha256` pins each tarball's checksum,
and `packaging/runtime-fetch.sh` downloads, checks and verifies it. Moving to a new fork release
changes those three files and the `go.mod` replacement together.

**Signing.** Nothing is signed with a certificate. The packages are unsigned. The macOS app is
ad-hoc signed and not notarized: macOS refuses to open it from a quarantined download, typically
reporting it as damaged, until the quarantine attribute is removed (the cask's caveat gives the
command). Nothing launches the packaged Mac app in the release; it is signed, mounted out of its own
`.dmg` and checked for its fuses. The Linux app is launched once under xvfb by `make app`.

## Pre-releases

Every pre-release requires prior operator approval. The operator creates it manually or explicitly
tasks an agent to create it. Pre-releases are not part of normal feature development or routine
branch testing. This checkout has no pre-release workflow.
