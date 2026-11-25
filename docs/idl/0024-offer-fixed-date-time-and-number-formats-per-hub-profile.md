# Offer fixed date, time and number formats per hub profile

Status: accepted 2026-10-11

## The Problem

The operator reads the hub in English but wants their own date, time and number conventions on every
screen.

## Options Considered

- A region or locale picker that drives `Intl` formatting for everything.
- A hub-stored preference applied to every browser and profile.
- **Fixed option lists per setting, stored in the browser's local storage per hub profile, with the
  language staying English.**

## Rationale

A locale picker changes month names, digits and calendars along with the separators; the operator
wanted only the conventions. Fixed lists (date order, 12- or 24-hour clock, number separators, each
with a System option) are what a reader can compare at a glance. Local storage keeps the choice with
the desktop profile, one origin per profile, and off the hub, where it is no one else's concern.

Table date columns keep their fixed shape with English short month names so rows line up; only the
12- or 24-hour choice applies to them.

## Notes

Every date, time and number display goes through the one formatting module in `web/src`; a new
display must not format on its own. `docs/formats.md` is the operator's page.
