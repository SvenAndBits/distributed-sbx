# Docker builds and TLS inside a sandbox

A sandboxed topic reaches the network through the runtime's proxy, and on some destinations that
proxy terminates TLS: it presents a certificate of its own, signed by a CA generated for this
sandbox at boot, so a secret the guest holds only a placeholder for can be substituted onto the
wire. The guest's own trust store carries that CA, so anything running in the VM verifies the chain
without being told to.

A process with a trust store of its own does not. A `docker build` step runs in a container holding
its base image's roots, a `docker run` container the same, and a static binary may carry roots
compiled into it. Each of those is handed the sandbox's certificate and refuses it —
`SELF_SIGNED_CERT_IN_CHAIN` from npm, `x509: certificate signed by unknown authority` from Go, `exit
7` from apk.

## Which destinations are terminated

Only the ones a secret can travel to:

- every destination under `secrets.allow`, including the ones an `integrations.secrets` injection
  mints the value for
- the inject domains of a `secrets.services` entry
- the hosts a selected harness signs in through, and the endpoints of that login
- the repository's own host, for the clone

Everything else the project opened — `network.allow`, a selected service's support hosts, the
registries managed Docker pulls from — is passed through untouched, and a client inside a container
verifies the real server's chain there. Two exceptions worth knowing: `trace` sandbox logging passes
nothing through, because that level exists to record traffic; and managed Docker's own pulls are
unaffected either way, because the daemon runs in the guest and reads the guest's trust store.

So the question to ask of a failing build is whether the host it fetches from is one of the four
above. If it is not, the failure is not this.

## Trusting the CA in a build

When interception installs its CA, `$DISTRIBUTED_CA` names the first path below if that anchor
exists:

| Path                                                   | What it is                        |
| ------------------------------------------------------ | --------------------------------- |
| `/usr/local/share/ca-certificates/microsandbox-ca.crt` | Debian, Ubuntu and Alpine anchors |
| `/etc/pki/ca-trust/source/anchors/microsandbox-ca.crt` | RHEL, Fedora and CentOS anchors   |
| `/.msb/tls/ca.pem`                                     | the runtime's own copy            |

Docker has no global hook that puts a certificate into a build step, so this is per Dockerfile: a
secret mount on each `RUN` that fetches, and one entry in the Compose file.

```dockerfile
# syntax=docker/dockerfile:1
RUN --mount=type=secret,id=ca,target=/usr/local/share/ca-certificates/msb.crt \
    update-ca-certificates && npm ci
```

```yaml
secrets:
  ca:
    file: ${DISTRIBUTED_CA:-/dev/null}
services:
  api:
    build:
      secrets: [ca]
```

The node checks the running guest for that anchor before terminals and setup commands, and sets
`DISTRIBUTED_CA` only when it exists. Unset, as on a guest without that anchor, a developer's
machine, the mount is an empty file and `update-ca-certificates` does nothing, so the same
Dockerfile builds identically off a sandbox. A secret mount is not part of the layer the step
commits, which is why it is used here rather than a `COPY`.

Where the base image has no `update-ca-certificates` — a `scratch` or distroless stage, a language
builder image — point the toolchain at the mounted file instead:

| Toolchain            | What the step needs                                                    |
| -------------------- | ---------------------------------------------------------------------- |
| Go                   | `--mount=type=secret,id=ca,target=/ca.crt` and `SSL_CERT_FILE=/ca.crt` |
| npm, node            | `NODE_EXTRA_CA_CERTS=/ca.crt` — npm does not read the system bundle    |
| python, pip          | `REQUESTS_CA_BUNDLE=/ca.crt`                                           |
| curl, apk, apt, wget | `update-ca-certificates`, or `CURL_CA_BUNDLE=/ca.crt` for curl alone   |

A container started with `docker run` takes the same certificate as an ordinary read-only mount:

```
docker run -v /usr/local/share/ca-certificates/microsandbox-ca.crt:/usr/local/share/ca-certificates/msb.crt:ro …
```

Turning verification off — `npm config set strict-ssl false`, `pip --trusted-host`, `GOINSECURE` —
is one line and needs no certificate, and it is also live outside the sandbox, where the risk is
real. It does not belong in a file the project shares.

## What does not work

- **Wrapping the `docker` command** to pass `--secret`. The flag reaches nothing: the `--mount` has
  to be on the `RUN` instruction, and a wrapper cannot put it there.
- **Baking the CA into a base image.** It is generated per sandbox, seconds before the VM boots.
- **A proxy inside the guest.** Its own onward connection is proxied too, so the build container's
  handshake is still against the sandbox's certificate.
- **`/etc/docker/certs.d`.** That is registry TLS for the daemon, not egress from a build step.

## Telling which side a host is on

```
curl -sv -o /dev/null https://the-host 2>&1 | grep -i issuer
```

A terminated destination answers with the sandbox's own issuer; a passed-through one answers with
the real public CA.
