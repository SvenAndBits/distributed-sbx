# Broker OpenCode logins only when the node host has OpenCode

Status: accepted 2026-11-26

## The Problem

Every topic whose harnesses include OpenCode selects the OpenCode logins (`opencode-anthropic`,
`openai`, `xai`). Preparing each one asks the node host's `opencode` for its native store, so a node
without `opencode` on its service's PATH failed every such topic with "resolve native OpenCode store
location: opencode is not on PATH". The doctor reports that absence as a pass, and no install
document lists OpenCode as a node prerequisite.

## Options Considered

- Require OpenCode on every node host and fail the doctor check without it.
- **Treat OpenCode on the node host as optional. Without `opencode` on the node's PATH, a topic
  holding no custody gets no OpenCode grant, and OpenCode in the guest signs in by itself.**

## Rationale

The product owner decided that OpenCode on the node host is optional. A node used only for Claude
Code should not need a second harness installed to create topics. The brokered login exists to share
the host's OpenCode login; without a host OpenCode there is no host login to share.

## Consequences

- Only absence skips: `oauthgrant.Store.PrepareOpenCode` reports `brokered == false` when the store
  resolver's error wraps `exec.ErrNotFound`, which `opencodeserver.Locate` returns only when no
  `opencode` is on the node's PATH. An installed OpenCode without its store, one that fails to run,
  and a store other than the one existing grants are bound to remain errors.
- A skipped service mints no sentinel and writes no custody. `Node.composeGrants` opens the
  service's inject domains and flow endpoint hosts as ordinary egress, so the guest's own login
  reaches its provider. The guest's OpenCode is still initialized, with no seeds, and neither its
  global configuration nor the launch-time inline configuration pins the Anthropic login plugin or
  forces HTTP transport: launch composes only the grants that hold sentinels for the generation.
  OpenAI and xAI logins made in the guest keep their real tokens in the VM.
- An Anthropic login in the guest exists only when the project's own OpenCode configuration adds a
  plugin for it. It exchanges at the token endpoint `anthropic` (Claude Code) shares with
  `opencode-anthropic`, and only the OpenCode grant requires the grant marker, so the exchange is
  unmarked. In a topic that also holds the `anthropic` grant, the runtime can route it to that
  grant: the node then records it as the node's Claude Code login, replacing the one it held, and
  the guest receives sentinels. That routing is the runtime fork's; this repository shows it only in
  the runtime-tagged proxy proof. Without the `anthropic` grant the real tokens stay in the VM. The
  product owner accepted this behaviour.
- A topic that already holds custody keeps it: its grant is prepared from the bound database, which
  needs no `opencode` executable. Custody is per environment generation, so Destroy & recreate
  prepares the new generation without custody, and its OpenCode services are skipped.
- The doctor's pass for an absent OpenCode says that OpenCode logins are not brokered.
