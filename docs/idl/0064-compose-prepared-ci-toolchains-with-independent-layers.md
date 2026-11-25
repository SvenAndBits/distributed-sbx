# Compose prepared CI toolchains with independent layers

Status: accepted 2026-11-02

## The Problem

A project toolchain installed on top of Distributed's sandbox image is rebuilt when that base
changes, even when the project's prepared CI toolchain has not changed.

## Options Considered

- Install and prepare the project environment after extending the Distributed image.
- Overlay the entire CI root filesystem onto the Distributed image.
- Prepare a second, sandbox-specific toolchain image on a neutral distribution.
- **Reuse the project's lean, ready-to-use CI image and copy its prepared toolchain paths with
  independent `COPY --link` layers.**

## Rationale

One prepared CI image avoids duplicating toolchain preparation and gives CI and sandbox consumers
the same tool versions. Linked copy layers depend on their source payload rather than the
destination base. A Distributed base update can reuse the toolchain layers without compiling,
installing packages or preparing Devbox again.

Copy selected toolchain state, not the CI distribution's system files, accounts or package database.
Keep expensive preparation out of the final composition stage. Distributed's default base remains
project-neutral; this is an optional project recipe, not an automatic merge applied to every image.

## Notes

- For the evaluated Nix/Devbox image the payload is `/nix`, `/home/devbox`, `/code` and
  `/usr/local/bin/devbox`. Preserve profile and GC-root targets, store registration and the baked
  fetcher cache; retaining `/code` does not replace the fresh guest checkout.
- The selected Distributed base runs as `agent`, UID/GID 1000. Give its user numeric ownership of
  the copied single-user Nix state instead of relocating the CI profile to `/root`. Preserve the
  base's user, working directory and existing PATH; prepend the retained Nix profile and set
  `NIX_CACHE_HOME` and `NIX_SSL_CERT_FILE` explicitly.
- Pin each image input by digest and keep the project's CI image matched to its toolchain inputs.
  Distribution/architecture compatibility still requires testing; linked layers do not establish it.
- Projects may keep this recipe in the hub's saved project settings. Distributed documents the
  reusable pattern without requiring repository sandbox files or a second payload image.
- Existing binaries and a writable Nix store do not promise offline Devbox activation or arbitrary
  dependency changes. Keep the observed narinfo network requirement explicit, and test changed
  environments separately from unchanged activation.
- Host placement is unchanged and keeps its host-managed environment.
