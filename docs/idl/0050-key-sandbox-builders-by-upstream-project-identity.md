# Key sandbox builders by upstream project identity

Status: accepted 2026-10-28

## The Problem

Each sandbox project's buildx builder, BuildKit cache and builder state was keyed by the checkout's
base name. Same-named repositories from different owners, groups or instances shared one builder.

## Options Considered

- Keep the base-name key.
- Repository name plus a short hash of provider, instance and namespace. A rename starts a new
  cache.
- **Instance folder, upstream project ID and repository name**, for example
  `distributed-gitlab.example.com-4711-api`. Hubd resolves a missing upstream ID before preparing a
  sandbox topic.
- Upstream ID with a name-only fallback while the ID is unknown.

## Rationale

The upstream project ID is the repository's permanent identity on its provider and survives renames.
The instance folder (see
[IDL 0051](0051-place-checkouts-under-the-instance-folder-and-full-namespace.md)) separates equal
IDs from different instances. The repository name keeps `docker buildx ls` readable. The complete
key is not rename-stable: a rename changes its readable name component and starts a new cache,
leaving the former builder for manual cleanup. The upstream ID distinguishes projects without using
a mutable namespace as their identity; it does not preserve the cache across renames. Every project
created through the repository picker carries its upstream ID. Only projects carried over from
before upstream IDs existed can lack one. Hubd's existing repository-source discovery records the ID
during preparation. A sandbox preparation that still has no ID fails with
`repository_source_unavailable`, so the builder has one key format.

## Notes

- Ad-hoc topics cannot be sandboxed, so every builder has a project.
- Builders and state directories keyed by base name are orphaned. Their removal is a manual step in
  the `upgrading` change file. Builder registrations are in each project's node-owned `buildx`
  directory, not the operator's default Buildx store, and reference the isolated `distributed-build`
  Docker context. Manual removal must select that registration and supply its Docker connection,
  including TLS when configured. Remove the state directory only after builder and cache removal
  succeeds.
