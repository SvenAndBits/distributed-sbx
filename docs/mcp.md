# Hub MCP server

Enable **Distributed MCP server** in New topic or on a topic's MCP card. Claude Code (including
Claude Desktop's) and OpenCode receive the `distributed-hub` MCP server automatically. Tools can act
on any topic and on the instance's nodes, projects and settings.

At preparation and restart the node also writes the server into the guest's `~/.claude.json` and
global `opencode.json`, and pre-allows its tools in `~/.claude/settings.json` and `opencode.json`,
keeping every other setting in those files. Claude Code or OpenCode started by hand in a terminal
finds the server there. Turning the setting off removes both entries at the topic's next restart;
turning it on adds them at the next restart. An empty `~/.claude.json` or `~/.claude/settings.json`
is written anew. One that is not valid JSON is moved to `<file>.malformed-<UTC time>` beside it and
replaced, and the topic shows a notice naming the moved file.

The node writes `~/.claude/settings.json` at every preparation and restart, with the setting on or
off, because the file also holds Claude Code's
[agent instructions](sandboxing.md#agent-instructions).

## Tool permissions

The **MCP** page lists every tool, grouped by operation. Each tool has three levels:

- **Allow** runs the call immediately.
- **Needs approval** holds the call until you review it in the hub.
- **Blocked** refuses the call and omits the tool from the harness's tool list.

Most metadata reads and non-critical edits are allowed by default. Replacing a GitHub or GitLab
token is blocked. Check the **MCP** page for each tool's level and change it there if needed.

Use a group's button bar to change every tool in that group. **Custom** means the tools have
different levels. A reset button restores the built-in defaults on the MCP page or the current hub
defaults in a topic.

**Customize tools** in New topic and **Manage tools** on a topic's MCP card set topic overrides. The
card shows changed permissions. A tool resolves its level from the topic override, then the hub
default, then the built-in default. Changes to hub defaults reach topics without overrides.
Permission changes apply at call time, including calls from already-running harnesses.

## Tools

The catalog in `hubd/api/mcp_catalog.go` has these tools, grouped as on the **MCP** page, with their
built-in default levels. Each tool calls the hub API route of the same operation.

### Hub

| Tool                  | Default        |
| --------------------- | -------------- |
| `get_hub`             | Allow          |
| `get_overview`        | Allow          |
| `list_repositories`   | Allow          |
| `get_config_schema`   | Allow          |
| `close_relay_lease`   | Needs approval |
| `list_sandbox_images` | Allow          |
| `dismiss_notice`      | Allow          |

### Nodes

| Tool                      | Default |
| ------------------------- | ------- |
| `list_nodes`              | Allow   |
| `delete_node`             | Blocked |
| `rename_node`             | Allow   |
| `probe_sandbox`           | Allow   |
| `get_node_file_details`   | Allow   |
| `create_enrollment_token` | Blocked |
| `list_enrollment_tokens`  | Blocked |
| `get_node_storage`        | Allow   |
| `set_node_storage`        | Blocked |
| `get_node_notices`        | Allow   |

### Accounts

| Tool                   | Default |
| ---------------------- | ------- |
| `get_github`           | Blocked |
| `link_github`          | Blocked |
| `replace_github`       | Blocked |
| `rename_github`        | Blocked |
| `unlink_github`        | Blocked |
| `check_github`         | Blocked |
| `cancel_device`        | Blocked |
| `start_device`         | Blocked |
| `get_gitlab`           | Blocked |
| `link_gitlab`          | Blocked |
| `replace_gitlab`       | Blocked |
| `rename_gitlab`        | Blocked |
| `unlink_gitlab`        | Blocked |
| `check_gitlab`         | Blocked |
| `get_google`           | Blocked |
| `set_google_client`    | Blocked |
| `disconnect_google`    | Blocked |
| `authorize_google`     | Blocked |
| `complete_google_auth` | Blocked |
| `check_google`         | Blocked |

### Projects

| Tool                          | Default        |
| ----------------------------- | -------------- |
| `list_projects`               | Allow          |
| `list_project_moves`          | Allow          |
| `move_project`                | Needs approval |
| `recheck_project_move`        | Needs approval |
| `list_project_nodes`          | Allow          |
| `remember_project_node`       | Allow          |
| `list_project_favorites`      | Allow          |
| `set_project_favorite`        | Allow          |
| `clear_project_favorite`      | Allow          |
| `project_denials`             | Allow          |
| `get_project_config`          | Allow          |
| `get_docker_cache`            | Allow          |
| `rebuild_docker_cache`        | Needs approval |
| `delete_docker_cache`         | Blocked        |
| `set_project_config`          | Needs approval |
| `delete_project_config`       | Needs approval |
| `allow_project_hosts`         | Needs approval |
| `get_adhoc_sandbox_config`    | Allow          |
| `set_adhoc_sandbox_config`    | Needs approval |
| `delete_adhoc_sandbox_config` | Needs approval |
| `allow_adhoc_sandbox_hosts`   | Needs approval |
| `get_project_silence`         | Allow          |
| `show_project_credential`     | Blocked        |
| `set_project_credential`      | Blocked        |
| `clear_project_credential`    | Blocked        |

### Topics

| Tool                       | Default        |
| -------------------------- | -------------- |
| `get_topic_fleet`          | Allow          |
| `set_topic_fleet`          | Needs approval |
| `create_topic`             | Needs approval |
| `get_topic_vault`          | Allow          |
| `set_topic_vault`          | Needs approval |
| `open_relay_lease`         | Needs approval |
| `retry_relay`              | Needs approval |
| `reset_topic`              | Needs approval |
| `get_topic_lifecycle`      | Allow          |
| `get_topic_claude_desktop` | Allow          |
| `set_topic_claude_desktop` | Needs approval |
| `get_topic_storage`        | Allow          |
| `set_topic_storage`        | Needs approval |
| `get_topic_config_drift`   | Allow          |
| `get_topic_denials`        | Allow          |
| `get_topic_notices`        | Allow          |
| `rename_topic`             | Allow          |
| `delete_topic`             | Blocked        |
| `set_topic_status`         | Needs approval |
| `dismiss_ending`           | Needs approval |
| `delete_docker_data`       | Blocked        |
| `force_stop`               | Needs approval |
| `suspend`                  | Needs approval |

### Fleet

| Tool                        | Default |
| --------------------------- | ------- |
| `get_fleet`                 | Allow   |
| `import_fleet_credential`   | Blocked |
| `generate_fleet_credential` | Blocked |
| `delete_fleet_credential`   | Blocked |
| `rename_fleet_credential`   | Blocked |
| `create_fleet_machine`      | Blocked |
| `update_fleet_machine`      | Blocked |
| `label_fleet_machine`       | Allow   |
| `delete_fleet_machine`      | Blocked |

### Settings

| Tool                          | Default |
| ----------------------------- | ------- |
| `get_network_silence`         | Blocked |
| `add_network_silence`         | Blocked |
| `remove_network_silence`      | Blocked |
| `get_settings`                | Blocked |
| `import_ssh_key`              | Blocked |
| `delete_ssh_key`              | Blocked |
| `update_ssh_settings`         | Blocked |
| `scan_ssh_host`               | Blocked |
| `set_registry_credential`     | Blocked |
| `clear_registry_credential`   | Blocked |
| `set_sandbox_log_level`       | Blocked |
| `clear_sandbox_log_level`     | Blocked |
| `set_preview_cap`             | Blocked |
| `clear_preview_cap`           | Blocked |
| `set_sandbox_instrumentation` | Blocked |
| `set_relay_settings`          | Blocked |
| `set_shells`                  | Blocked |
| `get_storage_defaults`        | Blocked |
| `set_storage_defaults`        | Blocked |

The ad-hoc sandbox tools manage the hub-wide sandbox configuration for topics with no project.
`get_adhoc_sandbox_config` returns YAML, its generation and whether a configuration is present.
`set_adhoc_sandbox_config` and `delete_adhoc_sandbox_config` require the current generation.
Deleting the configuration restores sandbox defaults. Set refuses `build`, `host.expose`,
`env.files`, `secrets.sources` and Dockerfile inputs. `allow_adhoc_sandbox_hosts` appends hosts
while preserving comments and other settings.

Docker cache reports include each node's last reported state, even while disconnected.
`rebuild_docker_cache` and `delete_docker_cache` act on one connected node; Delete removes the
project's golden cache, not a topic's Docker data.

## Approvals

Pending calls appear under **Pending approvals** above the tabs of the calling sandbox, on its MCP
card and on the MCP page. While a call is pending, the calling topic's sidebar row shows a waiting
dot and a tinted name ("Approval pending"); stopped rows stay unmarked.

**Review** shows the tool, calling topic, arguments with declared secrets redacted, resolved target
and expiry.

- **Once** runs this call.
- **Always** runs this call and sets the tool to Allow for the calling topic, for every target.
  Change it back on that topic's MCP card.
- **Deny** refuses this call.

A call expires after five minutes. **Later** closes the review and leaves the call pending. Deciding
the call, cancelling it, expiry or restarting hubd removes it from the queues and clears the row's
marker. A later decision cannot run a call that is no longer pending. Hubd logs each call's tool,
calling topic, access level and outcome.

## Tool list changes

Harnesses keep the tool list they loaded at startup, so newly unblocked tools appear when the
harness reloads that list: when Claude Code or OpenCode is started again. Blocking a tool or
disabling the integration refuses subsequent calls immediately. Topic permissions are retained
through Stop, Archive and Restart, and removed when the topic is deleted.

## Scope and credentials

The MCP credential belongs to the sandboxed topic, not to the operator or an individual process. Any
process in that VM can use it. Tool permissions are the control over what those processes can do
across the instance; allowing a powerful tool can affect other topics and credentials.

MCP settings routes, approval decisions, attach tickets, terminals, the generic node proxy,
authentication, and binary or streaming downloads are not tools and cannot be enabled through tool
permissions.

## Agent topic creation

`create_topic` (Needs approval by default) accepts the same options as the New topic dialog. For a
project topic, use `probe_sandbox` (Allow) to get its checkout directory on the selected node. Set
`clone: true` to clone a missing checkout.

For a project-backed sandbox, use the probe's integration profiles, registry mappings and secrets to
build the Vault selection. Send profiles as `{name, profile}` pairs, registries as mapping objects,
and secrets as `{name, gcp, hosts}` without the probe's secret `terraform` field. Replace null lists
with `[]`, including `gcp.bindings`, `network.allow`, and secret `hosts`. Hubd checks grants against
the composed project configuration. The node must be connected when creating a topic with Vault
grants. Registries and secrets require a connected Google account in the hub.

`claudeDesktop` is on unless the request sets it to `false`; see
[Claude Desktop's destinations](claude-desktop.md#claude-desktops-destinations).

Use `get_fleet` (Allow) to find the IDs of machines linked to the selected node. Machines shared at
creation start with Require approval. To change grants later, `set_topic_vault` and
`set_topic_fleet` both default to Needs approval.
