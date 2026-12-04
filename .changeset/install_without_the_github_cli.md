---
default: minor
---

**Install without the GitHub CLI**

Installing and updating need no GitHub account and no `gh`: the repository, the Homebrew tap and both container images are public.

- `distributed-doctor install` and `update` ask the GitHub REST API for the release and download the packages and `SHA256SUMS` over HTTPS, checking every package against `SHA256SUMS` before installing as before. GitHub answers 60 unauthenticated API requests an hour from one address.
- The Homebrew formulae and the cask download their release assets with Homebrew's own downloader.
- The default sandbox image is listed and pulled without a credential. A `ghcr.io` credential stored under **Settings → Registry credentials** is still used when present.
