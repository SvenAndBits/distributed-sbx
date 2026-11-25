# Key golden disk staleness on the resolved image list

Status: accepted 2026-11-02

## The Problem

The node must decide, without booting a VM, whether a project's golden working disk still holds what
`docker.cache` in `sandbox.yaml` declares, including images named indirectly through Compose files
with profiles, service selections, `.env` interpolation, `include` and `extends`.

## Options Considered

- Hash the declared inputs: the Compose file bytes, its `.env`, followed `include` and `extends`
  files, `profiles` and `services`, and rebuild when the hash changes.
- Resolve the image list in the builder VM with `docker compose config --images`, and hash the
  inputs on the node to decide when to boot it.
- **Evaluate the Compose files on the node with `compose-go`, the library the Compose CLI uses, with
  the entry's profiles and services; collect the selected services' `image` values, union `images`,
  drop refs matching the `exclude` regular expressions, sort; the golden disk is stale when this
  list differs from the list it was built from.**
- Also resolve each tag's registry digest at check time and rebuild when a digest moves.

## Rationale

The golden disk's content is a set of image references, so the reference list is the only input
whose change matters. Hashing files rebuilds on edits that change no image and still misses the
semantics of interpolation and extends unless they are reimplemented. Running Compose in the guest
needs a VM boot for every check, which is what the check is supposed to avoid, and the node host has
no Compose CLI. `compose-go` is pure Go, needs no Docker, and loading Compose with interpolation,
`include`, `extends` and profiles is far beyond the few hundred lines the dependency rule allows to
reimplement. Comparing sorted reference lists is the comparison a separate CI runner project already
uses. Digest tracking was declined by the operator: tags stay frozen until the list changes or the
operator rebuilds.

## Notes

- The builder pulls the resolved list with `docker pull` and never sees the Compose files.
- A service without `image` contributes nothing; its base image is cached only if listed under
  `images`.
- The list is resolved from the shared host checkout after the fetch and fast-forward the Restart
  path uses, so every topic of the project agrees on the same list.
- See [ADR 0039](../adr/0039-clone-sandbox-docker-working-disks-from-a-project-golden-disk.md).
