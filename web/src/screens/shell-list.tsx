import { Switch } from '@base-ui/react/switch'
import { useEffect, useId, useRef, useState } from 'react'
import { GridList, GridListItem, useDragAndDrop } from 'react-aria-components'

import type { ShellEntry, ShellKind, ShellList } from '../api/protocol.ts'
import { DragHandle } from '../ui/drag-handle.tsx'
import { Field, Input } from '../ui/kit.tsx'
import { Saving } from '../ui/settings-row.tsx'

/** What each kind is called on the row: the program's own name. */
export const shellNames: Record<ShellKind, string> = {
  bash: 'bash',
  zsh: 'zsh',
  fish: 'fish',
  nu: 'nu',
  sh: 'sh',
  custom: 'Custom',
}

/**
 * The hub's terminal shell list: the order a terminal tries shells in, inside
 * the topic's guest.
 *
 * One sortable list. Every row but the last is dragged by its handle — a
 * pointer drags the row, the keyboard takes the handle: Enter lifts, the
 * arrows move, Enter drops, Escape cancels — and switched on or off in place.
 * `sh` is the last row and moves nowhere: it is the floor every machine and
 * every guest image carries, so the list can never end without a shell, and
 * the hub refuses a list that says otherwise.
 *
 * The custom entry is one row like the others, with its paths and arguments
 * beneath it while it is on: several paths because the same list serves every
 * node and every image, and one argument list because the program is one.
 *
 * Every change is saved as it is made — a drop, a switch, a custom field left
 * with something new in it. The editor shows its own state: what the hub
 * answers is kept as the last confirmed list, which is where a refused write
 * puts the screen back to, along with any change queued behind it, since that
 * change was made on top of the one just refused. One write is in flight at a
 * time: a change made during one is written once it lands, with whatever the
 * list says by then, so two quick drags cost two writes and five cost two as
 * well. A write that lands after the editor is gone has nothing to show and
 * shows nothing.
 */
export function ShellListEditor({
  shells,
  onSave,
  onFailure,
}: {
  shells: ShellList
  /** Writes the list and answers with what the hub now holds. */
  onSave: (shells: ShellList) => Promise<ShellList>
  onFailure: (message: string) => void
}) {
  const [entries, setEntries] = useState<ShellEntry[]>(() => sortable(shells))
  const custom = entries.find((entry) => entry.kind === 'custom')
  const [paths, setPaths] = useState(custom?.paths?.join('\n') ?? '')
  const [args, setArgs] = useState(custom?.args?.join('\n') ?? '')
  const [saving, setSaving] = useState(false)
  // The write queue: what the hub last confirmed, whether a write is out, and
  // the list to write next if a change arrived while one was.
  const queue = useRef({
    confirmed: shells,
    inFlight: false,
    pending: undefined as ShellList | undefined,
    live: true,
  })
  useEffect(
    () => () => {
      queue.current.live = false
    },
    [],
  )
  // What the list says right now. Handlers read it from here rather than from
  // their closures: React Aria keeps a row's rendered element while its item
  // is unchanged, so a row that was not touched by the last change still holds
  // the handler from the render before it.
  const latest = useRef({ entries, paths, args })
  latest.current = { entries, paths, args }

  const show = (list: ShellList) => {
    setEntries(sortable(list))
    const entry = list.entries.find((item) => item.kind === 'custom')
    setPaths(entry?.paths?.join('\n') ?? '')
    setArgs(entry?.args?.join('\n') ?? '')
  }
  const write = (list: ShellList) => {
    const state = queue.current
    if (state.inFlight) {
      state.pending = list
      return
    }
    state.inFlight = true
    setSaving(true)
    void onSave(list).then(
      (saved) => {
        if (!state.live) return
        state.confirmed = saved
        settle()
      },
      (error: Error) => {
        if (!state.live) return
        onFailure(error.message)
        state.pending = undefined
        show(state.confirmed)
        settle()
      },
    )
  }
  const settle = () => {
    const state = queue.current
    state.inFlight = false
    const next = state.pending
    state.pending = undefined
    if (next === undefined) setSaving(false)
    else write(next)
  }
  /** The list as it stands, with the given parts replaced, and sh pinned last. */
  const listWith = (next: { entries?: ShellEntry[] } = {}): ShellList => ({
    entries: [
      ...(next.entries ?? latest.current.entries).map((entry) =>
        entry.kind === 'custom'
          ? {
              kind: entry.kind,
              enabled: entry.enabled,
              paths: lines(latest.current.paths),
              args: lines(latest.current.args),
            }
          : { kind: entry.kind, enabled: entry.enabled },
      ),
      { kind: 'sh', enabled: true },
    ],
  })

  const { dragAndDropHooks } = useDragAndDrop({
    getItems: (keys) => [...keys].map((key) => ({ 'text/plain': String(key) })),
    // Within the list only: a shell dropped anywhere else is a shell that
    // stays where it was.
    onReorder: (event) => {
      const current = latest.current.entries
      const moving = current.filter((entry) => event.keys.has(entry.kind))
      const rest = current.filter((entry) => !event.keys.has(entry.kind))
      const at = rest.findIndex((entry) => entry.kind === event.target.key)
      if (at < 0) return
      const index = event.target.dropPosition === 'before' ? at : at + 1
      const reordered = [...rest.slice(0, index), ...moving, ...rest.slice(index)]
      setEntries(reordered)
      write(listWith({ entries: reordered }))
    },
  })

  // Leaving a custom field writes only when its lines differ from what was
  // last written: tabbing from Paths to Arguments is not a change.
  const leaveCustomField = () => {
    const next = listWith()
    const last = queue.current.pending ?? queue.current.confirmed
    if (JSON.stringify(next) !== JSON.stringify(last)) write(next)
  }

  const toggle = (kind: ShellKind, enabled: boolean) => {
    const toggled = latest.current.entries.map((entry) =>
      entry.kind === kind ? { ...entry, enabled } : entry,
    )
    setEntries(toggled)
    write(listWith({ entries: toggled }))
  }

  return (
    <div className="grid gap-3">
      <GridList
        aria-label="Terminal shells, in the order they are tried"
        items={entries}
        dragAndDropHooks={dragAndDropHooks}
        className="grid gap-1.5"
      >
        {(entry) => (
          <GridListItem
            id={entry.kind}
            data-shell={entry.kind}
            textValue={shellNames[entry.kind]}
            /* The whole row is what a pointer drags — React Aria puts the drag
               on the row and leaves the handle to the keyboard — so the row
               is what wears the cursor. */
            className={`grid cursor-grab gap-2.5 rounded-lg border border-line-2 bg-card px-3 py-2
              outline-none active:cursor-grabbing data-[dragging]:opacity-50
              data-[drop-target]:border-accent data-[focus-visible]:ring-1
              data-[focus-visible]:ring-accent`}
          >
            <div className="flex h-5 items-center gap-3">
              <DragHandle shown />
              <ShellSwitch
                name={shellNames[entry.kind]}
                checked={entry.enabled}
                onChange={(enabled) => toggle(entry.kind, enabled)}
              />
              <span className={`text-sm ${entry.enabled ? 'text-ink' : 'text-dim'}`}>
                {shellNames[entry.kind]}
              </span>
              {entry.kind === 'custom' ? null : (
                <span className={`font-mono text-xs ${entry.enabled ? 'text-dim' : 'text-faint'}`}>
                  -l
                </span>
              )}
            </div>
            {entry.kind === 'custom' && entry.enabled ? (
              <div className="grid cursor-auto gap-3 pl-7 sm:grid-cols-2">
                <Lines
                  label="Paths"
                  ariaLabel="Custom shell paths, one per line"
                  value={paths}
                  placeholder={'/opt/homebrew/bin/nu\n/usr/bin/nu'}
                  onChange={setPaths}
                  onLeave={leaveCustomField}
                />
                <Lines
                  label="Arguments"
                  ariaLabel="Custom shell arguments, one per line"
                  value={args}
                  placeholder={'--login'}
                  onChange={setArgs}
                  onLeave={leaveCustomField}
                />
              </div>
            ) : null}
          </GridListItem>
        )}
      </GridList>
      <div
        data-shell="sh"
        className="flex h-9 items-center gap-3 rounded-lg border border-line bg-surface px-3"
      >
        <span aria-hidden="true" className="w-3 shrink-0" />
        <ShellSwitch name="sh" checked disabled onChange={() => undefined} />
        <span className="text-sm text-ink-3">sh</span>
        <span className="font-mono text-xs text-faint">-l</span>
      </div>
      <Saving busy={saving} />
    </div>
  )
}

/** The rows that can be dragged: every entry but the sh floor. */
function sortable(list: ShellList): ShellEntry[] {
  return list.entries.filter((entry) => entry.kind !== 'sh')
}

function ShellSwitch({
  name,
  checked,
  disabled = false,
  onChange,
}: {
  name: string
  checked: boolean
  disabled?: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <Switch.Root
      aria-label={`${name} is tried`}
      checked={checked}
      disabled={disabled}
      onCheckedChange={onChange}
      className="relative h-5 w-9 shrink-0 cursor-pointer rounded-full border border-line-2 bg-surface
        transition-colors data-[checked]:border-accent data-[checked]:bg-accent
        data-[disabled]:cursor-default data-[disabled]:opacity-50"
    >
      <Switch.Thumb
        className="absolute top-0.5 left-0.5 size-3.5 rounded-full bg-ink-3 transition-transform
          data-[checked]:translate-x-4 data-[checked]:bg-on-accent"
      />
    </Switch.Root>
  )
}

function Lines({
  label,
  ariaLabel,
  value,
  placeholder,
  onChange,
  onLeave,
}: {
  label: string
  ariaLabel: string
  value: string
  placeholder: string
  onChange: (value: string) => void
  /** Focus left the field: the moment its lines are written. */
  onLeave: () => void
}) {
  const id = useId()
  return (
    <Field control label={label}>
      <Input
        multiline
        id={id}
        aria-label={ariaLabel}
        className="min-h-20 w-full"
        value={value}
        placeholder={placeholder}
        onChange={(event) => onChange(event.target.value)}
        onBlur={onLeave}
      />
    </Field>
  )
}

function lines(value: string): string[] {
  return value
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line !== '')
}
