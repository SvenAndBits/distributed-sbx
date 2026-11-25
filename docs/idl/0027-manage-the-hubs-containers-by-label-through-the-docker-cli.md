# Manage the hub's containers by label through the Docker CLI

Status: accepted 2026-10-05

2026-11-24: ADR 0049 (run hubd only as a container), which superseded this record for the hubd
container, is not part of this edition.

## The Problem

The doctor should update the hubd and hub containers an operator runs, without touching containers
it does not understand.

## Options Considered

- Recreate any container running one of the images, inferring from its inspected configuration that
  the operator wants the doctor to manage it.
- Drive the Docker Engine API, with Podman support.
- **Manage only containers that carry the doctor's label, through the Docker CLI alone.**

## Rationale

Generic recreation was tried and failed review: an inspected configuration carries daemon-filled
defaults and settings the doctor cannot reproduce, so the doctor cannot know what an operator meant
by the way they started a container. A label is an explicit hand-over: a container the doctor
started, or one the operator labelled, is the doctor's to update from the release's image, comparing
the replacement's description with the old one's and naming any setting it did not carry; any other
container is reported with the image to run and left alone. The Docker CLI is what every operator
already has; Podman is not supported. Recreation needs no backup step beyond the existing hubd
database backup.

## Notes

The label is `io.github.svenandbits.distributed-sbx.managed`, valued `hubd`.
`docs/manual-install.md` tells an operator how to label a container they started.

2026-11-25: the web app's `hub` image is not part of this edition, so the hubd container is the only
one the doctor manages.
