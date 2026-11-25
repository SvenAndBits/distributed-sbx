# GCP vault configuration

Use this guide to configure Google Cloud Platform (GCP) access for a sandboxed topic. It is
available offline in the hub's **Configure profiles** guide, in the sandbox-config skill, and at
`/opt/distributed/share/vault-configuration.md` inside the guest, including custom images.

## Choose the access you need

| Configuration                      | Purpose                                                                                                                                | Approval and lifetime                                                                                                                                     |
| ---------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `integrations.profiles`            | A named service account for commands inside the sandbox, such as gcloud or Terraform.                                                  | The operator opts in to each profile. Runtime tokens are issued for 15 minutes and renewed on demand.                                                     |
| `integrations.registries`          | A service account for pulling images and build dependencies on the node, and — with `guest: true` — for the guest's own `docker pull`. | Build approval is separate from runtime profiles. A build requests one-hour credentials when work starts, and a guest pull one-hour credentials per pull. |
| `integrations.secrets`             | An **injection**: a service account whose access token stands in for one `secrets.allow` value, such as an npm registry token.         | The operator selects each injection, under the same GCP auth switch as the profiles. Tokens last one hour and the node re-mints them.                     |
| `secrets.services` and `harnesses` | The node's service catalog and harness/model logins.                                                                                   | These retain their own service and harness selection rules; they are not GCP profiles.                                                                    |

Adding GCP profiles does not enable the catalog's refused `google-vertex` harness login. A registry
mapping does not grant the agent a runtime profile, and a runtime profile does not authenticate the
host-side image build.

## Configure and connect

1. Choose the service accounts and the resources they should reach. Start with existing accounts
   whose IAM is already managed, or use `create: true` to generate account resources as below.
2. Add `integrations` to the repository's `.distributed/sandbox.yaml`. Use the examples below as
   shapes, replacing the example project IDs, account emails, bucket and repository names with your
   own. Configuration contains identities and requested setup, never source OAuth credentials or
   service-account keys. Do not put those files in `env.files`, `secrets.sources` or `host.expose`.
3. In the hub's GCP integration settings, configure a Google OAuth client of type **Web
   application**. Register the exact callback URL shown by this hub in the Google Cloud console,
   save the client ID and secret (or import the Web application client JSON), then **Connect** with
   the human account that should impersonate the service accounts. The linked source credential
   stays with hubd. Configure the OAuth consent audience and allow that user to authorize the app in
   your Google project.
4. If requesting IAM setup, create a sandboxed topic of the project and run `distributed-vault
   generate-terraform` from a terminal in it. hubd renders the Terraform for the account connected
   in step 3, and the CLI writes it to the topic's checkout. Review the generated files, commit them
   in a pull request and apply the Terraform in your infrastructure workflow.
5. In a Sandbox topic, select the intended GCP profiles and approve required build mappings. For an
   existing topic, use its integration controls to add or withdraw approval. Recheck reads
   configuration again; it never approves an identity on your behalf.

Hubd checks new and changed grants against the project's composed configuration, including the
checkout and hub layers. Creating a topic with Vault grants or adding or changing a grant requires
its node to be connected. If the checkout is missing at creation, probe the project with cloning
enabled. Approved grants remain snapshots: you can keep them unchanged or withdraw them without
reading the configuration again. Registry and injection credentials require the hub's connected
Google account to issue.

The OAuth client's project is not the topic's default project. A successful connection or source
refresh check proves the human connection works, not that every profile has valid impersonation or
resource IAM. Google OAuth apps left in external **Testing** status can have refresh tokens expire
after seven days; configure the appropriate audience/publication status for ongoing use. See
[Google's OAuth setup](https://developers.google.com/identity/protocols/oauth2/web-server) and
[refresh-token expiration rules](https://developers.google.com/identity/protocols/oauth2#expiration).

## Existing and generated service accounts

Declare GCP profiles and build registry mappings under `integrations` in
`.distributed/sandbox.yaml`. These integrations serve sandbox topics, including their host-side
image preparation. Profile map keys are project-scoped IDs and display names; use letters, digits,
underscores, dots or hyphens, starting with a letter or digit.

```yaml
integrations:
  profiles:
    staging:
      gcp:
        serviceAccount: deployer@staging-project.iam.gserviceaccount.com
        defaultProject: staging-project
        create: true
        bindings:
          - project: staging-project
            location: europe-west1
            repository: images
            role: roles/artifactregistry.reader
          - bucket: staging-state
            role: roles/storage.objectViewer
      network:
        allow: ["storage.googleapis.com:443", "artifactregistry.googleapis.com:443"]
      terraform:
        output: infrastructure/staging/vault.tf
    production:
      gcp:
        serviceAccount: reader@production-project.iam.gserviceaccount.com
        defaultProject: production-project
      network:
        allow: ["storage.googleapis.com:443"]
  registries:
    - host: europe-west1-docker.pkg.dev
      gcp:
        serviceAccount: image-reader@staging-project.iam.gserviceaccount.com
        bindings:
          - project: staging-project
            location: europe-west1
            repository: images
            role: roles/artifactregistry.reader
      terraform:
        output: infrastructure/staging/vault.tf
  secrets:
    - name: NPM_TOKEN
      gcp:
        serviceAccount: npm-reader@staging-project.iam.gserviceaccount.com
        bindings:
          - project: staging-project
            location: europe
            repository: packages
            role: roles/artifactregistry.reader
      terraform:
        output: infrastructure/staging/vault.tf
secrets:
  allow:
    NPM_TOKEN: ["europe-npm.pkg.dev:443"]
```

Here `production` references an existing account: its resource IAM and the human's Token Creator
permission must already be managed elsewhere. `staging` creates a user-managed account and adds read
access only on the named repository and bucket. The existing `image-reader` account receives read
access on that same repository for builds. Both setup entries share one generated `.tf` file; the
generator also grants the chosen human Token Creator permission on each of those accounts. No
project-wide role is needed for these resource-scoped examples.

## Identities, approval, scopes and IAM

Every profile and registry mapping requires `gcp.serviceAccount`, a service-account email rather
than a human email or `projects/.../serviceAccounts/...` resource path. Existing user-managed
accounts, Compute Engine and App Engine defaults, Cloud Build defaults, Google APIs service accounts
and Google service agents can be referenced. `create: true` is only for user-managed
`ACCOUNT@PROJECT.iam.gserviceaccount.com` accounts, with Google's 6–30-character account ID and
project ID syntax. Omitted `create` means the account already exists; generated Terraform does not
own its lifecycle.

`defaultProject` is optional and accepts a project ID or number. It is a default for tools, not an
implicit IAM target or quota project. Every binding names its target explicitly:

| Scope                        | Required keys beside `role`         |
| ---------------------------- | ----------------------------------- |
| Project                      | `project`                           |
| Artifact Registry repository | `project`, `location`, `repository` |
| GCS bucket                   | `bucket`                            |

Scopes cannot be mixed. Roles use `roles/NAME`, `projects/PROJECT/roles/NAME` or
`organizations/NUMBER/roles/NAME`. Bindings grant the role to the entry's service account. They do
not describe a restriction applied when a token is issued.

Omit unused scope keys. Explicit empty strings and null values for `project`, `location`,
`repository` or `bucket` are errors in both YAML and JSON; an empty repository scope never becomes a
project-wide grant. Repository IDs use lowercase letters, digits and hyphens, starting with a
letter, or one of Artifact Registry's exact GCR repository IDs: `gcr.io`, `us.gcr.io`, `eu.gcr.io`,
`asia.gcr.io`. Use the repository's actual location: `us` for `gcr.io`/`us.gcr.io`, `europe` for
`eu.gcr.io`, and `asia` for `asia.gcr.io`.

The operator selects and approves profile snapshots, pinning the service account, default project
and network destinations to that topic. Selecting is the whole approval: a profile the topic carries
is on, and withdrawing one removes it from the selection. Editing or removing a same-name
declaration does not retarget or remove the existing approved grant; replacing it requires explicit
approval. An already running `exec` stays on its immutable grant ID, so start a new `exec` after
approval changes. Profiles sharing an account share its live IAM permissions. IAM changes can widen
the permissions of already-issued tokens: approved config does not freeze cloud IAM. The operator
reviews and applies IAM separately.

The broker requests Google's `https://www.googleapis.com/auth/cloud-platform` OAuth scope. There is
no configurable `scopes` key in a profile. This OAuth scope allows calling cloud APIs; it grants no
resource permissions by itself. IAM bindings determine the service account's permissions and their
resource scope. Profile network rules separately determine which destinations the guest can reach;
none of these substitutes for the others.

Profile `network.allow` uses the sandbox destination rules: exact domains or leading-dot domain
suffixes, each with an optional numeric port. URLs, paths, wildcards, IP literals and bare labels
such as `public` or `metadata` are refused. Reading configuration does not enable this egress.
Approving a profile approves its destinations; applying changed network policy may require a sandbox
restart.

Use the hosts your workload actually calls: `storage.googleapis.com:443` for the GCS JSON API,
`artifactregistry.googleapis.com:443` for Artifact Registry API operations, or
`europe-west1-docker.pkg.dev:443` if a runtime command contacts that Docker registry. Tools may use
additional endpoints; inspect denied destinations before widening the rule. `.googleapis.com:443`
allows that whole domain and its subdomains, but does not cover `*.pkg.dev`. These rules are for
guest workload requests; the node/hub's source renewal and impersonation do not require the guest to
run Google login or contact the IAM Credentials API itself.

Registry mappings use exact lowercase hosts, optionally with a port, without a scheme, path or
leading dot. A host mapped to different service accounts is an error; repeated mappings to the same
account are allowed. The build path matches hosts automatically and pins the operator-approved
mapping separately from agent profiles. Use pull-only permissions on these accounts; IAM, rather
than the host mapping, limits which repositories they can read.

For example, the image `europe-west1-docker.pkg.dev/staging-project/images/payments-dev:latest`
matches the example registry mapping. The mapping is a registry authority, not a repository path. A
mapped host's approved cloud identity takes precedence over static registry credentials. An unmapped
host can be public or use separately configured static credentials; discovery alone does not
establish that auth is missing. Dockerfile discovery is partial and does not enumerate arbitrary
downloads in `RUN` commands.

### Guest Docker pulls

`guest: true` on a mapping additionally authorizes the guest's own `docker pull` from that host,
when the topic has managed Docker on. The node writes a `credHelpers` entry naming `distributed` for
the host into the image user's `~/.docker/config.json`, and ships `docker-credential-distributed` on
the guest layer. Docker calls it per pull; it asks the node, the node asks the hub, and the hub
mints a one-hour token from the approved mapping's service account. Nothing durable is written: the
token lives for the pull.

The host also becomes reachable — the firewall opens `HOST:443` for every guest-approved mapping —
and root gets no credential helper entry. Without `guest: true` the mapping serves the node's image
build alone, and the hub's own static registry credentials never reach a guest whatever the mapping
says. Turning `guest` on or off changes what the approval authorizes, so it retires the grant and
the operator approves the mapping again; the guest picks the change up on the topic's next
**Restart**.

Docker Hub answers to several names. `docker.io`, `index.docker.io`, `registry-1.docker.io` and
`registry.hub.docker.com`, with or without `:443`, are one authority here: write the mapping under
whichever one you like and it is stored, approved and matched as `docker.io`, and an image reference
or a `FROM` line spelled with any of them resolves to it.

## Injections

An `integrations.secrets` entry — an **injection**, in the hub — says that one `secrets.allow` value
is a service-account access token rather than something the operator writes into `secrets.sources`.
The name must be declared in `secrets.allow`, which stays where it was and keeps saying which hosts
the value may travel to; the integration entry adds only who mints it. A name declared in both
`integrations.secrets` and a secrets source is refused: one name, one source.

The value never reaches the guest. The guest sees the same wire-substituted placeholder every
project secret gets, and the node replaces it with the live token on connections to the declared
hosts. Tokens last one hour; the node re-mints each one before it expires and updates the running
VM, so nothing in it restarts. A selected injection must be mintable when the topic's VM boots —
preparation fails otherwise, naming it, rather than booting with an empty value — and an injection
that becomes selected while a topic is running needs a **Restart** before it exists there.

Injections are selected one at a time, in the same **Change profiles & injections…** dropdown as the
service accounts, and they live inside the **GCP auth integration**: turning that switch off
withdraws the injections under it as well as the profiles. Nothing is selected for a new topic.

A declared injection nobody selected is not half-present: the topic boots without it, the guest has
no variable for that name at all, its `secrets.allow` hosts open no egress on its behalf, and it
claims no harness login. Selecting it afterwards needs a topic **Restart** — the runtime serves only
the secrets a boot registered, so a value cannot be added to a running VM. Withdrawing one is the
other direction and needs nothing: the node removes it from the running VM in about five minutes. A
selected injection that cannot be minted is still a preparation failure, naming it.

For the npm example above, grant the account `roles/artifactregistry.reader` on the Artifact
Registry npm repository and declare `europe-npm.pkg.dev:443` in `secrets.allow`, then have the
project read the placeholder from the environment. In `.npmrc`:

```ini
@example:registry=https://europe-npm.pkg.dev/PROJECT/REPO/
//europe-npm.pkg.dev/PROJECT/REPO/:_authToken=${NPM_TOKEN}
//europe-npm.pkg.dev/PROJECT/REPO/:always-auth=true
```

The token Artifact Registry expects here is the raw OAuth access token, which is what this mints.
Both the npm registry host and any host the package tarballs are served from must be in
`secrets.allow`, or the install authenticates and then cannot download.

## Generate Terraform in a Git checkout

Run from anywhere inside the Git working tree:

```sh
distributed-vault generate-terraform
```

Generation runs in a sandboxed topic with a project; it uses the topic's `DISTRIBUTED_ENDPOINT` and
`DISTRIBUTED_VAULT_TOKEN`. The node forwards the request to hubd, which composes the topic's current
effective configuration from the checkout's `.distributed/sandbox.yaml`, the project's hub layer and
the catalog defaults, and renders the Terraform. Configuration edits apply to the next generation
without a restart. The operator email is the account connected in the hub's GCP integration
settings; a connection that needs reconnecting still supplies it. Generation needs no Google token.
The CLI writes to the Git checkout it runs in, on the host or in the guest, and prints each absolute
output path it writes, including successful paths before a later failure.

Generation fails with hubd's message when the topic has no project, no configuration exists in the
checkout or hub, the configuration is invalid, hubd cannot read the project's repository metadata,
no entry sets `terraform.output`, or no Google account is connected in the hub.

hubd renders with this Go library entrypoint:

```go
files, err := vault.RenderTerraform(cfg, operatorEmail)
```

`cfg` is a `vault.Config` containing the `integrations` section. `operatorEmail` is the plain human
email of the hub's Google connection. Each `vault.TerraformFile` holds a configured
`terraform.output` path and its content. Each output includes an additive
`google_service_account_iam_member` granting that user `roles/iam.serviceAccountTokenCreator` on its
service accounts. It also includes requested account creation and project, Artifact Registry
repository or GCS bucket `google_*_iam_member` resources. It never replaces an authoritative IAM
policy or binding. Same-file bindings reference account resources when creation is requested, so
Terraform orders them after account creation.

Each nonempty `terraform.output` must be a `.tf` filename: the generated content is native HCL, not
Terraform JSON (`.tf.json`) or a generic `.hcl` file. Relative paths resolve from the Git root of
the CLI's working directory, not `.distributed` or the invocation directory. Absolute paths and
relative paths into adjacent Terraform checkouts are allowed. These paths are on the machine running
the CLI: a guest invocation does not write to the host's sibling checkout or `/srv/terraform`.
Parent directories are created. Profiles and registry entries sharing a cleaned output path, such as
`infra/iam.tf` and `./infra/iam.tf`, are combined; identical resources in that file are
deduplicated. Differently spelled outputs that resolve to the same file on the machine running the
CLI are refused before any file is written. Addresses and ordering depend on cloud resource identity
rather than profile names or declaration order.

For example, `infrastructure/staging/vault.tf` writes under this repository, while
`../platform-infra/staging/vault.tf` writes into a sibling infrastructure checkout and
`/srv/terraform/staging/vault.tf` names an absolute destination. This is the intentional exception
to sandbox checkout-path restrictions: `host.expose`, `build.dockerfile`, `env.files[].path` and
`secrets.sources` still cannot be absolute or contain `..`. Terraform output does not expose a host
directory to the guest. Use a dedicated generated file, not your hand-maintained `main.tf`.

An omitted or empty output means no generation for a reference-only entry: no path is invented, and
even its operator Token Creator binding must already be managed elsewhere. An entry requesting
`create: true` or nonempty `bindings` must name an output. A reference-only entry can name an output
to generate just the operator binding.

Current destinations are overwritten in full, including preexisting operator-authored files.
Different outputs may own the same cloud resource; the operator coordinates their Terraform state.
Removed or renamed destinations are left untouched. Remove obsolete files yourself and review the
resulting Terraform plan before applying.

Generation validates the whole config before writing and replaces each file atomically. It is not a
multi-file transaction. On failure, `paths` contains the sorted absolute paths already replaced, and
the error names the failed destination; later paths are not written. Earlier successful writes are
retained. Per-file atomicity does not promise recovery across machine or filesystem failure.

## Provisioning prerequisites

The generator creates only requested service accounts and IAM members. Create the service-account
home project, every IAM target project, each Artifact Registry repository and each GCS bucket
through your existing infrastructure workflow first. Accounts referenced with `create: false` must
already exist. Custom roles must also exist and support the scope where they are granted.

Enable these APIs using your normal project provisioning workflow before applying or using the
generated resources:

| API                                   | Project / purpose                                                                                                                   |
| ------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------- |
| `iam.googleapis.com`                  | Service-account home project: create accounts and manage their IAM policies.                                                        |
| `iamcredentials.googleapis.com`       | Service-account home project, for service-account impersonation.                                                                    |
| `cloudresourcemanager.googleapis.com` | Project-binding targets and, when configured, the Terraform provider's explicit consumer/quota project, for project IAM management. |
| `artifactregistry.googleapis.com`     | Repository target project, for repository IAM and registry access.                                                                  |
| `storage.googleapis.com`              | Bucket target project, for bucket IAM and storage access.                                                                           |
| `serviceusage.googleapis.com`         | Projects where your provisioning workflow manages API activation or checks service usage.                                           |

Also enable the APIs needed by the actual workload. For example, a principal with permission to
enable services can run:

```sh
gcloud services enable cloudresourcemanager.googleapis.com --project=PROJECT_ID
```

API activation is operator-managed; no generated resource enables a service.

Authenticate the Terraform Google provider with a principal that already has the permissions to
provision this setup. That apply principal needs account creation permission in the home project
when `create: true`, and read/write IAM-policy permissions on each target:

- Service accounts: `iam.serviceAccounts.create` when creating, plus the account read/update/delete
  permissions needed for Terraform lifecycle management; `iam.serviceAccounts.getIamPolicy` and
  `iam.serviceAccounts.setIamPolicy` for Token Creator membership. A scoped Service Account Admin
  grant (`roles/iam.serviceAccountAdmin`) is a common provisioning choice.
- Projects: `resourcemanager.projects.getIamPolicy` and `resourcemanager.projects.setIamPolicy`,
  such as a Project IAM Admin grant (`roles/resourcemanager.projectIamAdmin`) on each binding target
  project.
- Artifact Registry repositories: `artifactregistry.repositories.getIamPolicy` and
  `artifactregistry.repositories.setIamPolicy` on the named repository.
- GCS buckets: `storage.buckets.getIamPolicy` and `storage.buckets.setIamPolicy` on the named
  bucket.

The generated human Token Creator binding permits impersonation. It does not bootstrap the Terraform
apply principal's account-provisioning or IAM-administration permissions. If the provider itself
impersonates an account, establish that impersonation permission before running Terraform. Configure
any backend credentials and bucket access separately as well.

hubd's credential broker calls IAM Credentials with the linked human's OAuth access token.
distributed-sbx has no broker quota-project setting and sends no `x-goog-user-project` override;
Google determines the consumer project under its API rules. A profile's `defaultProject` does not
select a quota project for these requests. Operator-configured Terraform provider or ADC quota
settings do not configure hubd's broker.

For requests made by your own Terraform/ADC tools, choose quota projects explicitly in those tools'
configuration when required by your deployment. For example, the Google provider's `billing_project`
together with `user_project_override = true` sets the consumer project for supported provider
requests. The principal making a request against an explicit quota project needs
`serviceusage.services.use` there, commonly through `roles/serviceusage.serviceUsageConsumer`. When
requests run as an impersonated service account, that account needs this permission on the quota
project; requests those tools make as the operator need it for the operator. Enable the relevant
APIs in that consumer project and configure its billing as required by those APIs. `defaultProject`
does not set this quota project or grant service-usage permissions.

Configure providers, authentication, backends and state in your Terraform project. Review the
generated changes, run `terraform init` and `terraform plan`, then apply through your normal
operator workflow. Generation makes no Google calls and never runs `terraform apply`.

For the example output in this checkout, with your provider and backend already configured:

```sh
terraform -chdir=infrastructure/staging init
terraform -chdir=infrastructure/staging plan
terraform -chdir=infrastructure/staging apply
```

The operator owns the provider configuration, backend credentials, state locking and apply. Do not
manage the same IAM member or created account in multiple states. If Terraform already owns it, keep
that ownership or deliberately migrate/import it before applying generated resources. See the
[Google provider documentation](https://registry.terraform.io/providers/hashicorp/google/latest/docs),
[service-account IAM members](https://registry.terraform.io/providers/hashicorp/google/latest/docs/resources/google_service_account_iam),
[Artifact Registry IAM](https://cloud.google.com/artifact-registry/docs/access-control) and
[Cloud Storage IAM](https://cloud.google.com/storage/docs/access-control/iam).

## Use and renew runtime access

Inside the sandbox, discover live approved profiles and wrap each cloud command:

```sh
/opt/distributed/bin/distributed-vault list
/opt/distributed/bin/distributed-vault exec staging -- gcloud storage ls gs://staging-state
/opt/distributed/bin/distributed-vault exec staging -- terraform plan
```

The shared tools layer supplies the vault CLI and this guide, not gcloud or Terraform. Install those
tools in the project's sandbox image when needed. The wrapper provides renewable Google ADC
credentials and isolated gcloud configuration for that invocation; an approved `defaultProject`
becomes tool environment defaults. Explicit tool flags and provider/backend configuration remain the
command author's responsibility. Reading the bucket in this example is allowed; writing state to it
requires separately reviewed bucket permissions, not the sample's objectViewer role.

Runtime issuance remains **15 minutes**, not a 15-minute session limit. A credential-aware command
under `exec` requests new credentials as needed, and hubd renews the human source access token on
demand using its stored refresh credential. Normal expiry needs no manual reconnect. Queued image
work instead receives **one-hour** build credentials when it begins; a build mapping is not a
renewable runtime profile for the guest.

If the source refresh credential expires or is revoked, the human uses **Reconnect** in the hub.
Missing approval, withdrawn grants or IAM/API errors need the corresponding operator correction;
reconnecting does not fix resource permissions. Report the CLI's error rather than trying another
identity, extracting credentials or running cloud login inside the guest. `list` can change after
approval without restarting anything in the guest. Withdrawal stops future issuance; already-issued
Google tokens remain valid until Google expires them.
