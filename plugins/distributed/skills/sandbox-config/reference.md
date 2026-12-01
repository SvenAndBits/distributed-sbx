# `.distributed/sandbox.yaml` reference

Every key the decoder takes, the rule that binds it, and the error it reports. The decoder is
strict: a key not listed here fails the file with `parse:` and the key it did not want. An empty
document is valid.

## Top level

| Key            | Type                 | Default                          | Rules                                                                                                                  |
| -------------- | -------------------- | -------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| `image`        | string or expression | the topic's pinned default image | OCI reference. A `distributed-build/` reference is refused: declare a `build` instead.                                 |
| `build`        | object               | none                             | Builds an image from the checkout through Docker on the node.                                                          |
| `harnesses`    | list of string       | none                             | What the project `image` or `build` installs. Valid only with `image` or `build`. No duplicates.                       |
| `cpus`         | integer              | node default                     | Positive. A VM takes at most 255, checked when it is created.                                                          |
| `memory`       | integer, MiB         | node default                     | Positive.                                                                                                              |
| `host`         | object               | nothing exposed                  | `expose`: checkout-relative paths mounted read-only under `/mnt/host`.                                                 |
| `setup`        | list of string       | none                             | Run in order inside the VM after the clone, cwd the repository. No empty command. A failing command fails preparation. |
| `network`      | object               | deny all                         | `allow`: egress allowlist, see _Hosts_.                                                                                |
| `env`          | object               | none                             | `vars` and `files`, see _Environment_.                                                                                 |
| `secrets`      | object               | none                             | `sources`, `services`, `allow`, see _Secrets_.                                                                         |
| `relay`        | object               | none                             | `leases`, see _Declared relay leases_.                                                                                 |
| `integrations` | object               | none                             | GCP runtime profiles, build registry identities and injection identities; see _GCP integrations_.                      |
| `docker`       | object               | no cached images                 | `cache`: declared images for the project's golden Docker working disk. The hub owns the Docker on/off switch.          |

## `docker.cache`

```yaml
docker:
  cache:
    images: [postgres:16]
    compose:
      - file: [compose.yaml, compose.override.yaml]
        profiles: [dev]
        services: [db]
    exclude: ['^ghcr\.io/acme/private/']
```

`images` lists image references to pull. Each `compose` entry names a checkout-relative `file` or
ordered list of files, optional active `profiles`, and optional selected `services`. Without a
service selection, all services enabled by the profiles contribute their `image`; build-only
services contribute nothing. Selected services enable their profiles and include their dependencies,
as in Compose. Images are pulled, never built.

Compose interpolation uses the first file's directory and its `.env`, not the node process
environment. Local `include` and `extends` work; their files and all `env_file` paths must remain
inside the checkout after resolving symlinks. Remote includes are not supported. A missing required
file fails resolution. File paths in the declaration must be relative without `..` segments.

`exclude` is a list of Go regular expressions matched against the complete resolved references. The
cache set is the sorted, deduplicated union of `images` and selected Compose images, minus matches.
A moved tag alone does not change the set. A later hub layer replaces the whole `docker.cache` key;
an empty set removes the declaration's cached images.

## `build`

| Key          | Required | Rules                                                                                                                                                                       |
| ------------ | -------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `dockerfile` | yes      | Checkout-relative path. The build context is always the checkout root; `.dockerignore` at the root is honoured, and `.git`, env files, secrets sources are always excluded. |
| `target`     | no       | A stage name: `^[A-Za-z0-9][A-Za-z0-9_.-]*$`.                                                                                                                               |
| `args`       | no       | Map of ARG name (`^[A-Za-z_][A-Za-z0-9_]*$`) to expression. Values land in the image history; never a secret.                                                               |

Alone, `build` always builds. Beside `image`, the image is pulled first and the build is the
fallback when the registry answers not-found. Compose's build secrets, SSH forwarding, extra
contexts, host networking, host mounts and privileged entitlements are not available.

## Expressions

`image` and each `build.args` value is a plain string, or a mapping with exactly one `$` key:

- `$const: <string>`
- `$concat: [<expression>, ...]`, at least one element
- `$hashFiles: { files: [<pattern>, ...], length: <1..64> }`

`$hashFiles` is SHA-256 over the tracked regular files matching the patterns as `git ls-files` lists
them, byte-sorted, contents concatenated, truncated to `length` hex characters (default 64).
Reproduce it with:

```sh
git ls-files <patterns> | LC_ALL=C sort | xargs cat | sha256sum
```

It is not GitHub Actions' `hashFiles()`. Evaluation is pure over the checkout: no environment, no
clock, no network. A pattern matching no tracked file is an error, and a file that is an env file or
a secrets source is refused. Nesting is limited to 10 levels; a YAML alias or `null` is not an
expression.

## Hosts

Entries of `network.allow` and of each `secrets.allow` list:

- An exact hostname, `api.stripe.com`, or a suffix with a leading dot, `.docker.io`, matching the
  domain and its subdomains.
- Optionally `:port`, 1 to 65535. The default is 443.
- A domain name, never a single label such as `registry` and never an IP address. The runtime reads
  a bare label as a destination group (host, public, private, loopback, link-local, metadata,
  multicast), so such an entry is refused when the config loads.

The declared harnesses' login and model hosts are opened by the node; they need no entry.

## Paths

Every path (`host.expose`, `build.dockerfile`, `env.files[].path`, `secrets.sources`) is relative to
the checkout and stays inside it. Refused: an empty path, an absolute path, a path starting at a
home directory, and any `..` segment.

`terraform.output` under a cloud integration is a generation destination instead: a `.tf` filename,
absolute or relative to the Git root of the CLI's working directory. A relative path can use `..` to
reach a sibling Terraform checkout. Both forms resolve inside the guest: the CLI cannot write to the
node's checkout.

## Environment

- `env.vars`: map of name (`^[A-Za-z_][A-Za-z0-9_]*$`) to value. Set by the node in the guest
  environment of setup commands and terminals; plaintext inside the VM.
- `env.files`: list of `{ path, optional }`. Read from the host checkout, merged in order, then
  `vars` win. A file is required unless `optional: true`. A path that is also a secrets source is
  refused.

Env file format: `NAME=value`, one per line, `#` comments, an optional `export ` prefix, one pair of
matching surrounding quotes stripped. No interpolation, no line continuation.

## Declared relay leases

`relay.leases` declares stable URLs for sandboxed topic ports. When the hub has a relay configured,
the guest proxy serves these URLs inside the VM. hubd does not route the declared names for external
browsers. To open a port in the operator's browser, use the hub's port relay instead. For example:

```yaml
relay:
  leases:
    - port: 3000
      key: web
      subdomain: app
      env: [PUBLIC_URL, NEXTAUTH_URL]
    - port: 4000
      key: auth
      address: 127.0.0.1
```

Each entry requires `port` (1–65535) and `key` (a lowercase DNS label, at most 63 characters). Ports
and keys are unique. `subdomain` is another unique lowercase DNS label, defaulting to the key.
`address` narrows the port to a numeric loopback, wildcard or guest-local IP address; when omitted,
any guest-local listener on that port qualifies. A specific address must belong to the guest when
the lease opens. The relay's public port cannot be used as a declared port.

`env` is a list of URL environment variable names. An omitted or empty list generates
`DISTRIBUTED_RELAY_<KEY>` (uppercase, with hyphens replaced by underscores); explicit names must
match `^[A-Za-z_][A-Za-z0-9_]*$`. All names, including generated names, must be unique across leases
and cannot overlap `env.vars`, `secrets.allow` or minted secret names. Explicit names cannot be
`TERM`, `COLORTERM`, `GH_TOKEN`, `SSH_AUTH_SOCK`, any `DISTRIBUTED_*` name, or `SSL_CERT_FILE`,
`REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`. The six wrapper names are
`DISTRIBUTED_ENDPOINT`, `DISTRIBUTED_VAULT_TOKEN`, `DISTRIBUTED_MCP_TOKEN`, `TERM`, `COLORTERM`,
`GH_TOKEN`. A generated name is exempt from the `DISTRIBUTED_*` reservation, but still checked for
every collision.

## Secrets

- `secrets.sources`: env files, gitignored and provisioned by the operator on the node, that hold
  the values. A missing file fails preparation. A source list nothing would read is refused: at
  least one `secrets.allow` entry or one selected static service must name a value.
- `secrets.services`: catalog names, `^[a-z0-9_-]+$`, each once. A static service becomes one more
  declared secret: its catalogued env name, valued from `sources`, substituted toward its catalogued
  domains. `github` is the exception: its value is the per-repository token the node holds. An oauth
  service a declared harness signs in through is refused here, and so is a login whose harness is
  not declared. A refused catalog entry fails with its reason. `claude-desktop` grants no credential
  and is refused here; the topic's Claude Desktop switch opens its hosts.
- `secrets.allow`: map of placeholder name (`^[A-Za-z_][A-Za-z0-9_]*$`) to a non-empty list of
  hosts. The VM sees a placeholder; the node substitutes the value on requests to these hosts. A
  name a selected service also provides is refused: one name, one source.

A value present in a source that nothing declares is warned about and not injected.

## Harness logins

Selecting a harness selects its logins: `claude-code` signs in through `anthropic`; `opencode`
through `opencode-anthropic`, `openai` and `xai`. A harness that is not declared selects none. The
node brokers each from the credential the host's own user holds, opens the egress it needs, and
keeps the token out of the VM. The host does not have to be logged in first: a login done inside the
sandbox lands its tokens on the node, where the broker creates the credential document, and the VM
keeps placeholders.

When a `secrets.allow` entry already sends a value to a domain a login injects into, such as
`api.anthropic.com`, that login is withheld and preparation reports which secret took the host.

## GCP integrations

Read [vault-configuration.md](vault-configuration.md) for complete existing/generated account
examples, Google connection, IAM prerequisites and operator-owned providers/state/apply. This guide
ships with the skill; inside a guest it is `/opt/distributed/share/vault-configuration.md`.

| Key                              | Type / default        | Rules                                                                                                                                                            |
| -------------------------------- | --------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `integrations.profiles`          | map, empty            | Keys are project-scoped profile IDs/display names: `^[A-Za-z0-9][A-Za-z0-9_.-]*$`.                                                                               |
| `profiles.NAME.gcp`              | object                | Required `serviceAccount` email; see identity fields below.                                                                                                      |
| `profiles.NAME.network.allow`    | list of string, empty | Exact or leading-dot domain hosts, optional port (443 default), as in _Hosts_. These destinations open only with approval, not when config loads.                |
| `profiles.NAME.terraform.output` | string, empty         | Native `.tf` output; required for `create: true` or nonempty `bindings`. No `.tf.json` or `.hcl`.                                                                |
| `integrations.registries`        | list, empty           | Build mappings, separate from runtime profiles.                                                                                                                  |
| `registries[].host`              | required string       | Exact lowercase host, optional port, no scheme/path/leading dot. Conflicting accounts or `guest` values for one host are refused; identical repeats are allowed. |
| `registries[].gcp`               | object                | Same identity fields as profiles. Prefer pull-only permissions.                                                                                                  |
| `registries[].guest`             | bool, false           | Also authorize the guest's own Docker pulls from this host through `docker-credential-distributed`. Changing it retires the approval.                            |
| `registries[].terraform.output`  | string, empty         | Same generation rules as profile output. Registry entries have no `network` key.                                                                                 |
| `integrations.secrets`           | list, empty           | Injections: minted `secrets.allow` values, selected under the same GCP auth switch as the runtime profiles.                                                      |
| `secrets[].name`                 | required string       | An environment variable name that must also be a `secrets.allow` key, which goes on naming the hosts the value may travel to.                                    |
| `secrets[].gcp`                  | object                | Same identity fields as profiles. The injected value is this account's access token.                                                                             |
| `secrets[].terraform.output`     | string, empty         | Same generation rules as profile output. Injection entries have no `network` key.                                                                                |

Identity fields under `gcp`:

- `serviceAccount` is required: a service-account email, never a human or a resource path.
- `defaultProject` is an optional project ID or number used as a tool default. It is neither an
  implicit IAM target nor a quota project; it does not grant access.
- `create` defaults to false (reference an existing account). True generates a user-managed
  `ACCOUNT@PROJECT.iam.gserviceaccount.com` account with Google's 6–30-character account ID rules.
  Google-managed/default accounts may be referenced, not generated.
- `bindings` is an optional list of additive IAM members granting this account a `role` at exactly
  one scope: `project`; `project` + `location` + `repository`; or `bucket`. Omit unused keys, never
  supply empty/null scope keys. Roles are `roles/NAME`, `projects/PROJECT/roles/NAME` or
  `organizations/NUMBER/roles/NAME`. Name buckets without `gs://`; use the actual Artifact Registry
  repository/location, including the exact GCR repository IDs where relevant.

There is no `scopes` field. Tokens use the `cloud-platform` OAuth scope; cloud IAM defines resource
permissions and profile network rules define guest destinations. Prefer resource-level IAM and
specific API hosts over project-wide roles and `.googleapis.com` unless the workload needs them.

Connect Google in the hub, then run `distributed-vault generate-terraform` from a terminal in a
topic with a project. hubd composes the topic's current configuration from
`.distributed/sandbox.yaml`, the hub's project layer and catalog defaults. It renders files using
the connected Google account's email and returns them to the CLI, which writes them to the
configured paths in the topic's sandbox. The command does not take a configuration file or require a
prepared sandbox. Each output includes the human's additive `roles/iam.serviceAccountTokenCreator`
membership on the account plus requested account/IAM resources. With no output, an existing
reference-only account gets no generated setup at all. Providers, backends, state, APIs, target
resources and Terraform apply belong to the operator. Generation makes no cloud calls, combines
identical cleaned destinations, overwrites each current file atomically in full, and leaves removed
destinations untouched. It is not a multi-file transaction; written paths are printed even when a
later output fails.

Approval pins profile identity/default project/network and separately pins build mappings. Recheck
never approves a new snapshot. Existing approvals survive YAML removal; a running `exec` keeps its
grant ID rather than silently switching accounts. IAM permissions remain live. Runtime tokens last
15 minutes with on-demand renewal under `exec`; a build requests one-hour credentials at start.
Injections are selected one at a time beside the profiles, mint one-hour tokens the node re-mints on
a running VM, must be approved and mintable when the VM boots, and reach the guest only as their
placeholders. The GCP auth switch gates them: off withdraws the injections as well as the profiles.
Normal renewal is automatic; expired/revoked source refresh credentials need human reconnection.
Source OAuth credential files are never project configuration. GCP integrations do not select
catalog services or enable the refused `google-vertex` harness login.

## Errors, by message

| Message contains                                           | Fix                                                                                                     |
| ---------------------------------------------------------- | ------------------------------------------------------------------------------------------------------- |
| `parse:` and a field name                                  | Remove or rename the unknown key. `host.expose` entries are plain strings.                              |
| `a harness is installed by a project image`                | Set `image` or `build` to the image that installs the harness, or remove `harnesses`.                   |
| `is not a harness this release ships`                      | Use `claude-code` or `opencode`.                                                                        |
| `is a single label` or `is an IP address`                  | Write the domain name.                                                                                  |
| `a leading-dot suffix needs a domain`                      | `.example.com`, not `.com`.                                                                             |
| `paths are relative to the checkout`                       | Drop the leading `/`, `~` or `..`.                                                                      |
| `is already selected by`                                   | Remove the login from `secrets.services`; the harness selects it.                                       |
| `is not in the service catalog`                            | Use a shipped name, or declare a project secret under `secrets.allow`.                                  |
| `cannot be granted to a sandbox`                           | The provider's credential cannot be brokered; use a project secret instead if the host allows it.       |
| `no value for` a name `in` a source                        | Put `NAME=value` in the secrets source on the node.                                                     |
| `nothing would be read out of`                             | Declare a `secrets.allow` entry or a static service, or drop `sources`.                                 |
| `one name, one source`                                     | The same env name is declared twice; keep one.                                                          |
| `is a secrets source and must not be exposed`              | Remove it from `host.expose`.                                                                           |
| `no tracked files match`                                   | The `$hashFiles` pattern matches nothing `git ls-files` lists.                                          |
| `the sandbox config is invalid`                            | The message after it is one of the above.                                                               |
| `has no authoritative source`                              | The named oauth service holds no credential on this node; `opencode` is catalogued that way. Remove it. |
| `no credential stored for`                                 | The project has no repository token; add a PAT under Projects in the hub.                               |
| `the project's .distributed/sandbox.yaml is gone`          | The file was removed after the topic was created; restore it.                                           |
| `is not a GCP service-account email`                       | Supply the account email, not a human email or `projects/...` path.                                     |
| `required when create or bindings request Terraform setup` | Name a dedicated `terraform.output` `.tf` file.                                                         |
| `native HCL output must have a .tf extension`              | Use `.tf`, not `.tf.json` or `.hcl`.                                                                    |
| `requires a user-managed`                                  | Reference a Google-managed/default account without `create`, or choose a valid user-managed identity.   |
| `must be a nonempty string when supplied`                  | Omit unused IAM scope keys; supply all keys for the intended resource scope.                            |
| `cannot be combined with project, location or repository`  | A bucket binding has only `bucket` and `role`; do not mix scopes.                                       |
| `maps to conflicting service accounts`                     | Choose one approved build account for that exact registry host.                                         |
