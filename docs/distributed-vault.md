# distributed-vault

`distributed-vault` lists the credentials currently approved for a sandboxed topic and supplies
renewable Google credentials to one explicitly wrapped command inside its guest.

```sh
distributed-vault list
distributed-vault list --json
distributed-vault exec deploy -- gcloud storage ls
distributed-vault exec deploy -- terraform plan
```

`list` reports the profile name, actual approved service-account email and optional default project.
Its JSON shape is
`{"profiles":[{"name":"deploy","serviceAccount":"ACCOUNT@PROJECT.iam.gserviceaccount.com","defaultProject":"PROJECT"}]}`.
An empty list is `{"profiles":[]}`. Listing never requests or prints an access token.

`exec` resolves the live profile once. Every credential refresh requests the same immutable grant
ID; changing a profile's approval does not switch an existing command to another identity.
Revocation prevents subsequent issuance; already issued Google tokens remain valid until Google
expires them. Start a new `exec` after approval changes.

## Configuration guide

For project configuration, **Configure profiles** in the hub opens its bundled **Vault configuration
guide**. The same canonical reference ships with the `distributed` configuration skill and at
`/opt/distributed/share/vault-configuration.md` in sandbox guest tools. Claude Code in a sandbox is
told the guest path and the `list` and `exec` commands at session start
([Agent instructions](sandboxing.md#agent-instructions)); OpenCode is not.

## Node connection

The sandbox guest's topic environment supplies:

- `DISTRIBUTED_ENDPOINT`: the reachable node base URL.
- `DISTRIBUTED_VAULT_TOKEN`: a distinct topic-scoped vault bearer. It is not the operator's Google
  refresh credential.

`list` and `exec` use these routes, authenticated with the vault bearer:

| Request                                               | Response                                                                      |
| ----------------------------------------------------- | ----------------------------------------------------------------------------- |
| `GET /vault/profiles`                                 | `{"profiles":[]}` containing the agent `vault.Grant` records this topic holds |
| `POST /vault/token` with `{"grantId":"IMMUTABLE_ID"}` | `{"accessToken":"…","expireTime":"RFC3339"}`                                  |

The CLI does not infer its topic from its local environment. The caller never supplies a topic ID or
service-account email as authority. Node responses are bounded to 1 MiB, requests time out after 30
seconds, and redirects are refused. HTTP errors are reported with status-based guidance; raw
node/provider error bodies, which may contain credentials, are never printed.

## Per-command environment

Each invocation creates its own `0700` temporary directory, `0600` subject-capability file and
`0600` external-account ADC file. An HTTP listener on `127.0.0.1:0` provides local RFC 8693 exchange
at `/token` and RFC 7662 introspection at `/introspect`. Introspection identifies the approved
account. Credential refresh asks the node again; there is no credential fallback or local
impersonation chain.

The wrapped command receives:

- `GOOGLE_APPLICATION_CREDENTIALS` pointing at its generated ADC file.
- `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE` pointing at the same file.
- `CLOUDSDK_CONFIG` pointing at its private invocation directory.
- When the approved profile configures a default project: `GOOGLE_CLOUD_PROJECT`, `GOOGLE_PROJECT`,
  `GCLOUD_PROJECT`, `GCP_PROJECT` and `CLOUDSDK_CORE_PROJECT`.

Inherited ADC, Google provider/GCS backend token and credential overrides, impersonation overrides,
gcloud authentication properties (`CLOUDSDK_AUTH_*`), gcloud account/active-configuration choices,
quota project and project defaults are removed before setting the invocation values. An absent
default project supplies no project environment defaults. `HOME`, ordinary environment, working
directory and standard streams are preserved. Explicit credentials or impersonation specified in the
command's flags, Terraform provider/backend configuration or its own application configuration
remain the command author's responsibility.

The CLI returns the direct child's exit code. Its exit is observed independently of output capture;
remaining process-group members are killed before captured stdout/stderr are drained. Background
children holding inherited descriptors therefore cannot replace a successful exit with a stream-wait
timeout. Buffered output is retained, including when stdout and stderr share a capture writer. If a
capture writer returns an error, its pipe reader closes immediately and the command receives bounded
termination; a producer cannot hang on an undrained pipe. The invocation reports the stream failure
without exposing the writer's underlying error text.

Interrupt, termination, hangup and quit signals delivered to the wrapper are forwarded to the child
process group. The wrapper gives the child five seconds to clean up, then kills the group. The
credential service and its node requests remain live during this grace period, subject to the node's
current authorization; process cancellation does not cancel cleanup credentials. The service and
invocation files close after process cleanup and stream draining, including on startup failures.

The wrapper manages its controlling terminal independently of stdin: redirecting stdin, including
from `/dev/null`, is preserved while a child can still read `/dev/tty` as the foreground job.
Interactive commands own the foreground terminal. A child stopped by Ctrl+Z or another stop signal
causes the wrapper to stop the remaining child group, restore terminal ownership, and suspend its
shell-owned job (including pipeline peers). When the wrapper shares its caller's process group, it
suspends only itself. `fg` resumes the wrapper, hands the terminal back to the child, and continues
the group. `bg` leaves the terminal with the shell; a background stdin read stops the job again with
the usual Unix job-control semantics. `SIGTSTP` sent directly to the wrapper coordinates the same
stop; `SIGCONT` resumes it. A stop during an already-started termination grace period resumes the
child so it cannot suspend away the cleanup deadline.

Terminal-generated Ctrl+C goes directly to the foreground child, as it does for ordinary shell jobs.
It does not start the wrapper's escalation timer when the child handles or ignores it. Use Ctrl+Z to
return to the shell, then `kill -TERM %JOB` followed by `kill -CONT %JOB` to request bounded cleanup
of the stopped job. A command that also ignores terminal stop signals can be terminated by sending
`SIGTERM` to the wrapper PID from another terminal. An uncatchable `SIGKILL` or machine failure
cannot run cleanup handlers; invocation files may remain in the temporary directory.

Credentials are activated only under `exec`. No Google service-account key, workload identity pool,
`gcloud login` or SDK installation is needed by this CLI. Commands such as gcloud and Terraform must
already be installed in the project's sandbox image for runtime commands.

## Generate Terraform

```sh
distributed-vault generate-terraform
```

Generation runs in a sandboxed topic with a project, inside a Git checkout. It authenticates with
the topic's `DISTRIBUTED_ENDPOINT` and `DISTRIBUTED_VAULT_TOKEN`, which every terminal in the
sandbox carries, and calls the node's `POST /vault/terraform` on the guest listener. The node
forwards the bearer's topic to hubd. hubd composes the topic's current effective configuration from
the checkout's `.distributed/sandbox.yaml`, the project's hub layer and the catalog defaults, takes
the operator email from the hub's Google connection and renders the Terraform with
`vault.RenderTerraform`. The node answers `{"files":[{"path":"…","content":"…"}]}` with each
configured `terraform.output` path and its content.

The CLI discovers the checkout root with `git rev-parse --show-toplevel` and writes the files there.
Review the generated files and commit them in a pull request. Generation does not require a Google
token or cloud credentials, and it does not restart or reconfigure the topic; restart a sandboxed
topic after editing its configuration to use the new values.

Generation fails with hubd's message when the topic has no project, no configuration exists in the
checkout or hub, the configuration is invalid, hubd cannot read the project's repository metadata,
no entry sets `terraform.output`, or no Google account is connected in the hub. A Google connection
that needs reconnecting still supplies its email.

Configured `terraform.output` paths are absolute or repository-root-relative. Outputs that differ
only in spelling, such as `infra/iam.tf` and `./infra/iam.tf`, form one file; two outputs resolving
to the same absolute path are refused before anything is written. Each written output path is
printed, including completed outputs before a later write fails. Combined output, replacement and
duplicate resource ownership follow the generator library's rules. The CLI does not apply Terraform
or manage providers, backends or state. The connected Google account receives the Token Creator
binding on each generated identity.

## Build and integration

The executable's Go entry point is `vault/cmd/distributed-vault`; the runtime package is
`vault/exec` (Go package name `vaultexec`). The runtime exposes `NewClient`, `Client.Profiles`,
`Client.Token` and `Run(ctx, client, profile, Options) (int, error)`. `Options` supplies argv,
environment, directory, streams and a Unix signal channel. `Run` owns process-wide job control: a
child stop suspends its calling process. Use a dedicated process for an interactive invocation.
Callers retain ownership of custom stream readers/writers: input reads must unblock when the
invocation ends, and output writes must not block indefinitely.

`distributed-vault` is Unix-only and needs no service unit or persistent credential directory.
