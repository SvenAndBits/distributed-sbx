import { useLayoutEffect, useState } from 'react'
import {
  type Binding,
  bindingFromEvent,
  type CommandId,
  commands,
  defaultBindings,
  formatBinding,
  validateBinding,
} from '../ui/hotkey-bindings.ts'
import { useHotkeys } from '../ui/hotkeys.tsx'
import { Field, Input, Modal } from '../ui/kit.tsx'
import { Notice } from '../ui/notice.tsx'
import { Select } from '../ui/select.tsx'
import { Card, Row } from '../ui/settings-row.tsx'
import { SettingsHeading } from './settings-sections.tsx'

export function HotkeySettings() {
  const { bindings, mac, assign, reset, unusable } = useHotkeys()
  const [group, setGroup] = useState('All')
  const [editing, setEditing] = useState<CommandId>()
  const [resetting, setResetting] = useState(false)
  const [failure, setFailure] = useState('')
  return (
    <section id="hotkey-settings" className="grid scroll-mt-24 gap-3">
      <SettingsHeading
        id="hotkey-settings"
        actions={
          <button type="button" className="btn" onClick={() => setResetting(true)}>
            Reset all
          </button>
        }
      />
      <Select
        label="Shortcut group"
        value={group}
        onChange={setGroup}
        items={['All', ...new Set(commands.map((command) => command.group))].map((value) => ({
          value,
          label: value,
        }))}
        className="w-fit"
      />
      <Card>
        {commands
          .filter((command) => group === 'All' || command.group === group)
          .map((command) => (
            <Row
              key={command.id}
              line={command.label}
              note={command.scope}
              actions={
                <>
                  <button
                    type="button"
                    className="btn font-mono"
                    disabled={unusable}
                    aria-label={`Edit shortcut for ${command.label}`}
                    onClick={() => setEditing(command.id)}
                  >
                    {bindings[command.id]
                      ? formatBinding(bindings[command.id] as Binding, mac)
                      : 'Unbound'}
                  </button>
                  <button
                    type="button"
                    className="btn"
                    disabled={bindings[command.id] === null}
                    aria-label={`Remove shortcut for ${command.label}`}
                    onClick={() => setFailure(assign(command.id, null) ?? '')}
                  >
                    Remove
                  </button>
                </>
              }
            />
          ))}
      </Card>
      {failure ? <Notice severity="error">{failure}</Notice> : null}
      {editing ? (
        <RecordShortcut
          id={editing}
          onCancel={() => setEditing(undefined)}
          onSaved={() => {
            setFailure('')
            setEditing(undefined)
          }}
        />
      ) : null}
      {resetting ? (
        <Modal
          title="Reset all keyboard shortcuts?"
          onCancel={() => setResetting(false)}
          footer={
            <>
              <button type="button" className="btn" onClick={() => setResetting(false)}>
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => {
                  const error = reset()
                  setFailure(error ?? '')
                  setResetting(false)
                }}
              >
                Reset all
              </button>
            </>
          }
        >
          <Card>
            {commands
              .filter(({ id }) => bindings[id] !== defaultBindings[id])
              .map(({ id, label }) => (
                <Row
                  key={id}
                  line={label}
                  actions={
                    <span className="font-mono text-2xs text-faint">
                      {bindings[id] ? formatBinding(bindings[id] as Binding, mac) : 'Unbound'}
                      {' → '}
                      {defaultBindings[id]
                        ? formatBinding(defaultBindings[id] as Binding, mac)
                        : 'Unbound'}
                    </span>
                  }
                />
              ))}
          </Card>
        </Modal>
      ) : null}
    </section>
  )
}

function RecordShortcut({
  id,
  onCancel,
  onSaved,
}: {
  id: CommandId
  onCancel: () => void
  onSaved: () => void
}) {
  const { mac, assign, setRecording } = useHotkeys()
  const [candidate, setCandidate] = useState<Binding | null>(null)
  const [failure, setFailure] = useState('')
  useLayoutEffect(() => {
    setRecording(true)
    return () => setRecording(false)
  }, [setRecording])
  return (
    <Modal
      title={`Shortcut: ${commands.find((command) => command.id === id)?.label}`}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={candidate === null}
            onClick={() => {
              if (candidate === null) return
              const error = assign(id, candidate)
              setFailure(error ?? '')
              if (!error) onSaved()
            }}
          >
            Save shortcut
          </button>
        </>
      }
    >
      <Field control label="Shortcut">
        <Input
          aria-label="Record shortcut"
          placeholder="Press shortcut"
          value={candidate ? formatBinding(candidate, mac) : ''}
          readOnly
          onKeyDown={(event) => {
            // Defend composition and international input; ignored events keep the candidate.
            if (
              event.nativeEvent.isComposing ||
              event.repeat ||
              event.nativeEvent.getModifierState('AltGraph')
            )
              return
            // Escape and Tab remain owned by the dialog, including keyboard focus movement.
            if (event.key === 'Escape' || event.key === 'Tab') return
            if (['Control', 'Meta', 'Shift', 'Alt'].includes(event.key)) return
            event.preventDefault()
            event.stopPropagation()
            const binding = bindingFromEvent(event.nativeEvent, mac)
            const error =
              binding === null
                ? 'Use a Ctrl/Cmd chord or F2; text and navigation keys are reserved.'
                : validateBinding(binding)
            setCandidate(error ? null : binding)
            setFailure(error ?? '')
          }}
        />
      </Field>
      {failure ? <Notice severity="error">{failure}</Notice> : null}
    </Modal>
  )
}
