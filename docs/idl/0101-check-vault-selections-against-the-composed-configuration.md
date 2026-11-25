# Check Vault selections against the composed configuration

Status: accepted 2026-11-23

## The Problem

hubd stored a topic's Vault selection as sent and checked only its shape. An agent profile or guest
registry the project does not declare still took effect on the node: sandbox egress to its hosts,
and tokens for its service account wherever the hub's Google account can impersonate it. Undeclared
secret names and build registries were ignored. Only the operator's dialog sent selections, built
from the sandbox probe, so the project's configuration was the practical limit.
[ADR 0053](../adr/0053-let-mcp-tools-act-on-the-whole-instance-including-topic-creation.md) lets
agents send selections through `create_topic` and `set_topic_vault`.

## Options Considered

- Keep storing selections unchecked and document that whoever can call the routes chooses service
  accounts and egress hosts freely, limited only by Google IAM.
- Check every new or changed selection against the composed configuration (checkout and hub layers).
- Check against the hub layer only. Profiles declared in the checkout's `.distributed/sandbox.yaml`,
  where the documentation puts them, could no longer be granted.

## Rationale

The check is chosen with the composed configuration as its reference, the same composition the
dialog's probe and Terraform generation use
([IDL 0093](0093-generate-vault-terraform-in-hubd-from-the-composed-config.md)). A grant then
depends on what the project declares, not on what the caller sends. It is handler validation that
applies to the dialog and to agents alike, not an MCP restriction.

- hubd refuses a profile, service account, network host, registry or secret the configuration does
  not declare, on `POST /api/topics` and on `PUT /api/topics/{topicId}/vault`.
- For both routes, the successful composition read is the approval boundary. The check uses the
  configuration returned by that read, not the configuration at commit time. Edits after the read,
  even before the write commits, do not invalidate the snapshot or trigger another check. A grant
  carried forward unchanged on set-vault is not checked again.
- The checkout can be edited outside hubd. Fencing only the hub layer would not keep the composed
  configuration unchanged through commit. Set-vault composes before taking the Google issuance
  mutex; its transaction still checks the Vault revision so another approval edit cannot be
  overwritten.
- Only a selection with at least one profile, registry or secret is checked.

## Notes

- Agents can edit the checkout layer. An agent that first adds a profile to the checkout's
  configuration can then request it; the check stops mistaken or invented requests, and the access
  level of `create_topic` and `set_topic_vault` remains the gate.
- Creating a topic with a Vault grant needs its node connected and a checkout, as the probe does. A
  project topic without grants is still recorded while its node is away, and a retried creation that
  already committed still answers with its topic.
