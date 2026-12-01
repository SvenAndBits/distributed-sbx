# Claude Desktop

`distributed-claude-desktop` lists the hub's topics as SSH hosts in Claude Desktop, so Claude
Desktop can open a remote session in a topic's sandbox. It runs on the operator's machine, next to
Claude Desktop, and is installed with Homebrew.

SSH connections go from the operator's machine to hubd, through the node's tunnel to an OpenSSH
server in the topic's sandbox. The helper is the SSH `ProxyCommand` for each topic; SSH itself runs
between the operator's machine and the sandbox.

## Install

The helper is a formula in the Homebrew tap, for macOS 26 or later. `distributed-doctor install`
does not install it.

```sh
gh auth setup-git
brew tap SvenAndBits/distributed-sbx https://github.com/SvenAndBits/homebrew-distributed-sbx
brew trust svenandbits/distributed-sbx
brew install distributed-claude-desktop
distributed-claude-desktop login --hub https://hub.example.com
brew services start distributed-claude-desktop
```

The service runs `distributed-claude-desktop sync` as the logged-in user and logs to `$(brew
--prefix)/var/log/distributed-claude-desktop.log`. `distributed-doctor update` upgrades the formula
with the other components and restarts the service when it is running.

## Log in

```sh
distributed-claude-desktop login --hub https://hub.example.com
```

`login` asks for the hub password and opens a hub session for the helper. It reads the password from
the terminal without echo, or one line from standard input when standard input is not a terminal. It
does not take the password as an argument.

The hub URL must use `https://`. `login` sends the hub password and every later request carries the
session token, so it accepts `http://` only for a hub on the same machine: `localhost`, a name
ending in `.localhost`, an address in `127.0.0.0/8`, or `::1`.

A hub session lasts 30 days. Run `login` again before it ends; after it ends, connections fail with
`the hub login has expired or was closed: run distributed-claude-desktop login`, and `sync` stops
asking the hub until the next `login`.

`sync` runs as a service. Every 10 seconds it reads the hub's topics and updates the SSH
configuration and Claude Desktop's host list.

`status` prints the hub, the login's expiry, the number of topics listed in Claude Desktop and
whether `~/.ssh/config` includes the helper's configuration. `status --json` prints the same as
JSON. It exits with status 1 when the helper is not logged in or the login has expired.

`logout` closes the hub session and removes everything the helper wrote. The service may keep
running: from the moment `logout` starts, `sync` writes nothing and waits for the next `login`.
`logout` first renames `credentials.json` to `logging-out.json`; a `logout` that stops part way can
be run again, and `login` refuses until it has finished.

## Doctor checks

On a Mac with the helper installed, `distributed-doctor check` reports:

| Check                        | Warns when                                                                                         |
| ---------------------------- | -------------------------------------------------------------------------------------------------- |
| `install.version-skew`       | The helper's version differs from the other installed components' (a failure, as for any of them). |
| `claude-desktop.login`       | The helper is not logged in, its login has ended, or it ends within 5 days.                        |
| `claude-desktop.ssh-include` | `~/.ssh/config` lacks the helper's `Include` block.                                                |
| `claude-desktop.service`     | The Homebrew service `distributed-claude-desktop` is not running.                                  |

Without the helper, the doctor reports it as not installed and makes no finding.

## Topics in Claude Desktop

Every topic of the hub is listed, including stopped and archived ones. A topic's entry carries the
topic's name; renaming the topic renames the entry. A deleted topic's entry is removed.

Connecting to a topic that is not running fails with `topic <id> is not running: start it in the
hub`. Connecting does not start the topic.

Claude Desktop installs its own Claude Code in the topic's guest; the default image carries no agent
and needs none. That Claude Code reaches the Anthropic API and the Claude download host through the
topic's **Claude Desktop** switch; see
[Claude Desktop's destinations](#claude-desktops-destinations). A Claude Code session that Claude
Desktop starts in a topic receives the sandbox's
[agent instructions](sandboxing.md#agent-instructions), as one started in a topic terminal does.

The topic's sandbox image needs an OpenSSH server (`sshd`) and a login user that is not locked. The
default image 3.0.0 has both. A project that builds its own image installs `openssh-server` and
unlocks its login user with `usermod -p '*' <user>`; `useradd` locks a new user by default.
Connecting to a topic whose image lacks either fails with `the sandbox image of topic <id> cannot
run the SSH server:` followed by the cause the node reports, `sandbox image has no sshd; install
openssh-server in the image` or `the image's login user <user> is locked for SSH login; ...`, and
the topic shows a notice.

The SSH user is the image's user. Until the helper has connected to a topic once, its configuration
uses `agent`, the default image's user. A topic whose image has another user fails its first
connection with `topic <id> logs in as <user>, not agent`; the next `sync`, within 10 seconds,
writes the right user.

### Claude Desktop's destinations

The **Claude Desktop** switch opens `api.anthropic.com`, `downloads.claude.ai` and
`platform.claude.com` in the topic's sandbox as ordinary egress. The switch brings no credential:
Claude Desktop's Claude Code uses the login Claude Desktop brings. The hosts are the
`claude-desktop` entry of the service catalog.

The switch is on for a new topic. Turn it off in **New topic** under Integrations, or on the topic's
**Claude Desktop** card, to keep the sandbox from reaching these hosts. MCP's `create_topic` takes
`claudeDesktop: false`, and `set_topic_claude_desktop` changes it on a topic.

The switch is the only control for these hosts. A denied request to one of them shows `Claude
Desktop switch off` in the topic's Network tab while the switch is off, and `pending restart` after
it is turned on until the next boot. Neither the topic's nor the project's denied destinations offer
an Allow rule for them.

A change on a running topic applies at its next **Restart**. Until then the card shows `Network
changes pending · restart to apply` and the topic's status reads `Ready · network changes pending`.

The switch and a declared `claude-code` harness are independent. A topic that declares `claude-code`
reaches the hosts of its brokered login whether the switch is on or off, and the login still
substitutes the node's credential on `api.anthropic.com` when the switch opens the same host.

## Files

The helper writes these files and changes nothing else:

| File                                    | Contents                                                                                                                                                                                                                                                                                                                                      |
| --------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `~/.config/distributed/claude-desktop/` | The helper's state directory (mode 0700): `credentials.json` (hub URL, session token, expiry), `id_ed25519` and `id_ed25519.pub` (the helper's SSH key), `ssh_config`, `known_hosts` (each topic's host keys), `users.json` (each topic's SSH user), `created.json`. Files have mode 0600.                                                    |
| `~/.ssh/config`                         | One block at the top, three lines: `# BEGIN distributed-claude-desktop: added by login, removed by logout`, an `Include` of the helper's `ssh_config`, and `# END distributed-claude-desktop`, followed by one blank line when the file has other content. `login` creates `~/.ssh` (0700) and `~/.ssh/config` (0600) when they do not exist. |
| `~/.claude/settings.json`               | Entries in the `sshConfigs` array whose `id` starts with `distributed-sbx/<hub id>/`. Other entries and settings keep their content and position.                                                                                                                                                                                             |

Each topic's SSH host alias is `dsbx-<hub id>-<topic id>`. `<hub id>` is 8 hexadecimal characters
derived from the hub's URL.

`sync` writes `settings.json` only when its entries change. It does not create `~/.claude`, and it
does not change a `settings.json` that is not valid JSON or that its owner has no write permission
on; it logs the problem once and retries on the next sync.

`logout` removes the `Include` block and the helper's `sshConfigs` entries, leaving an empty
`sshConfigs` array when it held only those, and deletes the state directory. When `login` created
`~/.ssh/config` and the file holds nothing else, `logout` deletes it, and `~/.ssh` when it is then
empty.

`connect` replaces a topic's host keys in the helper's `known_hosts` on every connection, before SSH
checks them. A topic recreated with **Destroy & recreate** gets new host keys and connects without a
host key prompt.

## Forwarding

The topic's SSH server allows TCP forwarding from the operator's machine to the sandbox (`ssh -L`
and `ssh -W`). It refuses remote forwarding (`ssh -R`), agent forwarding, Unix socket forwarding,
X11 and tunnel devices.

## Limits

The SSH server listens on port 29022 on the sandbox's loopback interface. A process in the sandbox
that binds this port before the first connection blocks the server: connecting fails with `the SSH
server of topic <id> cannot start: sshd cannot listen on 127.0.0.1:29022: another process in the
sandbox holds the port`, until that process releases it.

The node tunnel has no flow control. An SSH connection is dropped when more than 8 MiB is queued for
it in the tunnel, or more than 1 MiB with no progress for 5 seconds. A large transfer into a sandbox
whose process stops reading for more than 5 seconds ends its connection.

An open SSH connection counts as activity: the topic is not stopped for idleness while it is open.
