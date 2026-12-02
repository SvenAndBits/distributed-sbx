# Provider login recovery

This notice means the node cannot read, update or serve the provider credential named in the notice.
Broker notices affect logins inside the node's sandboxes. The hub's GitHub and Google connections
are separate; reconnecting them does not repair a harness login.

A write failure does not mean the provider login is missing or expired. Repair the reported storage
or permission problem before retrying the write; signing in again is not a substitute for write
access.

1. Read the notice's detail. Repair malformed credentials or permissions as the account running the
   node. Preserve other credentials. A missing or replaced bound database is not a new empty store.
2. Repair the credential source configured for that provider, as the account running the node. The
   shipped catalog reads Claude Code's `anthropic` from its native Keychain item on macOS and
   `~/.claude/.credentials.json` on Linux. OpenCode's `opencode-anthropic`, `openai`,
   `github-copilot`, and `xai` use native V2 SQLite credentials in the node account's OpenCode
   database. The two Anthropic grants have separate authorities, including in a topic that declares
   both harnesses. A login is brokered only for a harness the topic's project image declares. An
   operator-defined catalog can choose different sources.
3. If login is needed, sign in through a flow that updates that source:
   - On Linux with Claude Code's default configuration, use `claude auth login` for `anthropic`. A
     custom `CLAUDE_CONFIG_DIR` changes where Claude writes; the login must update the file
     configured in the node's catalog.
   - On macOS, use the node account and the same effective Claude profile for host login and sandbox
     OAuth. The broker selects that profile's native Keychain item. For denied access, run
     `distributed-node claude-keychain authorize` in a logged-in desktop session. If the item is
     absent, initialize it with that explicit command before the first sandbox login. Initialization
     grants no provider login; use `claude auth login` or the sandbox login flow afterward. Ordinary
     missing-item reads do not initialize storage. Shared-tool calls can show macOS dialogs,
     including during background operations. An update can recreate the item if it disappears
     between reading and the tool's upsert.
   - For OpenCode, sign in through its native V2 provider login. A topic binds the host's selected
     credential ID at preparation; changing the host's active account later does not redirect it. A
     login inside a bound sandbox replaces that bound row's tokens. First login reserves and creates
     a host row once. If the bound row was deleted, restore that credential or explicitly recreate
     the environment to select the current host account; restart does not rebind it.
4. Retry the failed provider request. A successful read clears only the read notice; a successful
   write clears only the write notice for that grant. Restarting a sandbox alone does not repair
   credential storage or permissions.

Dismissing the notice only hides it.
