# List only tools that are not blocked

Status: accepted 2026-10-19

## The Problem

Which tools `tools/list` offers when access levels differ and can change during a session.

## Options Considered

- **List Allow and Needs-approval tools, omit Blocked ones; the access check at call time is
  authoritative.**
- List every tool and refuse Blocked ones at call time.

## Rationale

Follows the glue's existing rule for the artifact tool: a tool the model can see but may not use is
worse than one that is not there. Needs-approval tools say so in their description. A tool blocked
after the session listed it is refused at call time with a readable error.

## Notes

Harnesses list tools once at start; `notifications/tools/list_changed` is not used. A tool unblocked
during a session appears in new or resumed sessions only.
