import { type RefObject, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type { HubClient } from '../api/client.ts'
import { readGoogleClientJSON } from '../api/google-client-json.ts'
import type { GoogleStatus } from '../api/types.ts'
import { chooseClipboard } from '../ui/clipboard.ts'
import { Field, Input, Modal } from '../ui/kit.tsx'
import { useGoogleStatus } from './google-status.ts'

export interface GoogleClientDialogProps {
  api: HubClient
  onCancel: () => void
  onSaved: (status: GoogleStatus) => void
  opener?: RefObject<HTMLElement | null>
}

/** Mount over either Settings or New topic; the draft and authenticated client belong to this view. */
export function GoogleClientDialog({ api, onCancel, onSaved, opener }: GoogleClientDialogProps) {
  const { status, redirect, failure: loadFailure, refresh } = useGoogleStatus(api)
  const scope = useMemo(() => ({ api, active: false, read: 0, saving: false }), [api])
  const fileInput = useRef<HTMLInputElement>(null)
  const [clientId, setClientId] = useState<string>()
  const [secret, setSecret] = useState('')
  const [file, setFile] = useState<{ name: string; redirects?: string[] }>()
  const [reading, setReading] = useState(false)
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState('')
  const [copied, setCopied] = useState(false)

  useLayoutEffect(() => {
    scope.active = true
    setClientId(undefined)
    setSecret('')
    setFile(undefined)
    setReading(false)
    setSaving(false)
    setFailure('')
    setCopied(false)
    if (fileInput.current) fileInput.current.value = ''
    return () => {
      scope.active = false
      scope.read++
    }
  }, [scope])

  const clearDraft = () => {
    scope.read++
    setClientId(undefined)
    setSecret('')
    setFile(undefined)
    if (fileInput.current) fileInput.current.value = ''
  }
  const cancel = () => {
    // A submitted write cannot be cancelled; a file read can.
    if (scope.saving) return
    scope.active = false
    clearDraft()
    onCancel()
  }
  const upload = async (chosen: File) => {
    const read = ++scope.read
    setReading(true)
    setFailure('')
    setFile(undefined)
    setClientId('')
    setSecret('')
    try {
      const parsed = await readGoogleClientJSON(chosen)
      // Defend manual edits, newer uploads and replacement hubs/documents from late file reads.
      if (!scope.active || read !== scope.read) return
      setClientId(parsed.clientId)
      setSecret(parsed.clientSecret)
      setFile({ name: chosen.name, redirects: parsed.redirectURIs })
    } catch (error) {
      if (!scope.active || read !== scope.read) return
      setFailure(error instanceof Error ? error.message : 'Could not read the OAuth client file.')
    } finally {
      if (scope.active && read === scope.read) setReading(false)
    }
  }
  const edit = () => {
    scope.read++
    setReading(false)
    setFailure('')
  }
  const id = clientId ?? status?.clientId ?? ''
  const save = async () => {
    // Defend the caller from duplicate submits and unknown replacement consequences.
    if (scope.saving || reading || !status?.secretsAvailable || !id.trim() || !secret.trim()) return
    scope.saving = true
    scope.read++
    setSaving(true)
    setFailure('')
    try {
      const saved = await api.configureGoogle(id, secret)
      // Persistence belongs to the original client; observation belongs to this mounted dialog.
      if (!scope.active) return
      clearDraft()
      onSaved(saved)
    } catch (error) {
      if (!scope.active) return
      setFailure(error instanceof Error ? error.message : String(error))
    } finally {
      scope.saving = false
      if (scope.active) setSaving(false)
    }
  }
  return (
    <Modal
      title="Configure OAuth client"
      opener={opener}
      sealed={saving}
      onCancel={cancel}
      footer={
        <>
          <button type="button" className="btn" disabled={saving} onClick={cancel}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={
              saving || reading || !status?.secretsAvailable || !id.trim() || !secret.trim()
            }
            onClick={() => void save()}
          >
            {saving ? 'Saving…' : 'Save client'}
          </button>
        </>
      }
    >
      <div className="flex flex-wrap items-center gap-3">
        <button
          type="button"
          className="btn"
          disabled={saving}
          onClick={() => fileInput.current?.click()}
        >
          Upload JSON
        </button>
        <span className="min-w-0 truncate font-mono text-2xs text-dim">
          {reading ? 'Reading JSON…' : file?.name}
        </span>
        <input
          ref={fileInput}
          type="file"
          accept=".json,application/json"
          className="hidden"
          aria-label="Google OAuth client JSON"
          disabled={saving}
          onChange={(event) => {
            const chosen = event.target.files?.[0]
            event.target.value = ''
            if (chosen) void upload(chosen)
          }}
        />
      </div>
      <Field control label="Client ID">
        <Input
          aria-label="Google client ID"
          value={id}
          disabled={saving}
          onChange={(event) => {
            edit()
            setClientId(event.target.value)
          }}
          placeholder="Client ID"
        />
      </Field>
      <Field control label="Client secret">
        <Input
          type="password"
          autoComplete="off"
          aria-label="Google client secret"
          value={secret}
          disabled={saving}
          onChange={(event) => {
            edit()
            setSecret(event.target.value)
          }}
          placeholder="Client secret"
        />
      </Field>
      <Field control label="Callback URL">
        <div className="flex gap-2">
          <Input
            className="min-w-0 flex-1"
            aria-label="Google callback URL"
            value={redirect}
            readOnly
            onFocus={(event) => event.target.select()}
          />
          <button
            type="button"
            className="btn"
            disabled={!redirect}
            onClick={() => {
              void chooseClipboard()(redirect).then(
                () => {
                  if (scope.active) setCopied(true)
                },
                (error: unknown) => {
                  if (scope.active)
                    setFailure(
                      error instanceof Error ? error.message : 'Could not copy callback URL.',
                    )
                },
              )
            }}
          >
            {copied ? 'Copied' : 'Copy'}
          </button>
        </div>
      </Field>
      {file && redirect && !file.redirects?.includes(redirect) && (
        <div role="status" className="text-xs text-waiting-ink">
          <p>
            {file.redirects === undefined
              ? 'The uploaded file has no redirect URI list.'
              : 'This callback URL is not listed in the uploaded file.'}{' '}
            Check the client’s current authorized redirect URIs in Google Console.
          </p>
          <a
            className="btn mt-2"
            href="https://console.cloud.google.com/auth/clients"
            target="_blank"
            rel="noreferrer"
          >
            Google Console ↗
          </a>
        </div>
      )}
      {(status?.connected || status?.reconnectRequired || status?.subject) && (
        <p role="status" className="text-xs text-waiting-ink">
          Saving a client disconnects the current Google authorization.
        </p>
      )}
      {!status && !loadFailure && (
        <p role="status" className="text-xs text-dim">
          Loading…
        </p>
      )}
      {status && !status.secretsAvailable && (
        <p role="alert" className="text-xs text-bad-ink">
          Restore hubd’s credential storage before saving a client.
        </p>
      )}
      {(failure || loadFailure) && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure || loadFailure}
        </p>
      )}
      {loadFailure && (
        <button type="button" className="btn justify-self-start" onClick={() => void refresh()}>
          Retry
        </button>
      )}
    </Modal>
  )
}
