import { type RefObject, useEffect, useId, useRef, useState } from 'react'

import { FileIcon } from '../ui/file-icons/icon.tsx'
import { creationTrouble } from '../ui/files.ts'
import { IconButton } from '../ui/kit.tsx'

export interface Creating {
  dir: string
  folder: boolean
  opener: RefObject<HTMLButtonElement | null>
  input: RefObject<HTMLInputElement | null>
}

/** A draft row owns its text until creation succeeds or the operator cancels. */
export function CreationInput({
  creating,
  onCancel,
  onSubmit,
}: {
  creating: Creating
  onCancel: () => void
  onSubmit: (path: string) => Promise<void>
}) {
  const [name, setName] = useState('')
  const [trouble, setTrouble] = useState<string>()
  const [busy, setBusy] = useState(false)
  const sending = useRef(false)
  const alive = useRef(true)
  const errorId = useId()
  const wrong = creationTrouble(name, creating.folder)
  useEffect(() => {
    alive.current = true
    creating.input.current?.focus()
    creating.input.current?.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    return () => {
      alive.current = false
    }
  }, [creating])

  const submit = async () => {
    // The caller can press Enter twice before the pending render commits.
    if (sending.current) return
    if (wrong !== undefined) {
      setTrouble(wrong)
      return
    }
    sending.current = true
    setBusy(true)
    setTrouble(undefined)
    try {
      await onSubmit(creating.folder ? name.replace(/\/$/, '') : name)
    } catch (error) {
      if (alive.current) {
        setTrouble(error instanceof Error ? error.message : 'Creation failed.')
        creating.input.current?.focus()
      }
    } finally {
      sending.current = false
      if (alive.current) setBusy(false)
    }
  }
  const label = creating.folder ? 'Folder path' : 'File path'
  return (
    <div className="min-w-0 flex-1 py-0.5" aria-busy={busy}>
      <div className="flex min-w-0 items-center gap-1">
        <FileIcon name={name} dir={creating.folder} />
        <input
          ref={creating.input}
          aria-label={label}
          aria-invalid={trouble !== undefined}
          aria-describedby={trouble === undefined ? undefined : errorId}
          placeholder={label}
          value={name}
          readOnly={busy}
          className="min-w-0 flex-1 rounded border border-accent bg-surface px-1 font-mono text-xs text-ink outline-none"
          onChange={(event) => {
            setName(event.target.value)
            setTrouble(undefined)
          }}
          onKeyDown={(event) => {
            // Editing keys belong to the input, not tree activation/typeahead.
            event.stopPropagation()
            if (event.nativeEvent.isComposing) return
            if (event.key === 'Enter') {
              event.preventDefault()
              void submit()
            }
            if (event.key === 'Escape' && !sending.current) {
              event.preventDefault()
              onCancel()
            }
          }}
          onKeyUp={(event) => event.stopPropagation()}
        />
        <IconButton
          label={creating.folder ? 'Create folder' : 'Create file'}
          disabled={busy || wrong !== undefined}
          onClick={() => void submit()}
        >
          {busy ? '…' : '✓'}
        </IconButton>
        <IconButton label="Cancel creation" tooltip={null} disabled={busy} onClick={onCancel}>
          ×
        </IconButton>
      </div>
      {trouble === undefined ? null : (
        <p id={errorId} role="alert" className="mt-0.5 break-words text-xs text-bad-ink">
          {trouble}
        </p>
      )}
    </div>
  )
}
