import { type ReactNode, type RefObject, useRef, useState } from 'react'

import { Modal } from './kit.tsx'
import { StoredIcon } from './stored-icon.tsx'
import { Tooltip } from './tooltip.tsx'

/**
 * A picture an operator chose for something, and the control that changes it.
 *
 * Projects and machines both carry one, so the field and its dialog live here
 * rather than twice. What differs is only what the thing is called and where
 * the picture is kept, and both are the caller's: `save` and `clear` are its
 * own API methods, and `onSaved` hands back what the hub stored — the stored
 * record itself, so its other fields survive — for the caller to fold into the
 * list it draws from.
 *
 * The file never reaches the hub as a file: it is read into a data URI here and
 * sent as one, which is the form the hub keeps and the form an `<img>` takes.
 * There is no upload endpoint, no multipart, and no temporary file anywhere.
 */
export interface IconSubject {
  icon: string
}

export function IconField<S extends IconSubject>({
  subject,
  title,
  ariaLabel,
  icon,
  formats,
  accept,
  save,
  clear,
  onSaved,
}: {
  /** What the picture belongs to, shown under the dialog's title. */
  subject: string
  /** The dialog's title, e.g. "Node icon". */
  title: string
  /**
   * The control's accessible name, which is also what a test finds it by. It is
   * one name in both states, because it is one control: "change" covers setting
   * an icon that is not there yet as well as replacing one.
   */
  ariaLabel: string
  icon: string | undefined
  /** The file types this picture accepts, for the picker. */
  accept: string
  /** Those types in words, e.g. `png, jpeg or svg`. */
  formats: string
  save: (icon: string) => Promise<S>
  clear: () => Promise<void>
  /** The stored picture, or undefined when it was removed. */
  onSaved: (saved: S | undefined) => void
}) {
  const [open, setOpen] = useState(false)
  const opener = useRef<HTMLButtonElement>(null)

  return (
    <>
      <Tooltip content={ariaLabel}>
        <button
          ref={opener}
          type="button"
          aria-label={ariaLabel}
          className="grid size-8 shrink-0 cursor-pointer place-items-center overflow-hidden
            rounded-lg border border-line bg-card p-0 text-fainter hover:border-accent
            hover:text-dim"
          onClick={() => setOpen(true)}
        >
          {icon === undefined ? (
            <span aria-hidden="true">◇</span>
          ) : (
            <StoredIcon icon={icon} className="size-full object-cover" />
          )}
        </button>
      </Tooltip>

      {open ? (
        <IconDialog
          subject={subject}
          title={title}
          icon={icon}
          accept={accept}
          formats={formats}
          save={save}
          clear={clear}
          onSaved={onSaved}
          opener={opener}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </>
  )
}

/**
 * The dialog edits a draft. Choosing or removing changes the preview; Apply is
 * the only action that changes what the hub keeps, and Cancel discards it.
 */
function IconDialog<S extends IconSubject>({
  subject,
  title,
  icon,
  accept,
  formats,
  save,
  clear,
  onSaved,
  opener,
  onClose,
}: {
  subject: string
  title: string
  icon: string | undefined
  accept: string
  formats: string
  save: (icon: string) => Promise<S>
  clear: () => Promise<void>
  onSaved: (saved: S | undefined) => void
  opener: RefObject<HTMLButtonElement | null>
  onClose: () => void
}) {
  const picker = useRef<HTMLInputElement>(null)
  const [draft, setDraft] = useState<string | null | undefined>(undefined)
  const [failure, setFailure] = useState<string>()
  const [saving, setSaving] = useState(false)
  const shown = draft === undefined ? icon : (draft ?? undefined)
  const changed = draft !== undefined && draft !== icon
  const cancel = () => {
    if (!saving) onClose()
  }

  const choose = (file: File) => {
    const reader = new FileReader()
    reader.onerror = () => setFailure(`could not read ${file.name}`)
    reader.onload = () => {
      setDraft(String(reader.result))
      setFailure(undefined)
    }
    reader.readAsDataURL(file)
  }

  const apply = () => {
    if (!changed) {
      onClose()

      return
    }

    setSaving(true)
    const work: Promise<S | undefined> =
      draft === null ? clear().then(() => undefined) : save(draft)
    void work
      .then((saved) => {
        onSaved(saved)
        onClose()
      })
      .catch((error: Error) => {
        setFailure(error.message)
        setSaving(false)
      })
  }

  return (
    <Modal
      title={title}
      subtitle={subject}
      onCancel={cancel}
      opener={opener}
      footer={
        <>
          <button type="button" className="btn" disabled={saving} onClick={cancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={saving || !changed}
            onClick={apply}
          >
            {saving ? 'Applying…' : 'Apply'}
          </button>
        </>
      }
    >
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
      <div className="flex items-center gap-4">
        <Preview shown={shown} />
        <div className="grid justify-items-start gap-2">
          <p className="font-mono text-2xs text-faint">
            {shown === undefined ? 'no icon selected' : 'preview as the lists show it'} · {formats}
          </p>
          <button type="button" className="btn" onClick={() => picker.current?.click()}>
            Choose image…
          </button>
          {shown === undefined ? null : (
            <button
              type="button"
              className="cursor-pointer border-0 bg-transparent p-0 text-xs text-bad-ink"
              onClick={() => setDraft(icon === undefined ? undefined : null)}
            >
              Remove icon
            </button>
          )}
          <input
            ref={picker}
            type="file"
            className="hidden"
            accept={accept}
            aria-label={`Icon for ${subject}`}
            onChange={(event) => {
              const file = event.target.files?.[0]
              event.target.value = ''
              if (file) choose(file)
            }}
          />
        </div>
      </div>
    </Modal>
  )
}

/** The picture at dialog size, or the empty mark that stands for none. */
function Preview({ shown }: { shown: string | undefined }): ReactNode {
  return (
    <span
      className="grid size-16 shrink-0 place-items-center overflow-hidden rounded-xl border
        border-line bg-paper text-xl text-fainter"
    >
      {shown === undefined ? (
        <span aria-hidden="true">◇</span>
      ) : (
        <StoredIcon icon={shown} className="size-full object-cover" />
      )}
    </span>
  )
}
