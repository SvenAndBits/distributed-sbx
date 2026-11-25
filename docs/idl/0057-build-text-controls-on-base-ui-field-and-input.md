# Build text controls on Base UI Field and Input

Status: accepted 2026-10-30

## The Problem

The hub has no single way to style a text control. `.field` in `web/src/globals.css` styles the
label wrapper, and the control look exists only through the descendant rule `.field input`. Screens
copy the control recipe by hand with drift, put `field` on the input itself and render it unstyled,
and wire `aria-describedby` and `aria-invalid` manually. Textareas and the ideas editor keep their
own copies of the same recipe.

## Options Considered

- Add an `.input` class for the control and keep `Field` hand-rolled in `web/src/ui/kit.tsx`.
- Wrap each labelless input in a `.field` wrapper and reword the documentation.
- **Rebuild `Field` on Base UI `Field.Root`, `Field.Label`, `Field.Description` and `Field.Error`,
  add an `Input` in `kit.tsx` that renders Base UI `Field.Control`, and make these the only way to
  write a text control, textarea or number field.**

For textarea growth, CSS `field-sizing: content` was chosen over JavaScript measurement to avoid
layout-measurement code. For numbers, Base UI NumberField was chosen over a plain numeric Input to
use the library's number-editing interaction primitive.

## Rationale

The hub already takes its interaction primitives from Base UI, and `.agents/ui.md` requires
hand-rolled primitives to be replaced. Base UI's field parts wire the label, description and error
to the control, which callers wire by hand today. Standalone controls keep explicit associations to
screen-level validation errors. A single component with one style removes the class string that
invited the misuse, and a source-scan test can enforce it, which a class convention cannot.

One size for every control: the former `.field input` recipe. Textareas render through the same
component with `field-sizing: content`, a caller-supplied minimum height and a shared maximum, so
they grow with their content and scroll past the cap. Base UI ships no textarea on purpose and
recommends `Field.Control` with a textarea render. Number inputs use Base UI `NumberField`. Inline
editors and the read-only page address keep their own look and are individually identified as
exceptions in the guard test; other controls in those files still use the shared component.

Field also wraps existing grouped choices and read-only facts. Its explicit `control` mode uses Base
UI Field parts for Input and NumberInput. Without that prop it retains the non-associating layout
and hidden heading, outside Base UI Field context, so group members keep their own names and state.
This also preserves raw-input callers until their migration enables control mode. This consolidation
requires migrating the callers and maintaining narrow guard exceptions; it replaces local styling
freedom with one consistent control style.

## Notes

`field-sizing: content` ships in Chrome 123, Firefox 152 and Safari 26.2. The desktop app runs on
Chromium; the hub also runs in browsers. Unsupported browsers, including Firefox ESR 115, retain the
minimum textarea height and manual vertical resizing, without automatic growth.
