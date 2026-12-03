# Registry credentials

A sandboxed topic pulls images from a private registry with the hub's registry credentials, under
**Settings → Registry credentials**. Each credential is bound to one exact registry host. A
credential is a read-only personal access token: the hub validates it against that host before it
replaces anything stored, and it never shows the token again. Saving a credential for a host that
already has one replaces it.

## The default sandbox image

The default sandbox image is `ghcr.io/svenandbits/distributed-sandbox`, a public package on the
GitHub Container Registry. It needs no credential: hubd lists the image's versions when a topic is
created, and the node preparing a topic pulls the image, both without one.

When a credential for the host `ghcr.io` is stored, for private images of your own, hubd and the
node use it for the default image too. The username is a GitHub account and the token a GitHub
personal access token (classic) with the `read:packages` scope. When ghcr.io refuses the stored
credential, the hub does not create the topic and names the cause.

These credentials are the hub's, for the hub's own pulls: they reach the node that is preparing a
topic and nothing else. Nothing inside a sandbox guest can read one, and a guest that needs to pull
from a private registry itself is authorized separately, by a cloud registry mapping approved with
`guest: true` — see [`vault-configuration.md`](vault-configuration.md).
