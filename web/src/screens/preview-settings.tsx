import { useEffect, useMemo, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { Field, NumberInput } from '../ui/kit.tsx'
import { Notice } from '../ui/notice.tsx'
import { Card, Row, Saving } from '../ui/settings-row.tsx'
import { SettingsHeading } from './settings-sections.tsx'

const MIB = 1024 ** 2
const DEFAULT_MIB = 32
const MIN_MIB = 1
const MAX_MIB = 512

export function PreviewSettings({
  api,
}: {
  api: Pick<HubClient, 'settings' | 'setPreviewCap' | 'clearPreviewCap'>
}) {
  const scope = useMemo(() => ({ api, live: false, writing: false, revision: 0 }), [api])
  const [saved, setSaved] = useState<number>()
  const [value, setValue] = useState<number | null>(null)
  const [target, setTarget] = useState<{ api: typeof api; cap: number | null; revision: number }>()
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState('')

  useEffect(() => {
    let reading = true
    scope.live = true
    setSaved(undefined)
    setValue(null)
    setTarget(undefined)
    setBusy(false)
    setFailure('')
    void api.settings().then(
      (answer) => {
        // A replaced read must not populate the selected hub's control.
        if (!reading) return
        setSaved(answer.previewCap / MIB)
        setValue(answer.previewCap / MIB)
      },
      (error: Error) => {
        if (reading) setFailure(`Could not load preview cap: ${error.message}`)
      },
    )
    return () => {
      reading = false
      scope.live = false
    }
  }, [api, scope])

  useEffect(() => {
    // Caller validation: serialize writes while keeping the latest valid edit queued.
    // A queued edit must never be sent to a newly selected hub.
    if (target === undefined || target.api !== api || busy || scope.writing) return
    scope.writing = true
    setBusy(true)
    setFailure('')
    void (async () => {
      try {
        let cap: number
        if (target.cap === null) {
          await api.clearPreviewCap()
          cap = DEFAULT_MIB
        } else {
          cap = (await api.setPreviewCap(target.cap * MIB)).cap / MIB
        }
        // A completed write belongs only to the hub that started it.
        if (!scope.live) return
        setSaved(cap)
        // Preserve edits, including invalid drafts, made while this request was pending.
        if (target.revision === scope.revision) {
          setValue(cap)
          setTarget(undefined)
        }
      } catch (error) {
        if (scope.live) {
          setFailure(
            `Could not save preview cap: ${error instanceof Error ? error.message : String(error)}`,
          )
          if (target.revision === scope.revision) setTarget(undefined)
        }
      } finally {
        scope.writing = false
        if (scope.live) setBusy(false)
      }
    })()
  }, [api, scope, target, busy])

  const invalid = saved !== undefined && (value === null || value < MIN_MIB || value > MAX_MIB)
  return (
    <section
      id="file-preview-settings"
      className="grid scroll-mt-24 gap-3 border-t border-line pt-6"
    >
      <SettingsHeading id="file-preview-settings" />
      <Card>
        <Row
          line="Whole-file preview cap"
          note={
            saved === undefined
              ? undefined
              : `${saved} MiB${saved === DEFAULT_MIB ? ' · default' : ''}`
          }
          actions={<Saving busy={busy} />}
        />
        <div className="grid gap-3 border-t border-line p-3">
          <Field label="Preview cap (MiB)" control wrong={invalid}>
            <NumberInput
              label="Preview cap"
              aria-label="Preview cap (MiB)"
              value={value}
              min={MIN_MIB}
              max={MAX_MIB}
              disabled={saved === undefined}
              onValueChange={(next) => {
                setValue(next)
                const revision = ++scope.revision
                // Caller validation: empty and out-of-range drafts never change the applied cap.
                setTarget(
                  next !== null && next >= MIN_MIB && next <= MAX_MIB
                    ? { api, cap: next, revision }
                    : undefined,
                )
              }}
            />
          </Field>
          <div className="flex gap-2">
            <button
              type="button"
              className="btn btn-quiet"
              disabled={
                saved === undefined || busy || (saved === DEFAULT_MIB && value === DEFAULT_MIB)
              }
              onClick={() => {
                setValue(DEFAULT_MIB)
                setTarget({ api, cap: null, revision: ++scope.revision })
              }}
            >
              Use default
            </button>
          </div>
          {invalid ? (
            <Notice severity="error">Preview cap must be between 1 MiB and 512 MiB</Notice>
          ) : null}
          {failure ? <Notice severity="error">{failure}</Notice> : null}
        </div>
      </Card>
    </section>
  )
}
