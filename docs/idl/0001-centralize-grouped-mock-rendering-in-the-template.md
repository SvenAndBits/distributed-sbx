# Centralize grouped mock rendering in the template

Status: accepted 2026-10-19

## The Problem

A navigation button for every minor mock variation makes a change with many scenarios difficult to
inspect and compare.

## Options Considered

- Keep one top-level navigation item per scenario.
- Make each mock author build a custom grouped page.
- **Have the shared template render one tab per distinct element and titled scenario sections.**

## Rationale

Authors supply an element title and named scene render functions using real application components
and fixture data. The template supplies the element tabs, vertically stacked scenario sections,
shared theme control, and floating left-side contents list. Relevant host and sandbox states belong
under the same element. This provides consistent presentation without repeating viewer code in mock
files.

Use Base UI tabs and the original viewer's button styling. Isolate each scenario's portals,
backdrop, scroll locks and focus trap in its own preview document. Keep preview documents mounted
across tab switches so edits and interaction state survive. Initial preview focus must not take
focus from the viewer or scroll it to another scenario.

Contents controls scroll to existing sections client-side. They do not navigate, change the URL,
remount the toolbar, or reload preview documents. On narrow screens the contents list remains usable
without forcing horizontal page scrolling.

## Notes

`make mock` remains the build entrypoint. Published output includes its local scripts, styles and
fonts. Temporary mock sources remain gitignored and are removed before merge.
