---
name: sandbox-builds
description: Build container images inside a distributed-sbx sandbox. Use when writing or fixing a Dockerfile or a Compose build that runs in a topic's sandbox, and whenever a build, a container or a tool fails with a self-signed or unknown certificate authority — SELF_SIGNED_CERT_IN_CHAIN, x509 certificate signed by unknown authority, SSL certificate problem — inside one.
---

# Builds inside a sandbox

A topic's sandbox reaches the network through the runtime's proxy, which terminates TLS on the
destinations a secret can travel to so the value can be substituted on the wire. The guest trusts
the CA that does it; a `docker build` step's container, holding its base image's roots, does not.

[sandbox-builds.md](sandbox-builds.md) is the whole of it: which destinations are terminated, where
the CA is on disk, the secret-mount recipe with the parity guard that keeps the same Dockerfile
building off a developer's machine, the per-toolchain variables, and what does not work. The same
guide is readable at `/opt/distributed/share/sandbox-builds.md` inside a sandbox, including custom
images.

Read it before changing a Dockerfile for a certificate error. Most of those errors have a shorter
answer than editing the build: the hosts a public build fetches from are passed through untouched,
so a failure there is not this, and a private image the topic could pull instead of building is
usually the cheaper fix.

For the project file that decides what a topic may reach at all — `network.allow`, `secrets`, `env`,
images and builds — use the `sandbox-config` skill.
