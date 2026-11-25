# Make tooltips pass through and exempt obvious glyphs

Status: accepted 2026-11-15

## The Problem

Hub tooltips can cover neighbouring controls and remain open under the pointer, while some icon-only
controls show redundant tooltips that repeat an obvious glyph's accessible name.

## Options Considered

For pointer behaviour:

- **Make all hub tooltips ignore pointer events and disable hoverable popups.**
- Place row tooltips sideways.
- Combine pass-through tooltips with sideways placement.

For icon-only controls without tooltips:

- Exempt only `⋯` more actions.
- **Use a fixed list: `⋯` more actions, `×` remove/cancel, `−`/`+` number steppers and `←`/`→`
  back/forward.**
- Let each author decide which glyphs are obvious.

For tooltips on exempt glyphs that contain a hotkey or another fact beyond the accessible name:

- Remove them along with tooltips that repeat the name.
- **Keep them.**

For opting out:

- **Use `IconButton tooltip={null}` and enforce the glyph list through review.**
- Use `tooltip={null}` and a source test that enforces the glyph list.

## Rationale

Pass-through tooltips cannot intercept clicks on neighbouring controls. Disabling hoverable popups
also closes a tooltip when the pointer leaves its trigger instead of keeping it over the next row.
No hub tooltip contains a link or button, so the popup needs no pointer interaction. Sideways
placement addresses only some overlaps; the shared behaviour fixes the obstruction hub-wide without
changing placement or the zero-delay setting.

A fixed glyph list removes repetitive labels without making tooltip availability depend on an
author's judgement. The meanings above are familiar in their control context; `+` for other add
actions and other glyphs still need their tooltips. Hotkeys and other additional facts remain useful
even when the glyph already conveys the action.

An explicit null keeps the default tooltip for existing and new callers while letting the listed
controls retain only their accessible name. Review enforces the contextual glyph rule without a
source test that would need to interpret component markup.

## Notes

- Every exempt control retains its `aria-label`; removing a tooltip does not remove its accessible
  name.
- The rule applies to the shared hub for both host and sandbox topics.
- [IDL 0058](0058-show-a-snapshot-of-a-native-page-under-overlays.md) is unchanged: remaining
  tooltips still participate in native-page overlay handling. Fewer redundant tooltips mean fewer
  native-page snapshot transitions.
