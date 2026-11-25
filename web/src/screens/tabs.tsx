import { ContextMenu } from '@base-ui/react/context-menu'
import { Menu } from '@base-ui/react/menu'
import { Tabs as BaseTabs } from '@base-ui/react/tabs'
import { Fragment, type RefObject, useRef } from 'react'

import type { Terminal } from '../api/protocol.ts'
import { chooseClipboard } from '../ui/clipboard.ts'
import { FileIcon } from '../ui/file-icons/icon.tsx'
import { baseName, relativePath } from '../ui/files.ts'
import type { CommandId } from '../ui/hotkey-bindings.ts'
import { ShortcutHint, ShortcutTooltip, useHotkey } from '../ui/hotkeys.tsx'
import { WebIcon } from '../ui/icons.tsx'
import { KEYS } from '../ui/keys.ts'
import { item, Surface, separator } from '../ui/menu.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
import type { TopicPage } from '../ui/topic-pages.tsx'
import type { Typing } from './terminal-pane.tsx'

/** One open file in the bar. */
export interface OpenFile {
  /** Absolute, on the machine the topic runs on. */
  path: string
  /** Whether it has edits the machine does not have. */
  unsaved: boolean
  preview?: boolean
}

/**
 * The tabs above the pane: the topic's dashboard, then the topic's terminals,
 * then the file browser, then the files opened from the tree, then the web
 * pages.
 *
 * The bar belongs to one topic, and the first tab is always its dashboard, so
 * the bar has a fixed anchor rather than a list whose meaning shifts with its
 * contents. `+` opens another terminal on a ready topic.
 *
 * Closing a terminal's tab ends its shell. That is not a hidden consequence: a
 * terminal has no conversation to come back to, so a tab that closed while its
 * process kept running would be a shell nothing could reach again. The
 * dashboard's own tab has no close button. Closing a file's tab has no
 * consequence for the file: it is on the machine, not in the tab. The one
 * exception is a file typed into and not saved, where what would be lost lives
 * only in this page — that tab asks first, and the dot beside its ✕ is what
 * says so before anybody reaches for it. Closing the file browser's tab has no
 * consequence either, which is why there is only ever one of it per topic: it
 * is a place to look rather than a thing that was opened, and a second one
 * would be the same place twice.
 */
export function Tabs({
  topicName,
  root,
  webPages = [],
  openWeb,
  onOpenWeb,
  onCloseWeb,
  terminals = [],
  /** The terminal on screen, or undefined when another tab is. */
  open,
  /** The open files, in the order they were opened. */
  files = [],
  /** The file on screen, or undefined when another tab is. */
  openFile,
  /** Where the browser is looking, or undefined while it has no tab. */
  browser,
  /** Whether the browser is the tab on screen. */
  browserOpen = false,
  onOpen,
  onOpenFile,
  onKeepFile,
  onOpenBrowser,
  onCloseBrowser,
  onAdd,
  canCreateTerminal = false,
  onClose,
  onCloseFile,
  onSaveFile,
  keys,
  onTrouble,
  selectedTabRef,
}: {
  topicName: string
  /** What a tab's paths are relative to: the topic's directory, the tree's root. */
  root: string
  webPages?: TopicPage[]
  openWeb?: string
  onOpenWeb?: (id: string) => void
  onCloseWeb?: (id: string) => void
  terminals?: Terminal[]
  open?: string
  files?: OpenFile[]
  openFile?: string
  browser?: string
  browserOpen?: boolean
  onOpen: (terminalId: string | undefined) => void
  onOpenFile?: (path: string) => void
  onKeepFile?: (path: string) => void
  onOpenBrowser?: () => void
  onCloseBrowser?: () => void
  onAdd?: () => void
  /** Whether the topic is ready for a terminal; `+` is drawn only then. */
  canCreateTerminal?: boolean
  onClose?: (terminalId: string) => void
  onCloseFile?: (path: string) => void
  /**
   * Saving the file on screen, or nothing when what is on screen cannot be
   * edited. Only the open tab has an editor behind it — the panes for the
   * others are torn down — so only the open tab offers it.
   */
  onSaveFile?: () => void
  /**
   * Typing into the terminal on screen, or nothing while no socket is open.
   * The Keys menu at the end of the bar sends its chords through this, and is
   * disabled rather than gone without it: the bar keeps its shape, and a
   * disabled button is how it says the terminal is not there yet.
   */
  keys?: Typing
  /** Where a refused clipboard is said — silence would read as a copy that worked. */
  onTrouble: (message: string) => void
  selectedTabRef: RefObject<HTMLElement | null>
}) {
  let active = 'topic'
  if (open !== undefined) active = `terminal:${open}`
  if (openFile !== undefined) active = `file:${openFile}`
  if (browserOpen) active = 'browser'
  if (openWeb !== undefined) active = `web:${openWeb}`

  const chrome = useRef<HTMLDivElement>(null)
  const addTerminal = canCreateTerminal ? onAdd : undefined
  const closeSelected =
    active.startsWith('web:') && openWeb !== undefined && onCloseWeb
      ? () => onCloseWeb(openWeb)
      : active === 'browser'
        ? onCloseBrowser
        : active.startsWith('file:') && openFile !== undefined && onCloseFile
          ? () => onCloseFile(openFile)
          : active.startsWith('terminal:') && open !== undefined && onClose
            ? () => onClose(open)
            : undefined
  const preview = files.find((file) => active === `file:${file.path}` && file.preview)
  const keepSelected = preview && onKeepFile ? () => onKeepFile(preview.path) : undefined
  useHotkey('pane.newTerminal', addTerminal, { element: chrome })
  useHotkey('pane.close', closeSelected, { element: chrome })
  useHotkey('file.keepOpen', keepSelected, { element: chrome })

  // A refusal goes to the notice line — a copy that silently did nothing is
  // one the operator pastes the wrong thing after.
  const copy = (text: string) => {
    chooseClipboard()(text).catch((error: unknown) =>
      onTrouble(error instanceof Error ? error.message : 'Could not copy to the clipboard'),
    )
  }

  return (
    <BaseTabs.Root value={active} className="contents">
      {/*
        Tabs wrap as the pane narrows; the terminal resizes to the remaining height.
        Each row leaves room for the outer bottom rule, so one row matches the h-9 startup bar.
      */}
      <div
        ref={chrome}
        className="flex min-h-9 shrink-0 items-start border-b border-line bg-surface"
      >
        <BaseTabs.List
          aria-label="Panes"
          className="flex min-w-0 flex-1 flex-wrap items-stretch gap-px px-1 *:min-h-[calc(--spacing(9)-1px)]"
        >
          <Tab
            value="topic"
            selectedTabRef={selectedTabRef}
            selected={active === 'topic'}
            onSelect={() => onOpen(undefined)}
            icon={<WebIcon />}
          >
            {topicName}
          </Tab>

          {terminals.map((terminal) => (
            <Tab
              key={terminal.id}
              value={`terminal:${terminal.id}`}
              selectedTabRef={selectedTabRef}
              selected={active === `terminal:${terminal.id}`}
              onSelect={() => onOpen(terminal.id)}
              onClose={
                active === `terminal:${terminal.id}` ? closeSelected : () => onClose?.(terminal.id)
              }
              icon={<TerminalGlyph />}
            >
              {/*
                What the shell called itself, and the plain word until it does. A
                bare `sh` sets no title at all, and a tab labelled with an empty
                string is a tab nobody can click on purpose.
              */}
              {terminal.title === '' ? 'shell' : terminal.title}
            </Tab>
          ))}

          {browser === undefined ? null : (
            <Tab
              value="browser"
              selectedTabRef={selectedTabRef}
              selected={active === 'browser'}
              onSelect={() => onOpenBrowser?.()}
              onClose={active === 'browser' ? closeSelected : onCloseBrowser}
              // The directory it is in, like a file tab shows the file's name —
              // the whole path is a hover away, and it is long enough that a bar
              // showing it would have room for nothing else.
              tooltip={browser}
              icon={<FileIcon name={baseName(browser)} dir open />}
              menu={[
                { label: 'Copy relative path', act: () => copy(relativePath(root, browser)) },
                { label: 'Copy absolute path', act: () => copy(browser) },
              ]}
            >
              {baseName(browser)}
            </Tab>
          )}

          {files.map((file) => (
            <Tab
              key={file.path}
              value={`file:${file.path}`}
              selectedTabRef={selectedTabRef}
              selected={active === `file:${file.path}`}
              onSelect={() => onOpenFile?.(file.path)}
              onClose={
                active === `file:${file.path}` ? closeSelected : () => onCloseFile?.(file.path)
              }
              unsaved={file.unsaved}
              preview={file.preview}
              onKeep={() => onKeepFile?.(file.path)}
              // The name alone, like every file manager's tab — the full path is
              // a hover away, for the day two directories hold a `notes.md` each.
              tooltip={file.path}
              icon={<FileIcon name={baseName(file.path)} dir={false} />}
              // The tabs that name a path carry a menu — a file and the browser's
              // directory each have two worth copying, and the file on screen is
              // saved from its own. The dashboard or a shell has nothing a
              // clipboard could hold.
              menu={[
                ...(file.preview
                  ? [
                      {
                        label: 'Keep Open',
                        act: () => onKeepFile?.(file.path),
                        shortcut:
                          active === `file:${file.path}` && onKeepFile
                            ? ('file.keepOpen' as const)
                            : undefined,
                      },
                    ]
                  : []),
                ...(active === `file:${file.path}` && onSaveFile !== undefined
                  ? [{ label: 'Save', act: onSaveFile, shortcut: 'file.save' as const }]
                  : []),
                { label: 'Copy relative path', act: () => copy(relativePath(root, file.path)) },
                { label: 'Copy absolute path', act: () => copy(file.path) },
              ]}
            >
              {baseName(file.path)}
            </Tab>
          ))}

          {webPages.map((page) => (
            <Tab
              key={page.id}
              value={`web:${page.id}`}
              selectedTabRef={selectedTabRef}
              selected={active === `web:${page.id}`}
              onSelect={() => onOpenWeb?.(page.id)}
              onClose={active === `web:${page.id}` ? closeSelected : () => onCloseWeb?.(page.id)}
              icon={<WebIcon />}
            >
              {page.state.title || page.source.title}
            </Tab>
          ))}

          {addTerminal ? (
            <ShortcutTooltip id="pane.newTerminal" label="Open a terminal">
              <button
                type="button"
                className="cursor-pointer self-center rounded border-0 bg-transparent px-2 py-1 text-sm
              text-dim hover:text-ink"
                aria-label="Open a terminal"
                onClick={addTerminal}
              >
                +
              </button>
            </ShortcutTooltip>
          ) : null}
        </BaseTabs.List>

        <Keys send={keys} />
      </div>
    </BaseTabs.Root>
  )
}

/**
 * The chords a keyboard cannot deliver — see `ui/keys.ts` for which and why.
 *
 * Picking one hands the keyboard to the terminal, not back to this button: the
 * chord was the first key of something, and the next one has to land in the
 * same place. Closing any other way — Escape, a press outside — puts the
 * keyboard back on the button, which is what every other menu does.
 */
function Keys({ send }: { send: Typing | undefined }) {
  // Whether the menu is closing because a chord was picked, read once by
  // `finalFocus` below. Reset on open rather than only on close: a menu torn
  // down with the pane skips the close, and a stale true would send the next
  // Escape's focus to a terminal instead of back to the button.
  const picked = useRef(false)

  return (
    <Menu.Root
      modal={false}
      onOpenChange={(open) => {
        if (open) picked.current = false
      }}
    >
      <Menu.Trigger
        disabled={send === undefined}
        render={
          <button
            type="button"
            className="btn mx-2 h-6 self-center px-2 font-mono text-2xs lowercase"
          />
        }
      >
        keys
      </Menu.Trigger>
      <Surface
        width="w-56"
        finalFocus={() => {
          // Picked, and there is still a terminal to hand the keyboard to.
          if (!picked.current || send === undefined) return true

          picked.current = false
          send.focus()

          return false
        }}
      >
        {KEYS.map((group, index) => (
          <Fragment key={group[0]?.chord}>
            {index > 0 ? <Menu.Separator className={separator} /> : null}
            {group.map((key) => (
              <Menu.Item
                key={key.chord}
                className={item}
                onClick={() => {
                  // The socket dropped while the menu was open: there is
                  // nothing to type into, and the keyboard goes back to the
                  // button like any other close.
                  if (send === undefined) return

                  picked.current = true
                  send.type(key.bytes)
                }}
              >
                <span className="min-w-20 font-mono">{key.chord}</span>
                <span className="text-dim">{key.means}</span>
              </Menu.Item>
            ))}
          </Fragment>
        ))}
      </Surface>
    </Menu.Root>
  )
}

/**
 * One tab. The close button is a button inside a button's job, so the tab is a
 * button and the close is a sibling: nesting them is invalid HTML and leaves
 * the inner one unreachable from the keyboard.
 *
 * The menu this replaced was `fixed` at coordinates measured off the tab once,
 * when it opened — so anything that scrolled
 * the bar left the menu behind it, which is why it carried a document scroll
 * listener, a resize listener and an outside-press listener of its own.
 *
 * A `ContextMenu` does not fix that by following the tab: it is anchored to a
 * zero-size rect at the pointer, which tracks nothing. What makes it safe is
 * modality — a context menu is always modal in Base UI, so the page under it is
 * inert and cannot scroll, and there is no scroll to be left behind by.
 * Measured: with one of these open, the tab bar is inert. Turning modality off,
 * or keeping the popup mounted while closed, puts the stale pixel back.
 */
export function Tab({
  value,
  selected,
  onSelect,
  onClose,
  unsaved = false,
  preview = false,
  onKeep,
  tooltip,
  icon,
  menu,
  children,
  selectedTabRef,
}: {
  value: string
  selected: boolean
  onSelect: () => void
  onClose?: () => void
  /** Whether the file behind this tab has edits the machine does not have. */
  unsaved?: boolean
  preview?: boolean
  onKeep?: () => void
  /** What hovering or focusing the tab says in full, when the label is a shortening. */
  tooltip?: string
  /** The small leading picture that says what kind of tab this is. */
  icon: React.ReactNode
  /**
   * The tab's context menu, when it has one. Opened by right-click, and by the
   * Menu key or Shift+F10 on the focused tab — both fire `contextmenu`, which
   * is what makes a menu with no `⋯` of its own still keyboard-reachable.
   */
  menu?: { label: string; act: () => void; shortcut?: CommandId }[]
  children: React.ReactNode
  selectedTabRef: RefObject<HTMLElement | null>
}) {
  const trigger = (
    <ContextMenu.Trigger
      render={
        <BaseTabs.Tab
          ref={selected ? selectedTabRef : undefined}
          value={value}
          onClick={onSelect}
          onDoubleClick={onKeep}
          aria-label={preview ? `${children}, preview` : undefined}
          // Middle click closes what the ✕ closes. Only button 1: a right
          // click fires auxclick too, and claiming it would eat the context
          // menu.
          onAuxClick={(event) => {
            if (event.button === 1) onClose?.()
          }}
          className="flex min-w-0 max-w-56 cursor-pointer items-center gap-1.5 border-0 bg-transparent
            py-1 pr-1 pl-3 text-xs text-dim group-data-[selected]:text-ink hover:text-ink"
        />
      }
    >
      {icon}
      <span className={`min-w-0 truncate ${preview ? 'italic' : ''}`}>{children}</span>
    </ContextMenu.Trigger>
  )

  return (
    // `data-selected` rather than `aria-selected` on the wrapper: this element
    // has no role, and an ARIA attribute on one that cannot carry it is a lie
    // to a screen reader as well as a lint error. The state is announced by the
    // button below, which is the thing that is actually a tab.
    <span
      className="group flex max-w-full items-center border-b-2 border-transparent
        data-[selected]:border-accent data-[selected]:bg-card"
      data-selected={selected || undefined}
    >
      {/*
        A tab with nothing to offer has no context menu of its own, so a
        right-click on it reaches the browser's own — which is what the
        dashboard's tab and a shell tab do.
      */}
      <ContextMenu.Root disabled={menu === undefined}>
        {tooltip === undefined ? trigger : <Tooltip content={tooltip}>{trigger}</Tooltip>}

        {menu === undefined ? null : (
          <Surface width="w-44">
            {menu.map((entry) => (
              <Menu.Item key={entry.label} className={item} onClick={entry.act}>
                <span>{entry.label}</span>
                {entry.shortcut ? <ShortcutHint id={entry.shortcut} /> : null}
              </Menu.Item>
            ))}
          </Surface>
        )}
      </ContextMenu.Root>

      {/*
        The dot that says the file has been typed into and not saved. Beside
        the ✕ rather than in the label, because the label is the file's name
        and a marker inside it would change what the tab is called every time
        somebody types a letter. Named for a screen reader, which cannot see a
        bullet — and named after the file, so a bar with three dirty files has
        three distinguishable ones.
      */}
      {unsaved ? (
        <span
          role="img"
          aria-label={`Unsaved changes in ${typeof children === 'string' ? children : 'the file'}`}
          className="mr-0.5 text-2xs leading-none text-accent"
        >
          ●
        </span>
      ) : null}

      {onClose ? (
        <Tooltip
          content={
            selected ? (
              <span className="flex items-center gap-2">
                Close pane
                <ShortcutHint id="pane.close" />
              </span>
            ) : (
              'Close pane'
            )
          }
        >
          <button
            type="button"
            // Named for what it closes, so that a page with three shells on it has
            // three distinguishable buttons rather than three called "Close".
            aria-label={`Close ${typeof children === 'string' ? children : 'terminal'}`}
            onClick={onClose}
            className="mr-1.5 cursor-pointer rounded border-0 bg-transparent px-1 text-2xs text-fainter
            hover:text-bad-ink"
          >
            ×
          </button>
        </Tooltip>
      ) : (
        <span className="pr-3" />
      )}
    </span>
  )
}

/** The plain prompt-and-underscore that says "this tab is a shell". */
function TerminalGlyph() {
  return (
    <svg viewBox="0 0 16 16" aria-hidden="true" className="size-3.5 shrink-0">
      <g stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round">
        <path d="M3 5l4 3-4 3" fill="none" />
        <path d="M9 11.5h4" />
      </g>
    </svg>
  )
}
