# Place checkouts under the instance folder and full namespace

Status: accepted 2026-10-28

## The Problem

GitHub and GitLab checkouts used different layouts on a node. GitHub used `<project dir>/<name>`,
which lost the owner and let same-named repositories collide. GitLab used `<project
dir>/@gitlab/<SHA-256 of the instance URL>/<namespace>`, which was unique but unreadable.

## Options Considered

- **Instance folder and full namespace for both providers:** `<project dir>/<instance
  folder>/<namespace>`, for example `github.com/acme/api` and `gitlab.example.com/group/sub/api`.
- Provider prefix and host: `@github/acme/api` and `@gitlab/<host>/<namespace>`.
- Provider prefix and a short instance hash: `@gitlab/3fa9c1d2/<namespace>`.

The instance folder is the canonical instance URL without `https://`, with `:` and `/` replaced by
`_`. For example, `https://git.corp:8443/gitlab` becomes `git.corp_8443_gitlab`.

## Rationale

The host identifies the instance in a readable form, so no hash is needed. A deployment sub-path
cannot become real folders, because they would merge with the group path. It is folded into the
instance folder instead. Two instances can share an instance folder only in contrived cases, such as
a sub-path that looks like a port. GitLab's per-checkout identity binding refuses a checkout bound
to another instance, so a shared folder cannot mix up two checkouts. GitHub has a single instance
per hub. The GitHub instance folder comes from the hub's configured GitHub web URL, and the clone
runs with `GH_HOST` set to that host. The argv contract (repository and directory appended) stays
unchanged.

Existing checkouts are not moved. A topic's checkout path is held in hubd (`topics.dir`,
`sessions.cwd`, archive sources), in Claude Code's per-cwd transcript folders, in OpenCode's session
database and in the absolute paths of git worktrees. The doctor runs on the node and cannot rewrite
hubd. Rewriting OpenCode's store would contradict
[ADR 0026](../adr/0026-delegate-opencode-plugin-and-store-management-to-opencode.md). Existing
topics keep their held paths, the same way they do after a repository rename. New topics clone at
the new path. Nothing looks up the old layout.

## Notes

- A repository with existing topics is cloned once more at the new path. The operator removes old
  folders after their topics are gone. The `upgrading` change file states this.
- Repository renames keep their existing behavior: the checkout stays in place, and a new topic
  clones under the new namespace.
- Inside a sandbox, the guest checkout remains `~/<repository name>`.
