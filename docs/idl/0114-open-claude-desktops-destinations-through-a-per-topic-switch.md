# Open Claude Desktop's destinations through a per-topic switch

Status: accepted 2026-12-01

## The Problem

A sandbox reaches only the destinations on its allowlist. The destinations an agent needs, the
Anthropic API and the Claude download host, were opened because `claude-code` was among a topic's
harnesses. The default image carries no harness any more
([ADR 0062](../adr/0062-ship-no-agent-in-the-default-sandbox-image.md)), so a Claude Desktop session
in a default topic would be denied. Claude Desktop installs its own Claude Code in the guest and
brings its own login; it needs destinations, not a brokered credential.

## Options Considered

- Open the destinations for every sandbox.
- Open them only when the project's sandbox configuration names a service.
- **A per-topic switch, on by default, in New topic and on the topic.**

## Rationale

Claude Desktop is the supported way to run an agent in a default topic, so it has to work without
configuration. An API host that is always reachable is also a way for data to leave a sandbox, so an
operator must be able to close it for one topic. The topic already carries switches of this kind for
Docker and the hub MCP server.

## Consequences

- The catalog gains a service without credentials that names the destinations Claude Desktop's
  Claude Code uses. Which destinations those are is measured in a sandbox, not assumed.
- 2026-12-01: until that measurement, the `claude-desktop` entry carries the hosts the `anthropic`
  login opens (`api.anthropic.com`, `downloads.claude.ai`, `platform.claude.com`), provisionally.
- The topic stores the switch; creating a topic sets it on unless the operator turns it off.
  Changing it takes effect at the next restart, like other network changes.
- A topic that declares `claude-code` still gets its destinations from that harness's login service;
  the two do not depend on each other.
