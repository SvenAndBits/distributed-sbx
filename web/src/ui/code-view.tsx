import { defaultKeymap, history, historyKeymap } from '@codemirror/commands'
import {
  bracketMatching,
  HighlightStyle,
  indentOnInput,
  indentUnit,
  syntaxHighlighting,
} from '@codemirror/language'
import { search, searchKeymap } from '@codemirror/search'
import { Annotation, Compartment, EditorState, type Extension } from '@codemirror/state'
import { EditorView, highlightSpecialChars, keymap, lineNumbers } from '@codemirror/view'
import { tags } from '@lezer/highlight'
import { type RefObject, useEffect, useLayoutEffect, useMemo, useRef } from 'react'
import { rememberEditor, selectionWithin } from './editor-position.ts'
import { grammarFor } from './highlight.ts'
import { useTheme } from './theme.ts'
import type { ViewPosition } from './view-position.ts'

/**
 * Text in a CodeMirror view: what every file the pane shows as characters is
 * drawn in, highlighted or plain.
 *
 * A thin mount rather than a React wrapper package: CodeMirror owns its own
 * DOM and its own update cycle, and the whole of what React has to do here is
 * create the view, push a new document when the file changes, swap the
 * language in when its chunk lands, and destroy it on unmount. Everything
 * else — the gutter, the scrolling, the selection, the undo history, the
 * search panel — is CodeMirror's, which is the point of using it: the view
 * that shows a file is the one that edits it, with no second engine in the
 * bundle.
 *
 * Editable or not, decided once per mount by the caller: a file small enough
 * to highlight is small enough to edit, and everything else — an image, bytes
 * that are not text, anything past the cap — is read-only, in both of the
 * senses CodeMirror separates. `readOnly` is what the editing commands
 * consult, `editable` is what makes the DOM node uneditable, and a view that
 * had only the first would still take typing and drop it.
 *
 * The content carries a `tabindex`, so the view is reached by a click or by
 * Tab, and from there Ctrl/Cmd+F opens CodeMirror's panel over the file
 * rather than the browser's find bar over the whole page. The view does not
 * take the keyboard when it mounts: clicking a name in the tree leaves the
 * focus on that row, and walking the tree with the arrow keys is worth more
 * than saving a click before a search.
 */
export function CodeView({
  text,
  language,
  editable = false,
  onChange,
  onSave,
  managedSave = false,
  position,
  focusOnMount = false,
  extensions = [],
}: {
  text: string
  language?: string
  /** Whether typing into it changes the file. Read-only when left off. */
  editable?: boolean
  /** The document after a change the operator made. Never fired for a push from `text`. */
  onChange?: (doc: string) => void
  /** Ctrl/Cmd+S inside the view. */
  onSave?: () => void
  /** The caller owns the save chord; omit the view's standalone Mod-s binding. */
  managedSave?: boolean
  position?: ViewPosition
  /** Explicit creation gesture; ordinary file browsing keeps collection focus. */
  focusOnMount?: boolean
  /**
   * What the caller adds to the view — a language it has in hand, a linter, a
   * completion source. Fixed for the life of the mount, like `editable`.
   */
  extensions?: Extension[]
}) {
  const host = useRef<HTMLDivElement>(null)
  const view = useRef<EditorView>(null)
  // Compartments keep language, theme and save ownership live without rebuilding
  // the document, selection or undo history.
  const grammar = useMemo(() => new Compartment(), [])
  const palette = useMemo(() => new Compartment(), [])
  const saveBinding = useMemo(() => new Compartment(), [])
  // The pane is keyed by the file, so this is the file's own text, read once
  // to build the document with. Through a ref rather than as a dependency:
  // the view is built on mount and nowhere else, and a later edit of the same
  // file is the second effect's business.
  const first = useRef(text)
  const dark = useTheme() === 'dark'
  // The two callbacks through a ref, for the same reason the document is: the
  // view is built once, and its extensions have to keep reaching the handlers
  // the latest render passed rather than the ones that existed on mount.
  const handlers = useRef({ onChange, onSave })
  handlers.current = { onChange, onSave }
  // Fixed for the life of the mount, like the document: the pane is keyed by
  // the file, and what a file is shown as does not change under an open view.
  const writable = useRef(editable)
  const remembered = useRef(position)
  const takeFocus = useRef(focusOnMount)
  const added = useRef(extensions)

  useEffect(() => {
    if (host.current === null) return
    const made = new EditorView({
      state: EditorState.create({
        doc: first.current,
        selection: selectionWithin(remembered.current?.selection, first.current.length),
        extensions: [
          ...FIXED,
          writable.current ? editing(handlers) : SEALED,
          saveBinding.of([]),
          grammar.of([]),
          palette.of([]),
          ...(remembered.current === undefined ? [] : [rememberEditor(remembered.current)]),
          ...added.current,
        ],
      }),
      parent: host.current,
    })
    view.current = made
    if (takeFocus.current) made.focus()
    const place = remembered.current
    const remember = () => {
      if (place !== undefined) {
        place.top = made.scrollDOM.scrollTop
        place.left = made.scrollDOM.scrollLeft
      }
    }
    // CodeMirror measures its virtual document before a pixel offset is valid.
    made.requestMeasure({
      read: () => null,
      write: () => {
        made.scrollDOM.scrollTop = place?.top ?? 0
        made.scrollDOM.scrollLeft = place?.left ?? 0
        made.scrollDOM.addEventListener('scroll', remember)
      },
    })

    return () => {
      made.scrollDOM.removeEventListener('scroll', remember)
      made.destroy()
      view.current = null
    }
  }, [grammar, palette, saveBinding])

  useEffect(() => {
    view.current?.dispatch({
      effects: saveBinding.reconfigure(
        writable.current && !managedSave
          ? keymap.of([
              {
                key: 'Mod-s',
                run: () => {
                  handlers.current.onSave?.()
                  // Standalone editors claim save even when there is no work.
                  return true
                },
              },
            ])
          : [],
      ),
    })
  }, [managedSave, saveBinding])

  useLayoutEffect(() => {
    const made = view.current
    // Apply controlled text during the commit, before the browser can accept
    // another keystroke. A passive effect can replace newer input with the
    // previous render's document when React echoes an edit back to this view.
    // The guard is what keeps an edited document from being pushed back over
    // itself: every keystroke comes back down as `text`, and dispatching it
    // would move the cursor to the end of the line on every letter. What does
    // get through is a document the pane replaced — a reload taking the
    // machine's copy over the operator's.
    if (made === null || made.state.doc.toString() === text) return
    made.dispatch({
      changes: { from: 0, to: made.state.doc.length, insert: text },
      annotations: pushed.of(true),
    })
  }, [text])

  useEffect(() => {
    // Which half of CodeMirror's base theme applies. Not what colours the
    // search panel — the palette rules below do that — but what every piece
    // CodeMirror draws for itself reads: `.cm-specialChar` today, and the
    // tooltips and completion popovers editing will bring. Left unset the
    // facet always says light, so a dark hub would get light-theme furniture
    // in the middle of it. Read from the same place the terminal's palette is
    // read from, through a compartment so an operator changing theme
    // reconfigures the open view instead of rebuilding it.
    view.current?.dispatch({ effects: palette.reconfigure(EditorView.darkTheme.of(dark)) })
  }, [dark, palette])

  useEffect(() => {
    const swap = (extension: Extension) => {
      view.current?.dispatch({ effects: grammar.reconfigure(extension) })
    }
    if (language === undefined) {
      swap([])

      return
    }

    let wanted = true
    grammarFor(language).then(
      (loaded) => {
        // The text is already on screen: the file shows plainly the moment
        // the pane has it and the colours arrive when the chunk does.
        if (wanted) swap(loaded)
      },
      // The grammar is a chunk like any other, fetched over the network: a
      // hub that became unreachable after the bytes arrived leaves the file
      // plain rather than blank. Logged, not swallowed, so a failure that is
      // not the network stays visible.
      (error: unknown) => console.error('highlighting failed', error),
    )

    return () => {
      wanted = false
    }
  }, [language, grammar])

  return <div ref={host} className="h-full" />
}

/**
 * Preserve the grammar's distinctions between names, calls, types and literals.
 * CSS pairs keep source and diffs readable in either application theme.
 */
const CODE_HIGHLIGHTING = HighlightStyle.define([
  { tag: tags.comment, color: 'var(--color-code-comment)', fontStyle: 'italic' },
  {
    tag: [tags.keyword, tags.modifier, tags.self, tags.operatorKeyword],
    color: 'var(--color-code-keyword)',
  },
  { tag: [tags.operator, tags.punctuation], color: 'var(--color-ink-2)' },
  {
    tag: [tags.string, tags.special(tags.string), tags.inserted],
    color: 'var(--color-code-string)',
  },
  {
    tag: [tags.number, tags.bool, tags.atom, tags.character, tags.null, tags.unit],
    color: 'var(--color-code-literal)',
  },
  {
    tag: [tags.function(tags.variableName), tags.function(tags.propertyName), tags.macroName],
    color: 'var(--color-code-function)',
  },
  {
    tag: [tags.className, tags.typeName, tags.namespace],
    color: 'var(--color-code-type)',
  },
  {
    tag: [tags.propertyName, tags.attributeName, tags.tagName],
    color: 'var(--color-code-property)',
  },
  { tag: [tags.variableName, tags.labelName], color: 'var(--color-ink)' },
  { tag: tags.heading, color: 'var(--color-code-property)', fontWeight: 'bold' },
  {
    tag: [tags.regexp, tags.escape, tags.special(tags.brace), tags.meta],
    color: 'var(--color-code-special)',
  },
  { tag: [tags.deleted, tags.invalid], color: 'var(--color-bad-ink)' },
  { tag: tags.emphasis, fontStyle: 'italic' },
  { tag: tags.strong, fontWeight: 'bold' },
  { tag: tags.link, textDecoration: 'underline' },
])

/**
 * The editor's own chrome in the app's colours, with an opaque surface shared
 * by the content and sticky gutter. `userSelect` keeps a drag across the
 * text from picking the line numbers up, so a copy carries only the file.
 */
const CODE_THEME = EditorView.theme({
  '&': {
    height: '100%',
    color: 'var(--color-ink-2)',
    backgroundColor: 'var(--color-surface)',
    fontSize: 'var(--text-xs)',
  },
  '&.cm-focused': { outline: 'none' },
  // CodeMirror scrolls its own element, which the hub's overlay scroll area
  // cannot wrap, so the native bar is thinned and its thumb hidden until the
  // pointer is over the editor: the nearest a stylesheet gets to the bar every
  // other list in the hub has. Standard properties only; the gutter stays.
  '.cm-scroller': {
    fontFamily: 'var(--font-code)',
    lineHeight: '1.625',
    scrollbarWidth: 'thin',
    scrollbarColor: 'transparent transparent',
  },
  '&:hover .cm-scroller': {
    scrollbarColor: 'color-mix(in srgb, var(--color-ink-3) 40%, transparent) transparent',
  },
  // The caret and the selection. Both are the browser's own — no
  // `drawSelection` here, so a copy out of a read-only view carries the file
  // and nothing CodeMirror drew — and both would otherwise be the browser's
  // defaults over the app's palette: a black bar in a dark hub, and a blue
  // wash under ink that is nearly white.
  '.cm-content': { paddingBlock: '1rem', caretColor: 'var(--color-accent)' },
  '.cm-cursor, .cm-dropCursor': { borderLeftColor: 'var(--color-accent)' },
  '.cm-selectionBackground, .cm-content ::selection, .cm-line ::selection': {
    backgroundColor: 'color-mix(in srgb, var(--color-accent) 24%, transparent)',
  },
  '.cm-gutters': {
    // The sticky gutter must cover source text moving underneath it.
    backgroundColor: 'var(--color-surface)',
    color: 'var(--color-faint)',
    border: 'none',
    paddingLeft: '0.5rem',
    paddingRight: '0.25rem',
    userSelect: 'none',
  },
  // The search panel. CodeMirror's own field and buttons are drawn for its
  // light theme — a white input, a grey gradient on the buttons — and none of
  // that survives a dark hub, so the palette dresses all three.
  '.cm-panels': {
    backgroundColor: 'var(--color-card)',
    color: 'var(--color-ink)',
    borderColor: 'var(--color-line)',
    fontFamily: 'inherit',
  },
  '.cm-panels.cm-panels-top': { borderBottom: '1px solid var(--color-line)' },
  '.cm-panel.cm-search label': { color: 'var(--color-dim)' },
  '.cm-textfield': {
    backgroundColor: 'var(--color-surface)',
    color: 'var(--color-ink)',
    border: '1px solid var(--color-line-2)',
    borderRadius: '0.25rem',
    padding: '0.1rem 0.35rem',
  },
  '.cm-button': {
    backgroundColor: 'var(--color-wash-2)',
    backgroundImage: 'none',
    color: 'var(--color-ink)',
    border: '1px solid var(--color-line-2)',
    borderRadius: '0.25rem',
  },
  '.cm-panel.cm-search [name=close]': { color: 'var(--color-dim)' },
  '.cm-searchMatch': {
    backgroundColor: 'color-mix(in srgb, var(--color-waiting) 30%, transparent)',
  },
  '.cm-searchMatch.cm-searchMatch-selected': {
    backgroundColor: 'color-mix(in srgb, var(--color-waiting) 60%, transparent)',
  },
  // Completion lists, their info panel and lint messages: CodeMirror's
  // tooltips, dressed like the app's popovers.
  '.cm-tooltip': {
    backgroundColor: 'var(--color-card)',
    color: 'var(--color-ink-2)',
    border: '1px solid var(--color-line)',
    borderRadius: '0.5rem',
    overflow: 'hidden',
  },
  '.cm-tooltip.cm-tooltip-autocomplete > ul': {
    fontFamily: 'var(--font-code)',
    maxHeight: '12rem',
  },
  '.cm-tooltip.cm-tooltip-autocomplete > ul > li': { padding: '0.1rem 0.5rem' },
  '.cm-tooltip.cm-tooltip-autocomplete > ul > li[aria-selected]': {
    backgroundColor: 'color-mix(in srgb, var(--color-accent) 16%, transparent)',
    color: 'var(--color-ink)',
  },
  '.cm-completionDetail': { color: 'var(--color-faint)', fontStyle: 'normal' },
  '.cm-completionMatchedText': { textDecoration: 'none', color: 'var(--color-ink)' },
  '.cm-tooltip.cm-completionInfo': {
    maxWidth: '18rem',
    padding: '0.375rem 0.5rem',
    fontFamily: 'var(--font-sans)',
    lineHeight: '1.5',
  },
  '.cm-diagnostic': { fontFamily: 'var(--font-code)' },
  '.cm-diagnostic-error': { borderLeftColor: 'var(--color-bad)' },
  '.cm-lintRange-error': {
    backgroundImage: 'none',
    textDecoration: 'underline wavy var(--color-bad)',
    textDecorationSkipInk: 'none',
    textUnderlineOffset: '3px',
  },
})

/**
 * Everything about the view that never changes, whichever way it is opened.
 * No wrapping — a logical line is one rendered row, and a long one scrolls
 * sideways, gutter and all, which is how the pane has always drawn a file.
 *
 * Exported because the merge view builds its two halves out of it: the
 * Changes face is the same file drawn twice, and a diff whose panes read
 * differently from the Source face would be a second editor in the app.
 */
export const FIXED: Extension[] = [
  lineNumbers(),
  highlightSpecialChars(),
  syntaxHighlighting(CODE_HIGHLIGHTING),
  search({ top: true }),
  keymap.of([...searchKeymap, ...defaultKeymap]),
  EditorView.contentAttributes.of({ tabindex: '0' }),
  CODE_THEME,
]

/**
 * What marks a document change as the pane's own rather than the operator's,
 * so the change listener below can tell a reload from typing.
 */
const pushed = Annotation.define<boolean>()

/**
 * A view that shows a file and cannot change it. Both halves, deliberately.
 *
 * Exported for the merge view, whose two halves are read-only whatever the
 * Source face is: git here is observe-only, so a diff is never typed into.
 */
export const SEALED: Extension = [EditorState.readOnly.of(true), EditorView.editable.of(false)]

/**
 * A view that edits the file: an undo history, the indentation and bracket
 * matching that make typing into source bearable, a listener that hands the
 * document up on every change the operator made. Save has its own compartment
 * so a caller can hand the chord to the hub's hotkey provider.
 *
 * Tab is deliberately not bound to indentation. It is how the keyboard leaves
 * the editor, and an editor that swallows it is one a keyboard operator is
 * stuck inside; the default keymap's Mod-] and Mod-[ indent without taking
 * it. Two spaces is the indent unit because nothing here knows the file's own
 * convention — the grammar does not carry one — and existing lines are left
 * exactly as they are either way.
 *
 * `docChanged` is true for a push from the pane as well as for typing, so the
 * listener asks: `transaction.docChanged` alone would report a reload back to
 * the pane as if the operator had typed it.
 */
function editing(handlers: RefObject<{ onChange?: (doc: string) => void; onSave?: () => void }>) {
  return [
    history(),
    indentOnInput(),
    indentUnit.of('  '),
    bracketMatching(),
    keymap.of(historyKeymap),
    EditorView.updateListener.of((update) => {
      if (update.docChanged && !update.transactions.every((one) => one.annotation(pushed)))
        handlers.current.onChange?.(update.state.doc.toString())
    }),
  ]
}
