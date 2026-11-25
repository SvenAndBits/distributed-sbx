# Change files

- `make change` asks type and summary, writes a heading and a placeholder. Non-interactive:
  `TYPE=housekeeping SUMMARY="..." make change` (environment, not `make` argument).
- Replace the placeholder with a description of the changed behavior for operators. CI rejects
  unfinished placeholders. A single line without a heading is enough for a small change.
- Types: `major` (break), `minor` (feature), `patch` (fix), `upgrading` (operator acts by hand; own
  section, patch), `housekeeping` (nothing observable outside the repo; own section, last, patch).
  `housekeeping` still needs a description. Tests, docs and CI are `housekeeping`; a product fix
  never is.
- Every `.md` directly in `.changeset/` is a change file: front matter, recognised type and keys
  only, no subdirectories. CI checks on the PR.
- Version fields (`web/`, `app/` `package.json`, the plugin's `plugin.json`) change only in the
  release PR. Never add `go.mod` to `versioned_files`. `docs/releasing.md`.

## Wording

- Heading: short, sentence case. `Terminal keys menu`.
- State what changed, then relevant scope or limits, then required action. Use the actual component,
  control, protocol or operation names.
- One or two sentences, 20–60 words; one for a small fix or housekeeping. Bullets for independent
  changes. More room for upgrade steps.
- For fixes, describe the incorrect behavior and its correction. Put investigation history in the
  PR, decision rationale and evaluations in ADRs/IDLs, and current implementation details in
  `ARCHITECTURE.md`.
- No metaphors, personification, rhetorical contrasts or commentary, no "nothing an operator sees
  changes", no "no migration needed".
- Preserve details affecting use: supported placements and platforms, defaults, data loss, security
  restrictions and required configuration. Do not omit required upgrade steps for brevity.
- Manual steps go in `upgrading`. An installed-machine change records the doctor decision
  ([migrations.md](migrations.md)).
- Upgrade and migration notes belong in the change file, test evidence in the PR body. Except for
  ADRs and IDLs, `docs/`, `ARCHITECTURE.md` and READMEs describe only the current state.

## Examples

Feature:

**Terminal keys menu**

Added a Keys menu for sending terminal key combinations, including Ctrl+C, Ctrl+D, and Esc.
Selecting a key sends it to the attached terminal and restores terminal focus. The menu is disabled
when no terminal is attached.

Fix:

**Adjacent file tab selection**

Closing the active file tab selects the tab to its left, or its right neighbor when there is no tab
to its left. Closing the last file tab returns to the topic terminal.

Housekeeping:

Scope topic-name test assertions to the test's node to prevent duplicate-name selector failures.
