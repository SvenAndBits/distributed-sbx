import { Switch } from '@base-ui/react/switch'
import { useEffect, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import type { SandboxDockerSettings, SandboxStorageCapacities } from '../api/protocol.ts'
import { number } from '../ui/format.ts'
import { Modal } from '../ui/kit.tsx'
import { Card, Row, Saving } from '../ui/settings-row.tsx'
import { SettingsHeading } from './settings-sections.tsx'
import {
  CapacityFields,
  capacitiesValid,
  capacityProblem,
  GIB,
  GibField,
} from './storage-controls.tsx'

/**
 * What a sandboxed topic is created with: whether it gets Docker, and how big
 * its three disks are. Both save where they are read — the switch on change,
 * the capacities from a dialog — because neither is a draft the operator
 * assembles before committing it.
 */
export function StorageDefaults({
  api,
}: {
  api: Pick<HubClient, 'sandboxStorageDefaults' | 'setSandboxStorageDefaults'>
}) {
  const epoch = useRef(0)
  const [value, setValue] = useState<SandboxDockerSettings>()
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const [editing, setEditing] = useState(false)
  useEffect(() => {
    epoch.current++
    setValue(undefined)
    setFailure('')
    setBusy(false)
    setEditing(false)
    let live = true
    void api.sandboxStorageDefaults().then(
      (answer) => {
        if (live) setValue(answer)
      },
      (error: Error) => {
        if (live) setFailure(error.message)
      },
    )
    return () => {
      live = false
      epoch.current++
    }
  }, [api])

  /**
   * One write, whoever asked for it. The caller keeps what it sent so that a
   * refusal can put the control back where it was, and the returned promise is
   * what a dialog waits on before it closes.
   */
  const write = async (next: SandboxDockerSettings) => {
    const current = epoch.current
    const previous = value
    setValue(next)
    setBusy(true)
    setFailure('')
    try {
      const answer = await api.setSandboxStorageDefaults(next)
      // Defend the selected hub from the previous hub's write.
      if (current !== epoch.current) return
      setValue(answer)
    } catch (error) {
      if (current === epoch.current) {
        // A refused write puts the control back on what the hub still holds.
        setValue(previous)
        setFailure(error instanceof Error ? error.message : String(error))
      }
      throw error
    } finally {
      if (current === epoch.current) setBusy(false)
    }
  }

  return (
    <section id="storage-settings" className="grid scroll-mt-24 gap-3 border-t border-line pt-6">
      <SettingsHeading id="storage-settings" />
      {value ? (
        <Card>
          <Row
            line="Docker"
            note={`${value.enabled ? 'enabled' : 'disabled'} for new sandbox topics`}
            actions={
              <>
                <Saving busy={busy && !editing} />
                <Switch.Root
                  aria-label="Docker"
                  checked={value.enabled}
                  disabled={busy}
                  onCheckedChange={(enabled) => {
                    void write({ ...value, enabled }).catch(() => undefined)
                  }}
                  className="relative h-5 w-9 shrink-0 rounded-full border border-line-2 bg-surface transition-colors
                    data-[checked]:border-accent data-[checked]:bg-accent data-[disabled]:opacity-50"
                >
                  <Switch.Thumb
                    className="absolute top-0.5 left-0.5 size-3.5 rounded-full bg-ink-3 transition-transform
                      data-[checked]:translate-x-4 data-[checked]:bg-on-accent"
                  />
                </Switch.Root>
              </>
            }
          />
          <Row
            line="Capacities"
            note={`root ${number(value.capacities.rootBytes / GIB, 0, 2)} GiB · docker working ${number(
              value.capacities.workingBytes / GIB,
              0,
              2,
            )} GiB · volumes ${number(value.capacities.volumeBytes / GIB, 0, 2)} GiB`}
            actions={
              <button
                type="button"
                className="btn"
                aria-label="Edit capacities"
                disabled={busy}
                onClick={() => setEditing(true)}
              >
                Edit
              </button>
            }
          />
        </Card>
      ) : (
        <Card>
          <Row line={<span className="text-dim">Loading…</span>} />
        </Card>
      )}
      {failure && !editing ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      {editing && value ? (
        <CapacitiesDialog
          capacities={value.capacities}
          busy={busy}
          failure={failure}
          onCancel={() => {
            setFailure('')
            setEditing(false)
          }}
          onSave={(capacities) => {
            void write({ ...value, capacities }).then(
              () => setEditing(false),
              () => undefined,
            )
          }}
        />
      ) : null}
    </section>
  )
}

function CapacitiesDialog({
  capacities,
  busy,
  failure,
  onCancel,
  onSave,
}: {
  capacities: SandboxStorageCapacities
  busy: boolean
  failure: string
  onCancel: () => void
  onSave: (capacities: SandboxStorageCapacities) => void
}) {
  const [edited, setEdited] = useState(capacities)
  return (
    <Modal
      title="Capacities"
      sealed={busy}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" disabled={busy} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={busy || !capacitiesValid(edited, undefined)}
            onClick={() => onSave(edited)}
          >
            Save
          </button>
        </>
      }
    >
      <CapacityFields value={edited} onChange={setEdited} disabled={busy} />
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </Modal>
  )
}

export function NodeStorageReserve({ api, nodeId }: { api: HubClient; nodeId: string }) {
  const epoch = useRef(0)
  const [value, setValue] = useState<number>()
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const [saved, setSaved] = useState(false)
  useEffect(() => {
    epoch.current++
    setValue(undefined)
    setFailure('')
    setBusy(false)
    setSaved(false)
    let live = true
    void api.nodeStorageReserve(nodeId).then(
      (answer) => {
        if (live) setValue(answer.hostReserveBytes)
      },
      (error: Error) => {
        if (live) setFailure(error.message)
      },
    )
    return () => {
      live = false
      epoch.current++
    }
  }, [api, nodeId])
  return (
    <form
      aria-label="Docker storage reserve"
      className="grid gap-2 border-t border-line px-4 py-3"
      onSubmit={async (event) => {
        event.preventDefault()
        // The caller cannot save before the node's persisted reserve has loaded.
        if (value === undefined) return
        const current = epoch.current
        setBusy(true)
        setFailure('')
        setSaved(false)
        try {
          const answer = await api.setNodeStorageReserve(nodeId, value)
          // Defend the selected node from an older node's write.
          if (current !== epoch.current) return
          setValue(answer.hostReserveBytes)
          setSaved(true)
        } catch (error) {
          if (current === epoch.current)
            setFailure(error instanceof Error ? error.message : String(error))
        } finally {
          if (current === epoch.current) setBusy(false)
        }
      }}
    >
      <GibField
        label="Docker storage reserve (GiB)"
        bytes={value ?? Number.NaN}
        zero
        disabled={busy || value === undefined}
        onChange={(bytes) => {
          setSaved(false)
          setValue(bytes)
        }}
      />
      <button
        type="submit"
        className="btn justify-self-start"
        disabled={busy || value === undefined || capacityProblem(value, undefined, true) !== ''}
      >
        Save reserve
      </button>
      {saved ? (
        <p role="status" className="text-xs text-dim">
          Reserve saved
        </p>
      ) : null}
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </form>
  )
}
