# Registry credentials

A sandboxed topic pulls its images with the hub's registry credentials, under **Settings → Registry
credentials**. Each credential is bound to one exact registry host. A credential is a read-only
personal access token: the hub validates it against that host before it replaces anything stored,
and it never shows the token again. Saving a credential for a host that already has one replaces it.

## The default sandbox image

The default sandbox image is `ghcr.io/svenandbits/distributed-sandbox`, a private package on the
GitHub Container Registry. To create sandboxed topics with it, add a credential for the host
`ghcr.io`: the username is a GitHub account that can read the package, and the token is a GitHub
personal access token (classic) with the `read:packages` scope. hubd uses it to list the image's
versions when a topic is created, and the node preparing a topic uses it to pull the image. Without
it, or when ghcr.io refuses it, the hub does not create the topic and names the cause.

These credentials are the hub's, for the hub's own pulls: they reach the node that is preparing a
topic and nothing else. Nothing inside a sandbox guest can read one, and a guest that needs to pull
from a private registry itself is authorized separately, by a cloud registry mapping approved with
`guest: true` — see [`vault-configuration.md`](vault-configuration.md).
