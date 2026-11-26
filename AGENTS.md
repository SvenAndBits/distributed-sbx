# AGENTS.md

Repository guidelines. `vision.md` sets out the product purpose, principles, and non-goals.
`ARCHITECTURE.md` describes the system as built.

## Names

- **distributed-sbx** — the product: isolated Linux microVM sandboxes, called topics, on the
  operator's machines.
- **node** — the node daemon, `daemon/`. Runs each topic's sandbox VM, owns its terminals' PTYs,
  dials hubd.
- **hubd** — the hub daemon, `hubd/`. Node registry, orchestration, the only persistent DB.
- **hub** — the operator app, `web/` bundled by `app/`.
- **doctor** — `doctor/`. Installs, checks, repairs and updates the other components.

## Before you …

| Before you                                                                                                                                        | Read                                                   |
| ------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------ |
| change anything an operator sees                                                                                                                  | [`.agents/ui.md`](.agents/ui.md)                       |
| change `migrations.go`, read or change a file an operator has, rename a configuration key, move a unit, or change what an installed machine holds | [`.agents/migrations.md`](.agents/migrations.md)       |
| delete a function, field or branch, or add a guard or fallback                                                                                    | [`.agents/deleting-code.md`](.agents/deleting-code.md) |
| write a test that crosses a process, or run a suite                                                                                               | [`.agents/testing.md`](.agents/testing.md)             |
| open or review a pull request                                                                                                                     | [`.agents/pull-requests.md`](.agents/pull-requests.md) |
| write a change file                                                                                                                               | [`.agents/changes.md`](.agents/changes.md)             |

## Rules

- **Keep implementations simple.** Use the simplest complete solution. Introduce abstractions only
  for a second caller. Avoid dependencies for functionality that can be implemented in a few hundred
  lines.
- **Preserved:** hubd's database, managed Docker volumes and their manifests. Migrations are an
  append-only list, no down path; migration 1 is the baseline schema. A migration that drops rows an
  operator would miss is agreed with the operator first and ships an `upgrading` change file.
  Missing expected data fails; it is never replaced with an empty disk. Stop, Archive, Restart,
  disabling Docker and Destroy & recreate keep the whole volume store, metadata and anonymous
  identities included. Only confirmed Docker-data deletion, topic deletion, or Docker's own explicit
  volume deletion removes it.
- **Upgrade protocol components together.** The wire protocol, REST API and flags may break between
  releases. Update node, hubd and hub together, change every implementation, and remove the old
  path. Do not add shims, version negotiation or dual-format readers.
- **Keep the MCP catalog synchronized.** A hub REST API change updates the MCP catalog in the same
  change. Agree new or removed tools and changes to default access levels with the operator. Access
  levels are the only restriction on MCP tools: a tool binds its operator route as it is, with no
  placement checks on targets, argument limits or safety adapters beyond the rulings in
  [ADR 0053](docs/adr/0053-let-mcp-tools-act-on-the-whole-instance-including-topic-creation.md). Put
  a proposed restriction to the operator as a question; do not adopt it from a review.
- **Use a harness's own mechanisms.** Before building process discovery, schema copies, validators
  of upstream formats or handshakes around Claude Code or OpenCode, check whether the harness
  already provides the behavior and ask the operator first
  ([ADR 0026](docs/adr/0026-delegate-opencode-plugin-and-store-management-to-opencode.md)).
- **Installed-machine changes outside the schema** (renamed keys, relocated units, re-enrolment)
  require an operator decision: implement a doctor migration or document manual steps in an
  `upgrading` change file. Record that decision in the change file.
- **Document every guard's purpose** at the branch: disk integrity, version handling or caller
  validation. If the purpose is unclear, investigate, then document and test the guard or remove it.
- **Obsolete code is deleted.** Grep the whole tree first, including `web/`, `app/`, `setup/`,
  `packaging/`, `e2e/`, `.github/`, `Makefile`; say in the PR where you looked.
- **Screens contain facts and controls.** Do not add explanatory captions, field hints, empty-state
  sentences or duplicate columns. Use headings for section names, placeholders for field names, and
  tooltips or `aria-label`s for accessible descriptions. Put prerequisite explanations in `docs/`.
  Show warnings only while their conditions apply. Keep recurring operational information on screen;
  put introductory guidance in documentation.
- **Interaction primitives come from Base UI** (or whatever shadcn builds on). Compose these
  primitives into application components following `web/src/ui/menu.tsx`. Replace existing
  hand-rolled primitives with Base UI components.
- **Test against real dependencies.** Use real `bash`, loopback sockets, HTTP on `127.0.0.1:0` and
  SQLite files in temporary directories. Mock only inaccessible dependencies, such as paid APIs, or
  nondeterministic inputs such as clocks.
- **Include tests for every feature.** For changes crossing a process boundary, decide whether an
  end-to-end test is needed. Document the reason if it is not.
- **Keep iteration tests focused.** Run one package, one `-run` filter or one spec file. Run `make
  ci` once before pushing. Do not repeat a suite a subagent just ran.
- **Do not hide test failures.** Fail on missing credentials, do not replace the subject under test
  with a stub, and do not silently narrow coverage. Assert preconditions as well as outcomes.
- **Avoid workarounds that hide defects.** Do not use `sleep` for synchronization, retry races, use
  `any`, swallow errors, hardcode paths or introduce unnamed magic numbers. If a proper fix is not
  possible, preserve a failing test or open an issue.
- **Resolve tooling and API blockers.** Manage missing tools through `devbox.json`, read source for
  unclear APIs, and report the problem and its resolution.
- **Use `make` as the project entrypoint** from a clean checkout. `make ci` is the final check;
  direct `go test` and `vitest` commands are for iteration. `make lint` must have zero findings. Use
  formatter output without manual formatting changes.
- **Keep protocol definitions synchronized.** Change `protocol/` and `web/src/api/protocol.ts` in
  the same commit. A test checks their agreement.
- **Document the node guest API.** `api.node.yaml` must match `daemon/httpapi.Server.vaultRoutes`
  and `mcpRoutes`, with no dangling `$ref`s. Commit routes together with their documentation; `make
  ci` checks coverage. Describe behavior in handler doc comments, not in this inventory file. Do not
  document hubd routes.
- **Include a change file in every PR** under `.changeset/`. Use `housekeeping` for changes with no
  externally observable behavior.
- **Work in a worktree:** `wt switch --create <type>/<alias> --base main`; root stays on `main`.
  Types `feat` `fix` `docs` `refactor` `test` `chore`; alias in kebab-case. Then `make setup`.
- **Preview visual changes with `make mock`** before implementation. The operator inspects the mock.
  Use existing components and justify new ones in the PR. Include a scene for every relevant state.
  Follow `.agents/ui.md`.
- **Remove temporary plans before merging.** Delete plans, ledgers, mocks and design canvases
  created for the change. ADRs and IDLs are permanent decision records, not temporary plans.
- **Keep decision records and current architecture distinct.** Before designing or changing an area,
  read its ADRs and IDLs, following the `decision-records` skill. Record architecture decisions in
  `docs/adr/` and important implementation decisions in `docs/idl/`, including context, evaluated
  alternatives, reasoning and consequences. Supersede merged records when decisions change.
  `ARCHITECTURE.md` describes the current implementation and links to records for detailed
  rationale; update it when implementation lands. Task lists link to relevant records and include
  any required architecture updates. Keep approved work in its active task list or pull request, not
  in standing documentation.
- **Documentation describes the current state.** Except for ADRs and IDLs, `docs/`,
  `ARCHITECTURE.md` and READMEs describe what the checkout supports, including current limits. Do
  not use them for unshipped promises, deferred work, upgrade or migration notes, test evidence, CI
  run ids, dated rulings or PR narrative. Put upgrade steps in the change file and evidence in the
  PR body.
- **Merge only after CI passes and independent review is complete.** Fix flaky tests rather than
  rerunning or skipping them. Use a fresh agent to review the PR.
- **Never create a pre-release without prior operator approval.** Pre-releases are created manually
  by the operator or by an agent explicitly tasked by the operator to create one. They are not part
  of normal feature development or routine branch testing. This checkout has no pre-release
  workflow. See `docs/releasing.md`.

## Writing style

- Use plain, direct language in errors, status messages, logs, documentation and comments. Name the
  actual component, operation or field directly.
- State what failed or changed first. Add a cause or next step when known and useful. Validation
  messages state the requirement; limit errors name the limit and include its value when available.
- Avoid personification, metaphors, aphorisms and vague references such as "that" or "nothing here".
  Use technical terms when they are precise. Keep wording concise without omitting useful details.
- Review each message in context. This is a readability rule, not a banned-word list. Preserve
  diagnostic details and meaningful distinctions when rewriting. State what was observed;
  distinguish unknown state from failure and inferred causes from confirmed ones.

Examples (avoid → prefer):

- "the node did not answer what this checkout declares" → "Could not load the topic environment from
  the node"
- "build the way in" → "Initialize authentication"
- "a camera has a zoom greater than zero" → "Zoom must be greater than zero"
- "nothing: this component would not say what version it is, so there is nothing to compare" →
  "Skipped: could not determine the installed version"

## Layout

```
protocol/   Go — the wire contract. Imported by both daemons, mirrored in TypeScript.
filedetails/ Go — bounded image, media and archive metadata parsers shared by node and hubd.
tunnel/     Go — the reverse tunnel: framing, and both ends of it.
daemon/     Go — node. PTY ownership, VT emulation, REST/WS, reverse tunnel.
hubd/       Go — hub daemon. Node registry, enrollment, tunnel server, authentication and API. No UI.
setup/      Go — daemon installation, environment files, service units and credential prompts.
doctor/     Go — component installation, diagnostics, repairs and updates.
web/        Vite + React + TypeScript — the hub. Shipped separately from hubd.
app/        Electron + TypeScript — a Chromium window around web/dist, a preload bridge, a cookie jar.
vault/      Go — cloud profiles, IAM Terraform generation, and the sandbox credential CLI.
packaging/  Units, package definitions, Dockerfiles, Homebrew formulae.
e2e/        Go — the tests that need more than one process.
fleet/      Go — public-only OpenSSH client configuration and the `distributed-fleet` command.
claudedesktop/ Go — `distributed-claude-desktop`: topics as Claude Desktop SSH hosts, the SSH ProxyCommand.
sshkeys/    Go — public SSH configuration shared by hubd and node: endpoints, known hosts, keys.
relayhttp/  Go — HTTP transport rules shared by the relay hops.
projectidentity/ Go — repository identities of projects shared by hubd, node and the protocol.
logging/    Go — the process-wide log level for both daemons.
internal/   Go — test helpers shared across packages.
third_party/ Vendored upstream code with local changes.
testdata/   Protocol and tunnel fixtures, and recorded terminal output for the VT emulator tests.
docs/       Operator documentation; adr/ and idl/ contain developer decision records.
plugins/    The Claude Code plugin: skills on configuring a project's sandbox and its image builds.
.agents/    The detail behind this file, read when the work reaches it.
```

- Node, hubd, the hub and the doctor share one version line and are released together. `app/`
  bundles `web/dist` verbatim, no desktop-only screens; its one addition is main-process requests,
  feature-detected.
- The doctor is a pure-Go command on every platform, with no service unit. The platform-specific
  packaging requirements below apply to the daemons.
- The macOS hubd is built on a Mac with cgo (`make darwin-hubd`), never cross-compiled.
  `packaging/darwin-hubd-verify.sh` refuses a `CGO_ENABLED=0` build.
- The sandbox node is built outside devbox (`make sandbox-node`), on the architecture it is for.
  `packaging/node-verify.sh` refuses one that is untagged, static, or carries a runpath. Targets:
  linux/amd64 and Apple Silicon (VM boots recorded), linux/arm64 (built, statically verified, no
  recorded VM boot). There is no Intel macOS node.
- `.agents/testing.md` says which sandbox suite runs where under which tag.

## Commands

Tools come from `devbox.json`, loaded by direnv. If a tool is missing or is the system version:
`devbox run -- <cmd>`. Never install a toolchain by hand.

```
make setup     install project dependencies
make fmt       format everything, in place
make lint      format check (Go, TS, Markdown) + vet + golangci-lint + biome + tsc
make test      all tests, both languages
make build     both daemons, their helpers, the plugin bundle and the hub's bundle
make plugins   the guest OpenCode login plugin bundle alone; the sandbox suites want it first
make mock      web/mock/*.mock.tsx into web/mock-dist
make app-test  the desktop shell's unit tests, headless
make app-window-test  a real Electron window (needs a display)
make app       the desktop app, for the platform you are on
make ci        exactly what CI runs
make change    write a change file for what you just changed
make golden    regenerate golden files after an intentional change
make deb       .deb packages, both daemons and the doctor, both architectures
make tarball   the release tarballs, every platform, plus the app
make brew      the Homebrew formulae, from the tarballs' checksums
make image     the hub daemon's container image
```

CI is authoritative. If local `make ci` passes but CI fails, investigate and correct the difference.

Sandbox targets, none in `make ci`:

```
make guest-image      the raw /opt/distributed guest filesystem image, for this architecture
make sandbox-node     the sandbox-capable node, natively, outside devbox
make runtime          the fork microsandbox runtime, fetched from the fork's release and verified
make sandbox-smoke    test all guest-facing paths in one topic and VM boot, then test reset cleanup
make sandbox-docker   test managed Docker in a separate microVM and project-image retention after topic deletion
make sandbox-ssh-production  production SSH preparation and lifecycle, with the demo credentials
make e2e-sandbox-package  install the node .deb on a disposable machine and test a sandboxed topic
```

## Conventions

- **Go.** Standard library first. `gofumpt`, `golangci-lint` clean. Errors wrapped and returned,
  never logged-and-swallowed. No package-level mutable state. Contexts passed, not stored.
- **TypeScript.** `strict`, no `any`, `biome check` clean. The hub is a static bundle: nothing in it
  is a secret.
- **Commits.** Imperative subject, _why_ in the body when not obvious. One change per commit.
