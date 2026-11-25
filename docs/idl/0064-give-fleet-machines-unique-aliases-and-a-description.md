# Give Fleet machines unique aliases and a description

Status: accepted 2026-11-04

## The Problem

A Fleet machine has one unique name, but an agent may know the same machine by a hostname, a project
nickname or a role, and cannot match it to the Fleet listing.

## Options Considered

- A single description field holding alternative names in prose.
- Key/value tags plus a description.
- **A list of free-form aliases plus a one-line description. An alias is unique across every Fleet
  machine's name and aliases, compared case-insensitively.**
- Aliases without uniqueness.

## Rationale

Aliases exist for matching: an agent reads the listing and looks for a name it already holds.
Free-form aliases cover hostnames, nicknames and roles without a tag vocabulary, and prose would
have to be parsed. Uniqueness across names and aliases makes every match resolve to one machine, so
an agent never has to disambiguate. The description carries what the machine is for, which no list
of names conveys.

Only Fleet machines gain these fields. Nodes already have a hub-side display name and are not what
agents reach over SSH.

## Notes

Machine names keep today's exact-match uniqueness; existing rows that differ only in case stay
valid. Every comparison that involves an alias is case-insensitive: alias against any machine's
name, alias against any other alias, and alias against the machine's own name.

`distributed-fleet list` prints aliases and description and its JSON entries carry them together
with the machine id. The SSH target stays `fleet-<id>` and the generated SSH configuration does not
change: aliases are not SSH host names, so they need not be valid host names and do not collide with
other configuration. Limits on alias length, alias count and description length are named in the
validation messages. The operator edits both fields in the Fleet machine editor; agents edit them
through [IDL 0065](0065-let-agents-label-fleet-machines-through-a-label-only-tool.md).
