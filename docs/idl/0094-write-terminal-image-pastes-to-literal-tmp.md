# Write terminal image pastes to literal `/tmp`

Status: accepted 2026-11-21

## The Problem

The hub needs a file path to paste into an agent TUI, but writing the clipboard image in the
session's working directory leaves an untracked file in the operator's checkout.

## Options Considered

- Write beside the project files. The TUI can open the image, but every paste changes the checkout.
- Use session `TMPDIR`. On a host the node would own the image's lifetime, including immediate
  cleanup on topic deletion and early eviction under disk pressure.
- **Create a private, unique image under literal `/tmp` in the TUI's filesystem and leave completed
  files to the host or guest's normal temporary-file policy.**

## Rationale

The operator wants clipboard copies outside the checkout, with an ordinary `/tmp` lifetime even
after the session ends. A host TUI uses `/tmp` as seen by the node and its child process; a sandbox
TUI uses `/tmp` inside its topic VM. The destination does not depend on a working-directory report.
The file must be readable by the harness account without exposing it to other local users.

## Notes

The hub inserts the quoted absolute pathname only after the write succeeds and only into the same
live terminal attachment that received the paste gesture. It does not submit the prompt or own a
durable attachment. This policy is specific to clipboard copies; general session scratch follows ADR
0051 ("Shorten new host session temp directory names", deleted).
