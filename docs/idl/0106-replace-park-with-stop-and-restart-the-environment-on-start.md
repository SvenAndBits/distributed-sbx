# Replace Park with Stop and restart the environment on Start

Status: accepted 2026-11-24

## The Problem

Distributed 8.17.0 has Park, which files a topic with an optional note, captures its sessions and
suspends its sandbox, next to an idle-stopped state, and this edition has neither sessions nor
captures, so the operator wants one stopped state.

## Options Considered

- Keep Park, its note and its separate lane beside the idle-stopped state.
- **Stop files the topic as stopped and suspends its sandbox. Start unfiles it and issues `restart`.
  An idle-stopped topic shows the same stopped state and the same Start.**

## Rationale

The operator chose one stopped state with Stop and Start in place of Park. Start issues `restart`
because `activate` does not boot a VM; a restart boots the sandbox with the current configuration.

## Notes

- `Parked` is renamed `Stopped` in `hubd/store`, `hubd/api`, `protocol/` and the web types.
- The park note is removed; the schema baseline omits `park_note`
  ([IDL 0104](0104-squash-the-hubd-schema-to-one-baseline-migration.md)).
- The sidebar lane reads "stopped", the topic menu reads "Stop topic" and "Start topic", and the
  dashboard shows Start on a stopped topic. `set_topic_status` follows.
- Archive stays a separate filing flag
  ([ADR 0058](../adr/0058-keep-archive-as-a-filing-flag-without-captures.md)).
- A stopped topic offers Start and not Restart: the row menu and hotkey leave Restart out, the
  configuration-drift popover offers Start topic, the SSH-agent notice disables Restart, and hubd
  refuses a soft reset of a topic whose stopped flag is set with 409.
- Destroy & recreate stays available on a stopped topic, the way out of a failed sandbox, and clears
  the stopped flag in the transaction that records the recreate.
- Start while the stop's suspend is still pending records `activate` and only unfiles the topic; the
  sandbox stays stopped until the next Start.
- Unarchive records `activate` and leaves the topic stopped until Start.
- An archived topic follows the same two rules once its suspend has settled: hubd refuses a soft
  reset with 409 and says to unarchive and start the topic, the web offers no Restart on an archived
  row (row menu and hotkey, dashboard, notice action, configuration-drift popover), and Destroy &
  recreate clears the archived flag in the transaction that records the recreate. The Fleet access
  Unarchive clears is cleared by recording the recreate; the Vault and SSH epochs Archive advanced
  stay advanced, as on Unarchive; the recreate ends relay leases.
