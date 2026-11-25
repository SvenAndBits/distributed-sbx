# Capture terminal focus at selection

Status: accepted 2026-10-19

## The Problem

A terminal restored after an overview response can steal chrome focus because mount-time focus does
not identify the control that requested the terminal.

## Options Considered

- Sample focus at terminal mount: a delayed mount can mistake an unrelated control for its opener.
- Never autofocus terminals: explicit session and terminal-tab selection would no longer place
  typing in the terminal.
- **Capture the initiating control when selecting a session, terminal tab or Topics screen.**
  Opening a shell captures it before the request; completion of pending selection preserves it.

## Rationale

The hub knows why a terminal is selected; the renderer only knows when it mounts. Passing that
control to the renderer preserves explicit selection without granting focus during restoration.
Initialization still yields to a different focused control and to open menus or dialogs. Focus on
the document body remains available to the terminal, including when an opener was removed.

## Notes

View restoration, session-address resolution and automatic fallbacks supply no initiating control.
Selection callers pass their focus origin explicitly; pending creation retains its original origin
only while the same selection is still wanted. A terminal mount consumes the origin so a later
automatic remount cannot reuse an earlier control's permission. New selection paths that request
terminal focus must capture their control before asynchronous work, rather than inferring intent
from callback scheduling. The contract is shared by host and sandbox terminals.
