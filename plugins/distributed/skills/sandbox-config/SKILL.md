---
name: sandbox-config
description: Configure a project for distributed-sbx topics by writing, fixing or reviewing `.distributed/sandbox.yaml`. Use for microVM images/builds, declared relay leases, denied network destinations, secrets and service credentials, GCP cloud profiles, registry build authentication, or generating Terraform for service accounts and resource-scoped IAM.
---

# Sandbox configuration

distributed-sbx runs every topic inside its own microVM, shaped by the project's
`.distributed/sandbox.yaml` and hub-owned project configuration. An empty file is valid and takes
the default image with the node's default resources. Hubd merges the checkout file first and the hub
layer second, validates the result and stamps it on commands.

The authoritative catalogue of keys is [sandbox.schema.json](sandbox.schema.json); a commented
example of every key is [sample.sandbox.yaml](sample.sandbox.yaml). Both are copies of files a test
in the distributed-sbx repository checks against the decoder, so they cannot be stale. Every key,
rule and error message the decoder emits is in [reference.md](reference.md); read it when a
preparation error has to be mapped back to a fix.

For a Dockerfile or a Compose build that runs inside a sandbox — and for any certificate error a
build, a container or a tool reports there — use the `sandbox-builds` skill instead: what the
sandbox does to TLS is not a key in this file.

For cloud access, read [vault-configuration.md](vault-configuration.md), the complete offline GCP
guide bundled with this skill. It covers existing/generated accounts, operator connection and
approval, resource IAM, registry mappings and Terraform ownership. The same guide is readable at
`/opt/distributed/share/vault-configuration.md` inside a sandbox, including custom images.

## Start small, widen from denials

1. Write the minimal file. Most projects need no more than this to start:

   ```yaml
   # yaml-language-server: $schema=https://raw.githubusercontent.com/SvenAndBits/distributed-sbx/main/daemon/sandbox/sandbox.schema.json
   setup:
     - make setup
   network:
     allow: [registry.npmjs.org]
   ```

2. Create a topic on the project. Preparation clones the repository into the VM, runs `setup` in
   order with the repository as the working directory, and fails the topic on the first failing
   command. The output is shown while the topic is prepared.
3. Read the denied destinations the hub reports for the topic, and add the hosts the project truly
   needs to `network.allow`. The network is closed by default; only listed hosts, the support hosts
   of selected services, and what the declared harnesses need to sign in and reach their model are
   reachable.
4. Add `env`, then `secrets`, then a custom `image` or `build`, in that order and only when needed.
5. For cloud commands, add named `integrations.profiles` with `gcp.serviceAccount` and only the
   required `network.allow` destinations. `network.silence` accepts the same host-and-port rules for
   expected denied traffic such as telemetry; it suppresses hub attention without allowing traffic
   or dropping denial history. The hub treats repo declarations as read-only defaults combined with
   its global silence rules. See `docs/sandboxing.md` for refresh and removal behavior. For
   host-side private image pulls, add separate `integrations.registries` mappings with pull-only
   accounts; add `guest: true` where the guest's own `docker pull` needs the same host. For a token
   a private package registry wants in the environment, add an `integrations.secrets` entry — an
   injection — naming the `secrets.allow` key it mints. Use the cloud guide's existing-account or
   generated-account examples; no declaration grants access on its own.
6. If requesting `gcp.create` or `gcp.bindings`, name a `terraform.output`. The operator connects
   Google in the hub, then runs `distributed-vault generate-terraform` from a terminal in a topic of
   the project. Commit generated files in a pull request. The operator configures providers/state,
   reviews/applies IAM and explicitly approves profiles/build mappings for the topic. In the guest,
   run `/opt/distributed/bin/distributed-vault list`, then `/opt/distributed/bin/distributed-vault
   exec <profile> -- <command>`.

Prefer repository-committed configuration when every checkout should share a rule. The hub's project
Configuration dialog edits a project-wide YAML layer; **Allow** on a denied hostname writes to its
`network.allow`. Hubd merges the checkout layer first and the hub layer second, so a later scalar
wins and lists append without duplicates. The hub layer applies to the project's topics on every
node, and moving a rule into the repo does not clear it automatically. Restart a running topic to
apply a changed network policy.

## Rules that are easy to get wrong

- **Unknown keys fail the file.** The decoder is strict. `host.expose` takes plain paths, not
  `{path, mode}` entries; there is no writable exposure.
- **Harness logins are derived, never declared.** The default image carries no agent, so a topic on
  it has no harness and no brokered login. Listing `claude-code` under `harnesses` selects the
  Anthropic login the node brokers from the host's own credential. Naming `anthropic` under
  `secrets.services` is refused, and so is an OpenCode login unless `opencode` is declared.
- **`relay.leases` declares stable URLs for use inside the guest.** It requires a relay configured
  on the hub, but the hub does not route the declared names for external browsers. Give each port a
  unique lowercase DNS-label `key`; `subdomain` defaults to that key. An omitted `env` generates
  `DISTRIBUTED_RELAY_<KEY>`. For an app that expects a different name, set `env: [PUBLIC_URL]`. A
  declared port must differ from the relay's public port. See [reference.md](reference.md) for
  address, name-collision and reserved-variable rules.
- **`harnesses` names what a project `image` or `build` installs.** It is valid only beside `image`
  or `build` and optional there; absent or empty means no harness. The image must install the
  program (`claude` or `opencode`) on `PATH`; preparation fails when it is missing.
- **Use a `BASE_IMAGE` build argument for the sandbox base image.** In `.distributed/Dockerfile`,
  declare `ARG BASE_IMAGE` before the first `FROM` and use `FROM ${BASE_IMAGE}`. Supply the selected
  reference through `build.args.BASE_IMAGE` in `sandbox.yaml`; a Dockerfile default may also be
  provided for direct builds. Never hardcode the base in `FROM`: operators must remain free to pick
  their base image version through configuration without editing the Dockerfile.
- **Do not set or unset `BASH_ENV` in `.distributed/Dockerfile`.** Preserve the selected base
  image's shell initialization. Do not add `ENV BASH_ENV=`, export or unset it in a `RUN`
  instruction, or rewrite startup scripts to change it. A different operator-selected base may
  depend on that hook; clearing it can remove its toolchain environment. Configure project tools
  through the checkout's environment without changing the base image's `BASH_ENV` behavior.
- **Network entries are domain names.** An exact host such as `api.stripe.com`, or a suffix with a
  leading dot such as `.docker.io`, optionally with `:port`. Never a bare label, never an IP
  address: the runtime reads a single label as a destination group, so such an entry is refused.
- **Sandbox file paths are checkout-relative** and stay inside the checkout: no absolute paths, no
  `~`, no `..` segment anywhere. `integrations.*.terraform.output` is the deliberate exception:
  operator-generated `.tf` files may use absolute or repository-root-relative paths, including a
  sibling infrastructure checkout. They are overwritten in full; use dedicated generated files.
- **`secrets.allow` names a placeholder and its hosts, never a value.** Values come from the files
  in `secrets.sources`, which are gitignored and provisioned by the operator on the node. Code in
  the VM sees a placeholder; the node substitutes the real value on requests leaving for the listed
  hosts and nowhere else. An `integrations.secrets` entry replaces the source file for one such name
  — an injection: the hub mints that value from a service account instead, the operator selects it
  beside the topic's GCP profiles, and the guest still sees only the placeholder. Such a name must
  be in `secrets.allow` and must not also be in a source, and an injection added to a running topic
  needs a Restart.
- **One file, one role.** A path is either an env file, a secrets source, or exposed to the VM. A
  secrets source may not be exposed and may not double as an env file, and neither kind feeds
  `$hashFiles`.
- **`env` is plaintext inside the VM.** Non-secret configuration only. Files merge in order and
  `vars` win over them; a listed file is required unless `optional: true`.
- **Build args are not secrets.** They land in the image's history. A `build` runs through Docker on
  the node before the VM exists, which is a weaker boundary than the VM. Beside `image` it is the
  fallback when the registry answers not-found; alone it always builds.
- **Your own key wins.** If a `secrets.allow` entry already sends a value to a host a harness login
  authenticates against, that login is withheld and preparation says so.
- **Cloud approval pins a snapshot.** Changing or removing a profile in YAML does not retarget an
  existing topic grant. Recheck does not approve changes; the operator does. A running `exec` keeps
  its immutable grant ID, so start a new one after approval changes. IAM itself remains live.
- **GCP is not a service-catalog entry.** Profiles supply runtime cloud credentials; registry
  mappings supply host-side build auth. Neither enables the refused `google-vertex` harness login.
  Source Google OAuth credentials and service-account keys never belong in project configuration,
  env files, secret sources or exposed host files.
- **Renewal is automatic.** Runtime tokens last 15 minutes and renew on demand under `exec`; a build
  requests one-hour credentials when it starts. Human reconnection is for an expired or revoked
  source refresh credential, not ordinary access-token expiry. Missing approvals or IAM need
  operator correction. Projects install their own gcloud/Terraform in the sandbox image.

## The service catalog

`secrets.services` names entries of the shipped service catalog shared by hubd and the node. The
names shipped in every release:

| Name                                              | Kind    | What naming it does                                                                                                                                                                                             |
| ------------------------------------------------- | ------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `github`                                          | static  | `GITHUB_TOKEN` in the VM, valued from the per-repository token the hub holds for the clone. No source needed.                                                                                                   |
| `anthropic`, `openai`, `xai`                      | oauth   | Harness logins. Selected by `harnesses`, never written here: refused when a declared harness signs in through them, and refused when their harness is not declared.                                             |
| `github-copilot`                                  | oauth   | Selectable, but not a harness's automatic login: its endpoints are on `github.com`, the clone's host, and two claims on one host break the guest's `git clone`. Do not name it on a project cloned from GitHub. |
| `opencode`                                        | oauth   | Catalogued without a credential source. Naming it passes the decoder and fails preparation with `has no authoritative source`.                                                                                  |
| `amazon-bedrock`, `google-vertex`, `digitalocean` | refused | Cannot be granted to a sandbox; the error carries the reason.                                                                                                                                                   |

A name the shipped catalog does not know fails preparation. For a project-specific secret, declare
its source and allowed destination under `secrets.sources` and `secrets.allow`.

## What the sandbox does not protect

State these when advising an operator; they decide what a topic may be trusted with.

- The topic is the boundary, not the terminal. Every terminal in one topic shares one VM and its
  credentials. Work to keep apart goes in two topics.
- A granted credential can be spent. The placeholder hides the value; it does not limit what the
  credential can do at the hosts you approved.
- A GitHub token is only as narrow as GitHub makes it. A classic `repo`-scoped token reaches every
  repository the account can.
- A topic never falls back to the host. If the sandbox cannot be established, the topic fails and
  says so.
- A `.envrc` in a topic's checkout is evaluated inside the guest, never on the host.
- Sandbox is beta. Nodes run on Linux with KVM (amd64 and arm64) and on Apple Silicon Macs.
