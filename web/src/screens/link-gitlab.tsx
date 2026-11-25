import { useEffect, useState } from 'react'

import type { HubClient } from '../api/client.ts'
import type { GitlabLink, GitlabState } from '../api/types.ts'
import { Field, Input, Modal } from '../ui/kit.tsx'
import { Card, Row } from '../ui/settings-row.tsx'

export type GitlabApi = Pick<
  HubClient,
  'gitlab' | 'linkGitlab' | 'renameGitlab' | 'replaceGitlab' | 'checkGitlab' | 'unlinkGitlab'
>

type Edit =
  | { action: 'add'; connection?: never }
  | { action: 'rename' | 'replace' | 'remove'; connection: GitlabLink }

/** Hubd-owned PATs, independent of GitHub and of host/sandbox SSH identities. */
export function LinkGitlab({ api }: { api: GitlabApi }) {
  const [state, setState] = useState<GitlabState>()
  const [failure, setFailure] = useState<string>()
  const [attempt, setAttempt] = useState(0)
  const [editing, setEditing] = useState<Edit>()
  const [checking, setChecking] = useState<number>()
  const [results, setResults] = useState<Record<number, { message: string; failed: boolean }>>({})

  // biome-ignore lint/correctness/useExhaustiveDependencies: attempt explicitly retries a failed read and cleans up the previous request.
  useEffect(() => {
    let active = true
    void api.gitlab().then(
      (next) => {
        // A response for an unmounted settings screen must not update its state.
        if (active) {
          setState(next)
          setFailure(undefined)
        }
      },
      (error: Error) => {
        if (active) setFailure(error.message)
      },
    )
    return () => {
      active = false
    }
  }, [api, attempt])

  return (
    <div data-gitlab-connection="">
      <Card>
        {state === undefined ? (
          <Row
            line={failure ? <span role="alert">{failure}</span> : 'Asking the hub…'}
            noteTone={failure ? 'bad' : 'faint'}
            actions={
              failure ? (
                <button type="button" className="btn" onClick={() => setAttempt(attempt + 1)}>
                  Retry
                </button>
              ) : undefined
            }
          />
        ) : (
          <>
            <Row
              line={`${state.connections.length} connections`}
              actions={
                <button
                  type="button"
                  className="btn btn-primary"
                  onClick={() => setEditing({ action: 'add' })}
                >
                  Add connection
                </button>
              }
            />
            {state.connections.map((connection) => {
              const busy = checking === connection.id
              const result = results[connection.id]
              const bad = !connection.present || result?.failed
              return (
                <Row
                  key={connection.id}
                  role="group"
                  aria-label={connection.name}
                  sub
                  dot={busy ? 'waiting' : bad ? 'bad' : 'running'}
                  line={connection.name}
                  note={
                    <span className="break-words">
                      @{connection.login} · {connection.instance}
                      {connection.present ? '' : ' · token required'}
                      <span aria-live="polite">{result ? ` · ${result.message}` : ''}</span>
                    </span>
                  }
                  noteTone={bad ? 'bad' : 'faint'}
                  actions={
                    <div className="flex w-full flex-wrap items-center justify-end gap-3 sm:w-auto">
                      <button
                        type="button"
                        className="btn-quiet disabled:cursor-default disabled:opacity-45"
                        disabled={busy}
                        onClick={() => setEditing({ action: 'rename', connection })}
                      >
                        Rename
                      </button>
                      <button
                        type="button"
                        className="btn-quiet disabled:cursor-default disabled:opacity-45"
                        disabled={busy}
                        onClick={() => setEditing({ action: 'replace', connection })}
                      >
                        Replace token
                      </button>
                      <button
                        type="button"
                        className="btn-quiet disabled:cursor-default disabled:opacity-45"
                        disabled={checking !== undefined || !connection.present}
                        onClick={() => {
                          setChecking(connection.id)
                          void api
                            .checkGitlab(connection.id)
                            .then(
                              (user) =>
                                setResults((previous) => ({
                                  ...previous,
                                  [connection.id]: {
                                    message: `Checked @${user.username}`,
                                    failed: false,
                                  },
                                })),
                              (error: Error) =>
                                setResults((previous) => ({
                                  ...previous,
                                  [connection.id]: { message: error.message, failed: true },
                                })),
                            )
                            .finally(() => setChecking(undefined))
                        }}
                      >
                        {busy ? 'Checking…' : 'Check'}
                      </button>
                      <button
                        type="button"
                        className="btn-quiet text-bad-ink hover:text-bad-ink disabled:cursor-default disabled:opacity-45"
                        disabled={busy}
                        onClick={() => setEditing({ action: 'remove', connection })}
                      >
                        Remove
                      </button>
                    </div>
                  }
                />
              )
            })}
          </>
        )}
      </Card>
      {editing && state ? (
        <ConnectionDialog
          edit={editing}
          api={api}
          onCancel={() => setEditing(undefined)}
          onSave={(next) => {
            setState(next)
            setResults({})
            setEditing(undefined)
          }}
          state={state}
        />
      ) : null}
    </div>
  )
}

function ConnectionDialog({
  edit,
  api,
  state,
  onCancel,
  onSave,
}: {
  edit: Edit
  api: GitlabApi
  state: GitlabState
  onCancel: () => void
  onSave: (state: GitlabState) => void
}) {
  const [name, setName] = useState(edit.connection?.name ?? '')
  const [instance, setInstance] = useState('https://gitlab.com')
  const [token, setToken] = useState('')
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState<string>()
  const remove = edit.action === 'remove'
  const rename = edit.action === 'rename'
  const replace = edit.action === 'replace'
  const save = async () => {
    setPending(true)
    setFailure(undefined)
    try {
      let next: GitlabState
      switch (edit.action) {
        case 'add':
          next = await api.linkGitlab(instance.trim(), token.trim(), name.trim())
          break
        case 'replace':
          next = await api.replaceGitlab(edit.connection.id, token.trim())
          break
        case 'rename':
          next = await api.renameGitlab(edit.connection.id, name.trim())
          break
        case 'remove': {
          await api.unlinkGitlab(edit.connection.id)
          const connections = state.connections.filter(
            (connection) => connection.id !== edit.connection.id,
          )
          next = { connections, linked: connections.some((connection) => connection.present) }
        }
      }
      setToken('')
      onSave(next)
    } catch (error) {
      setFailure(error instanceof Error ? error.message : String(error))
    } finally {
      setPending(false)
    }
  }
  return (
    <Modal
      title={
        remove
          ? `Remove ${name}?`
          : rename
            ? 'Rename connection'
            : replace
              ? 'Replace token'
              : 'Add GitLab connection'
      }
      subtitle={
        edit.connection ? `@${edit.connection.login} · ${edit.connection.instance}` : undefined
      }
      sealed={pending}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" disabled={pending} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className={remove ? 'btn btn-danger' : 'btn btn-primary'}
            disabled={
              pending ||
              (!remove && !name.trim()) ||
              (!remove && !rename && (!token.trim() || !instance.trim()))
            }
            onClick={() => void save()}
          >
            {pending
              ? remove
                ? 'Removing…'
                : rename
                  ? 'Saving…'
                  : 'Checking token…'
              : remove
                ? 'Remove'
                : rename
                  ? 'Save'
                  : replace
                    ? 'Replace token'
                    : 'Link GitLab'}
          </button>
        </>
      }
    >
      <div className="grid gap-3">
        {!remove && !replace ? (
          <Field control label="Connection name">
            <Input
              aria-label="Connection name"
              placeholder="Connection name"
              value={name}
              disabled={pending}
              onChange={(event) => setName(event.target.value)}
            />
          </Field>
        ) : null}
        {edit.action === 'add' ? (
          <Field control label="Instance URL">
            <Input
              type="url"
              aria-label="Instance URL"
              placeholder="Instance URL"
              value={instance}
              disabled={pending}
              onChange={(event) => setInstance(event.target.value)}
            />
          </Field>
        ) : null}
        {!remove && !rename ? (
          <Field control label="Personal access token">
            <Input
              type="password"
              aria-label="GitLab personal access token"
              placeholder="Personal access token"
              autoComplete="off"
              value={token}
              disabled={pending}
              onChange={(event) => setToken(event.target.value)}
            />
          </Field>
        ) : null}
        {failure ? (
          <p role="alert" className="text-xs text-bad-ink">
            {failure}
          </p>
        ) : null}
      </div>
    </Modal>
  )
}
