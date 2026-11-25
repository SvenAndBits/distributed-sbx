# Generate vault Terraform in hubd from the composed config

Status: accepted 2026-11-18; superseded in part by
[ADR 0057](../adr/0057-replace-agent-sessions-with-topic-scoped-operator-terminals.md) 2026-11-24:
the requirement of a session and `DISTRIBUTED_TOKEN`

## The Problem

`distributed-vault generate-terraform` read the configuration stamped on a sandbox preparation
through the guest-only vault bearer, so it failed in every host-topic session and terminal, and a
project could not generate its IAM Terraform before it had a prepared sandboxed topic.

## Options Considered

- Read `.distributed/sandbox.yaml` from the checkout, as the removed `--config` mode did.
- Give host topics a vault bearer, or a new read-only topic-scoped config bearer on the privileged
  listener.
- Keep CLI-side generation, and serve the hubd-composed effective config through a session route.
- A hub action and MCP tool where hubd renders the files and writes them into the checkout through
  the node.
- **The CLI calls a session route with `DISTRIBUTED_TOKEN`. The node forwards the request for the
  session's topic to hubd. hubd composes that topic's current effective configuration for either
  placement, takes the operator email from its Google connection, renders the Terraform and returns
  path and content pairs. The CLI writes them into its checkout.**

## Rationale

The effective configuration is composed by hubd from the checkout file, the project or ad-hoc hub
layer and the catalog defaults. A checkout read cannot know the hub layers, so it produces Terraform
for a different configuration. A vault bearer on host topics would hand cloud-token minting to
unconfined processes and break the rule that vault routes are absent from the privileged listener.
Generation needs no cloud credential, only the session's topic, which the session token already
identifies on both listeners. Rendering in hubd puts composition and generation next to the
configuration's owner and removes the stamped-config read path. hubd impersonates service accounts
with the connected Google account, so that account's recorded email is the member that needs the
Token Creator binding; `--operator` is redundant. The operator chose the CLI over a hub action.

## Notes

- Generation reads the current composition, not the preparation stamp; a guest generates for the
  configuration its next restart applies.
- Generation requires a running harness in the session (terminals carry `DISTRIBUTED_TOKEN` only
  then) and a connected Google account in the hub. A connection that needs reconnecting still
  supplies its email.
- Topics without a project are refused: ad-hoc topics are offered no cloud integrations
  ([ADR 0042](../adr/0042-sandbox-topics-without-a-project.md)).
- Absolute `terraform.output` paths from the hub layer are now written on the host as the operator's
  user when generating from a host session, not only inside a guest. Relative paths resolve against
  the Git root of the CLI's working directory, while hubd composes from the topic's checkout; a host
  session in another worktree writes there.
- Supersedes the stamped-config read introduced in #763. A session token fits here although
  [ADR 0010](../adr/0010-authenticate-mcp-calls-with-a-topic-credential.md) rejects it for MCP:
  generation is one call within a running session, not a capability that outlives it.
