# Hub UI guidelines

## Rules

- Compose screens from the shared components below. Identify the closest existing screen before
  designing a change and use it as the starting point.
- Justify new components, colours, type sizes or spacing tokens in the PR. Add a component only when
  a second caller needs it.
- Interaction primitives (input, field, number field, menu, dialog, alert dialog, popover, select,
  combobox, switch, toggle, radio, collapsible, tooltip, tabs, scroll area) come from Base UI,
  composed shadcn-style. Never hand-roll one.
- Never open a dialog over another dialog. A confirmation or follow-up question raised from inside a
  dialog is an `Anchored` popover on the control that asked, with the facts and the Cancel and
  confirm buttons. A step that needs more room is a `Modal` rendered inside the dialog: it becomes a
  page that replaces the dialog's content, with a back button, until it closes.
- Every popup's `Popup` (menu, select, combobox, popover) renders `<HeldInDialog />` first, so a
  press outside it inside a dialog closes the popup alone. `menu.tsx` `Surface`, `select.tsx`,
  `Anchored` and `Details` already do.
- Apply Tailwind classes to elements using the tokens in `web/src/globals.css`. Put repeated styles
  in `@layer components`.
- A new icon is a Lucide drawing in `web/src/ui/icons.tsx`.
- Every icon-only control has a tooltip, except `⋯` more actions, `×` remove/cancel, the `−`/`+`
  number stepper and `←`/`→` back/forward. These keep only their `aria-label` unless the tooltip
  shows more than the name (a hotkey or another fact). All hub tooltips open with zero delay, set on
  the root `Tooltip.Provider` in `web/src/main.tsx`.
- Light and dark are one declaration: every colour token is `light-dark()`, except `term`, which
  comes from `protocol/terminal-palette.json` at build time. A new colour is added to `@theme` with
  both values, never written in a class.
- Do not add explanatory screen text. Use headings for section names, placeholders for field names,
  and `aria-label`s or tooltips for accessible descriptions. Put explanations in `docs/`.
- Text controls use `Input` or `NumberInput`. The only native text-control exceptions are
  RenameHere, file creation's name and the read-only page address. The source guard identifies those
  individual controls, not whole files.

## Mock

- A visual change starts with a mock the operator inspects before code is written.
- `web/mock/<element>.mock.tsx` exports a stable `id`, `title`, and `scenes: { id, name, render
  }[]`. One file is one distinct element (for example, New topic dialog), not one state. Each scene
  renders the affected part of the screen with the real components and fixture data, in one state.
  Show every state the change has: empty, pending, error, disabled, expanded.
- `make mock` builds `web/mock-dist/`, a standalone preview: `index.html` and every file under
  `assets/`. The template owns element tabs, titled scenario sections, a floating contents list with
  in-page scenario controls, and a shared theme toggle. Scenario controls scroll directly without
  URL navigation. It isolates each scene in a preview document and keeps previews mounted across tab
  switches. Mock files supply only fixture data and scene content; do not build navigation or
  preview wrappers in them.
- Element and local scene IDs are lowercase kebab-case, at most 64 bytes each. Their combined ID,
  for example `new-topic/project-empty`, remains stable across label changes and reordering. Give
  computed variants explicit IDs, such as `project-empty` and `adhoc-empty` in a map. Do not derive
  IDs from display labels or array positions.
- The mock files are gitignored, and still linted and typechecked: a mock left in the worktree must
  pass biome and tsc. Delete temporary mock sources before merge. The mock is for the operator's
  inspection. PR screenshots and videos must capture the actual running product; uploading mock
  captures to a PR is forbidden ([pull-requests.md](pull-requests.md)).

## Components, `web/src/ui/`

| Piece                                                  | Use it for                                                                                                                                     | See                                                                                  |
| ------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| `kit.tsx` `Modal`                                      | Any dialog. `insists` blocks outside-press, `sealed` blocks everything, `wide`.                                                                | `close-terminal.tsx`, `new-topic.tsx`                                                |
| `kit.tsx` `Anchored`                                   | A question or facts raised inside a dialog, anchored to its control, above it.                                                                 | `topic-vault.tsx`                                                                    |
| `kit.tsx` `OptionList`                                 | A choice with facts beside each option: dot, glyph or icon, note, wrong, pinned.                                                               | `new-topic.tsx`, `approval-review.tsx`                                               |
| `kit.tsx` `Details`                                    | Additional facts in a popover. Do not put explanatory paragraphs under controls.                                                               | `topic-vault.tsx`                                                                    |
| `kit.tsx` `Input`                                      | A text control; `multiline` for auto-growing textareas, `icon` for search bars. A standalone control uses its placeholder and accessible name. | [IDL 0057](../docs/idl/0057-build-text-controls-on-base-ui-field-and-input.md)       |
| `kit.tsx` `NumberInput`                                | A number control on Base UI NumberField, with bounded decrement/increment controls.                                                            | `fleet-screen.tsx`, `storage-controls.tsx`                                           |
| `kit.tsx` `Field`                                      | A labelled Input with `control`; omit `control` for grouped choices or read-only facts without a label association.                            | [IDL 0057](../docs/idl/0057-build-text-controls-on-base-ui-field-and-input.md)       |
| `kit.tsx` `Switch`                                     | On/off with label and note. A checkbox only to pick several items.                                                                             | `open-port.tsx`, `topic-storage.tsx`                                                 |
| `kit.tsx` `IconButton`                                 | A small square button in a row's corner, with a tooltip as its name, or `tooltip={null}` for an exempt glyph.                                  | `files-tab.tsx`                                                                      |
| `menu.tsx` `Surface` + `item`, `gravely`, `group`, ... | Any menu: class strings for items, one popup surface.                                                                                          | `fleet-screen.tsx`                                                                   |
| `select.tsx` `Select`                                  | A choice from a short list of named options without additional facts.                                                                          | `ssh-settings.tsx`                                                                   |
| `settings-row.tsx` `Card`, `Row`, `Saving`             | Settings lists: a fact line, a note, a dot, actions on the right, `sub` rows.                                                                  | `settings-screen.tsx`                                                                |
| `card.tsx` `Card`                                      | A topic dashboard card: heading, one control slot, body.                                                                                       | `topic-dashboard.tsx`                                                                |
| `notice.tsx` `Notice`                                  | An inline message with a severity, dismissable, announced.                                                                                     | `nodes-screen.tsx`                                                                   |
| `tooltip.tsx` `Tooltip`                                | Hover text. The only place for it.                                                                                                             | [IDL 0084](../docs/idl/0084-make-tooltips-pass-through-and-exempt-obvious-glyphs.md) |
| `scroll-area.tsx` `Scrolled`                           | A new scrolling region, except terminal and editor.                                                                                            | `nodes-screen.tsx`                                                                   |
| `skeleton.tsx` `Skeleton`                              | Loading placeholder matching the expected content layout.                                                                                      | `topic-dashboard.tsx`                                                                |
| `resize.tsx` `Columns`, `Column`, `Middle`             | Resizable side-by-side panes.                                                                                                                  | `hub-screen.tsx`                                                                     |
| `stored-icon.tsx`, `port-badge.tsx`                    | Uploaded icons and port badges.                                                                                                                |                                                                                      |
| `code-view.tsx` `CodeView`                             | Read-only or editable code, CodeMirror.                                                                                                        | `file-pane.tsx`                                                                      |
| `merge-view.tsx` `MergeView`                           | Read-only side-by-side diffs.                                                                                                                  | `file-pane.tsx`                                                                      |
| `rename-here.tsx` `RenameHere`                         | Rename in place.                                                                                                                               | `sidebar.tsx`                                                                        |

## Classes, `globals.css` `@layer components`

- `.btn` is the default button. Use `.btn-primary` for the main action, at most one per screen,
  `.btn-danger` for destructive actions, and `.btn-quiet` for inline text actions.
- `.field` is applied by `Field` only. Use `Input` for a standalone text control.
- `.dot` is grey with no attribute. `data-state="healthy"` marks a healthy sandbox,
  `data-state="waiting"` a topic with a pending approval; `data-connected="true"` also runs.
  `data-choice` (an option): `running`, `waiting`, `bad`.

## Tokens, `globals.css` `@theme`

- Surfaces, back to front: `paper`, `surface`, `card`. The terminal is `term`, darker than all.
- Ink, strong to weak: `ink`, `ink-2`, `ink-3`, `dim`, `faint`, `fainter`.
- Lines: `line`, `line-2`. Hover washes: `wash`, `wash-2`, `wash-faint`. Dialog scrim: `scrim`.
- Action: `accent`, `accent-deep`, `accent-edge`, `on-accent`, `link`.
- State: `running`, `waiting`/`waiting-ink`, `done`, `idle`, `bad`/`bad-wash`/`bad-ink`/`bad-edge`/
  `bad-fill`/`on-bad`.
- Categories: `category-{blue,violet,rose,sand,teal,slate,yellow,red,green}` and their `-wash`.
- Code: `code-comment`, `code-keyword`, `code-function`, `code-type`, `code-property`,
  `code-string`, `code-literal`, `code-special`.
- Type: `font-sans` Public Sans, `font-mono` JetBrains Mono, `font-code` Mononoki Nerd Font (files),
  terminal CaskaydiaMono NF. Sizes `2xs` to `xl`; `base` is 13px. Breakpoint `xs` 32rem.
