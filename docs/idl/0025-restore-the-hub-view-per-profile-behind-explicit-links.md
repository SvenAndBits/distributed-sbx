# Restore the hub view per profile behind explicit links

Status: accepted 2026-10-05

## The Problem

Every load of the hub, at app start, reload or profile switch, opened the default screen and lost
the selected topic, session, pane tab, file tabs and scroll position.

## Options Considered

- Keep the selection in the URL only, so a reload restores what the address names.
- Store the view on hubd with the operator's account.
- **Remember the view in the browser's local storage per hub profile and restore it on every load,
  unless the address bar carries an explicit link.**

## Rationale

The URL names a screen, not a pane tab or scroll offset, and the desktop app does not keep an
address across restarts. The view is a property of the window, not of the account, so it belongs
with the profile and not on hubd. An address is an instruction, such as a link into a session, so it
wins over memory; a remembered screen that has an address of its own gets it back.

## Notes

Each field is remembered and forgotten on its own; a field that cannot be read is dropped without
touching the others. Local storage can be empty or unavailable, and the hub renders the default view
then.
