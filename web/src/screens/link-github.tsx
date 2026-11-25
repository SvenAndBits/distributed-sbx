import { Tabs } from '@base-ui/react/tabs'
import { useEffect, useRef, useState } from 'react'

import { ApiError, type HubClient } from '../api/client.ts'
import { inDesktopShell } from '../api/desktop.ts'
import type { DeviceStart, GithubLink, GithubState } from '../api/types.ts'
import { chooseClipboard } from '../ui/clipboard.ts'
import { activeGithubPause, githubPauseText } from '../ui/github-status.ts'
import { Field, Input, Modal } from '../ui/kit.tsx'
import { Notice } from '../ui/notice.tsx'
import { Card, docsUrl, Row } from '../ui/settings-row.tsx'
import { TAB } from '../ui/tab.ts'

/** The part of the hub client the GitHub link is made of. */
export type GithubApi = Pick<
  HubClient,
  | 'linkGithub'
  | 'unlinkGithub'
  | 'startDeviceFlow'
  | 'pollDeviceFlow'
  | 'cancelDeviceFlow'
  | 'renameGithub'
  | 'replaceGithub'
  | 'checkGithub'
>

/** Named credentials shared by project catalogs. */
export function LinkGithub({
  github,
  api,
  onChange,
  onFailure,
}: {
  github: GithubState | undefined
  api: GithubApi
  onChange: () => Promise<unknown>
  onFailure: (message: string) => void
}) {
  const [editing, setEditing] = useState<{
    connection?: GithubLink
    action: 'add' | 'rename' | 'replace' | 'remove'
  }>()
  const [checking, setChecking] = useState<number>()
  const [results, setResults] = useState<Record<number, string>>({})
  const connect = useRef<HTMLButtonElement>(null)

  if (github === undefined) {
    return (
      <Card>
        <Row line={<span className="text-dim">Asking the hub…</span>} />
      </Card>
    )
  }

  return (
    <div data-github-connection="">
      <Card>
        <Row
          line={`${github.connections.length} connections`}
          actions={
            <button
              ref={connect}
              type="button"
              className="btn btn-primary"
              onClick={() => setEditing({ action: 'add' })}
            >
              Add connection
            </button>
          }
        />
        {github.connections.map((connection) => (
          <Row
            key={connection.id}
            role="group"
            aria-label={connection.name}
            sub
            dot={connection.present ? 'running' : 'bad'}
            line={connection.name}
            note={`@${connection.login} · ${connection.kind}${connection.present ? '' : ' · token required'}${results[connection.id] ? ` · ${results[connection.id]}` : ''}`}
            actions={
              <>
                <button
                  type="button"
                  className="btn btn-quiet"
                  disabled={checking === connection.id}
                  onClick={() => setEditing({ connection, action: 'rename' })}
                >
                  Rename
                </button>
                <button
                  type="button"
                  className="btn btn-quiet"
                  disabled={checking === connection.id}
                  onClick={() => setEditing({ connection, action: 'replace' })}
                >
                  {connection.kind === 'pat' ? 'Replace token' : 'Re-authorize'}
                </button>
                <button
                  type="button"
                  className="btn btn-quiet"
                  disabled={checking !== undefined || !connection.present}
                  onClick={() => {
                    setChecking(connection.id)
                    void api
                      .checkGithub(connection.id)
                      .then((result) =>
                        setResults((previous) => ({
                          ...previous,
                          [connection.id]: `Checked @${result.login}`,
                        })),
                      )
                      .catch((error: Error) =>
                        setResults((previous) => ({ ...previous, [connection.id]: error.message })),
                      )
                      .finally(() => setChecking(undefined))
                  }}
                >
                  {checking === connection.id ? 'Checking…' : 'Check'}
                </button>
                <button
                  type="button"
                  className="btn text-bad-ink"
                  disabled={checking === connection.id}
                  onClick={() => setEditing({ connection, action: 'remove' })}
                >
                  Remove
                </button>
              </>
            }
          />
        ))}
      </Card>
      {github.connections.flatMap((connection) =>
        connection.pauses.filter(activeGithubPause).map((pause) => (
          <Notice key={`${connection.id}:${pause.resource}`} severity="warning">
            {connection.name}: {githubPauseText(pause)}
          </Notice>
        )),
      )}
      {editing?.action === 'add' || editing?.action === 'replace' ? (
        <ConnectDialog
          connection={editing.connection}
          deviceFlow={github.deviceFlow}
          api={api}
          opener={() => connect.current}
          onCancel={() => setEditing(undefined)}
          onChange={async () => {
            await onChange()
            setResults({})
            setEditing(undefined)
          }}
        />
      ) : null}
      {editing?.connection && (editing.action === 'rename' || editing.action === 'remove') ? (
        <ConnectionEdit
          connection={editing.connection}
          remove={editing.action === 'remove'}
          api={api}
          onCancel={() => setEditing(undefined)}
          onSave={async () => {
            await onChange()
            setResults({})
            setEditing(undefined)
          }}
          onFailure={onFailure}
        />
      ) : null}
    </div>
  )
}

function ConnectionEdit({
  connection,
  remove,
  api,
  onCancel,
  onSave,
  onFailure,
}: {
  connection: GithubLink
  remove: boolean
  api: GithubApi
  onCancel: () => void
  onSave: () => Promise<void>
  onFailure: (message: string) => void
}) {
  const [name, setName] = useState(connection.name)
  const [busy, setBusy] = useState(false)
  const [failure, setFailure] = useState<string>()
  return (
    <Modal
      title={remove ? `Remove ${connection.name}?` : 'Rename connection'}
      onCancel={onCancel}
      sealed={busy}
      footer={
        <>
          <button type="button" className="btn" disabled={busy} onClick={onCancel}>
            Cancel
          </button>
          <button
            type="button"
            className={remove ? 'btn btn-danger' : 'btn btn-primary'}
            disabled={busy || (!remove && name.trim() === '')}
            onClick={() => {
              setBusy(true)
              void (
                remove
                  ? api.unlinkGithub(connection.id)
                  : api.renameGithub(connection.id, name.trim())
              )
                .then(onSave)
                .catch((error: Error) => {
                  setFailure(error.message)
                  onFailure(error.message)
                })
                .finally(() => setBusy(false))
            }}
          >
            {remove ? 'Remove' : 'Save'}
          </button>
        </>
      }
    >
      {remove ? null : (
        <Input
          aria-label="Connection name"
          placeholder="Connection name"
          value={name}
          onChange={(event) => setName(event.target.value)}
        />
      )}
      {failure ? (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      ) : null}
    </Modal>
  )
}

/** How long a finished flow's message stays up before the panel resets. */
const settle = 4000

type Way = 'authorize' | 'token'

/**
 * The two ways in, under one title. The body holds what each way needs — the
 * explanation and then the code, or the token field — and the footer holds
 * the one action, which follows the way: Authorize on GitHub, then Waiting
 * for GitHub while the hub asks, or Link GitHub.
 */
function ConnectDialog({
  connection,
  deviceFlow,
  api,
  opener,
  onCancel,
  onChange,
}: {
  connection?: GithubLink
  deviceFlow: boolean
  api: GithubApi
  opener: () => HTMLElement | null
  onCancel: () => void
  onChange: () => Promise<unknown>
}) {
  const [way, setWay] = useState<Way>(
    connection
      ? connection.kind === 'pat'
        ? 'token'
        : 'authorize'
      : deviceFlow
        ? 'authorize'
        : 'token',
  )
  const [name, setName] = useState('')
  const cancelled = useRef(false)
  const [started, setStarted] = useState<DeviceStart>()
  const [starting, setStarting] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [over, setOver] = useState<'expired' | 'denied'>()
  // Whether GitHub has said yes and the dialog is waiting for the hub to be
  // asked again. Without it the body would snap back to its own first state
  // for the length of that round trip, which is the wrong thing to show
  // somebody who has just succeeded.
  const [done, setDone] = useState(false)
  const [token, setToken] = useState('')
  const [linking, setLinking] = useState(false)
  // What went wrong, said inside the dialog: the screen's own alert is behind
  // the backdrop while this is open.
  const [failure, setFailure] = useState<string>()

  // The polling. It lives in an effect rather than beside the button because
  // what keeps it going is the code being on the screen: anything that takes it
  // off — finishing, expiring, the operator leaving — should stop it, and that
  // is what a cleanup already means.
  useEffect(() => {
    // Starting also covers cancellation; no poll may finish a flow being cancelled.
    if (started === undefined || starting) return

    let stopped = false
    let timer: ReturnType<typeof setTimeout>
    // The pace, which starts as GitHub's and widens if it asks. Held here
    // rather than read off each answer so that the retry after a failure keeps
    // whatever `slow_down` last established instead of resetting it.
    let interval = started.interval

    const ask = () => {
      void api
        .pollDeviceFlow()
        .then((answer) => {
          // Ignore a poll from before cancellation, including before effect cleanup.
          if (stopped || cancelled.current) return

          // A poll that lands clears what an earlier one that did not left behind.
          setFailure(undefined)
          switch (answer.state) {
            case 'pending':
              // The hub's interval, not this component's: `slow_down` widens it
              // mid-flow and the hub is the one that hears about it.
              interval = answer.interval ?? interval
              timer = setTimeout(ask, interval * 1000)

              return
            case 'linked':
              setDone(true)
              void onChange().catch((error: Error) => setFailure(error.message))

              return
            default:
              setStarted(undefined)
              setOver(answer.state)
          }
        })
        .catch((error: Error) => {
          if (stopped || cancelled.current) return

          setFailure(error.message)

          // A flow the hub is no longer holding is over, and no amount of
          // asking brings it back. It is a 409 after the hub restarted —
          // the pending flow is in memory — or a 401 after the session went.
          if (error instanceof ApiError && (error.status === 409 || error.status === 401)) {
            setStarted(undefined)

            return
          }

          // Anything else is a hub that could not be reached, which is not a
          // flow to abandon: the code on the screen is still good and the next
          // poll may well land.
          timer = setTimeout(ask, interval * 1000)
        })
    }

    timer = setTimeout(ask, interval * 1000)

    return () => {
      stopped = true
      clearTimeout(timer)
    }
  }, [api, started, starting, onChange])

  // The message a finished flow leaves behind clears itself, and the timer that
  // does it is owned by an effect so that closing the dialog takes it too.
  useEffect(() => {
    if (over === undefined) return

    const timer = setTimeout(() => setOver(undefined), settle)

    return () => clearTimeout(timer)
  }, [over])

  const waiting = started !== undefined || done
  const action =
    way === 'token' ? (
      <button
        type="button"
        className="btn btn-primary"
        disabled={token.trim() === '' || linking}
        onClick={() => {
          setLinking(true)
          setFailure(undefined)
          void (
            connection
              ? api.replaceGithub(connection.id, token.trim())
              : api.linkGithub(token.trim(), name.trim() || undefined)
          )
            .then(() => {
              setToken('')
              return onChange()
            })
            .catch((error: Error) => setFailure(error.message))
            .finally(() => setLinking(false))
        }}
      >
        Link GitHub
      </button>
    ) : (
      <button
        type="button"
        className="btn btn-primary"
        disabled={!deviceFlow || starting || waiting || conflict}
        onClick={() => {
          setStarting(true)
          setOver(undefined)
          setFailure(undefined)
          void api
            .startDeviceFlow(
              connection ? { id: connection.id } : { name: name.trim() || undefined },
            )
            .then(async (result) => {
              setStarted(result)
              // A start response can arrive after Cancel; release only this dialog's flow.
              if (cancelled.current) {
                await api.cancelDeviceFlow()
                onCancel()
                return
              }
            })
            .catch((error: Error) => {
              cancelled.current = false
              // A reloaded page has no local code for the hub's pending flow.
              // Cancelling that flow requires an explicit operator action.
              setConflict(error instanceof ApiError && error.status === 409)
              setFailure(error.message)
            })
            .finally(() => setStarting(false))
        }}
      >
        {waiting ? 'Waiting for GitHub…' : 'Authorize on GitHub'}
      </button>
    )

  const cancel = () => {
    // Keep the dialog mounted until its pending flow has been cancelled so a
    // late response cannot cancel a newly opened dialog's authorization.
    cancelled.current = true
    if (starting) return
    if (started !== undefined) {
      setStarting(true)
      void api
        .cancelDeviceFlow()
        .then(onCancel)
        .catch((error: Error) => {
          cancelled.current = false
          setFailure(error.message)
        })
        .finally(() => setStarting(false))
    } else onCancel()
  }

  return (
    <Modal
      title={
        connection
          ? connection.kind === 'pat'
            ? 'Replace token'
            : 'Re-authorize'
          : 'Add GitHub connection'
      }
      opener={opener}
      sealed={linking || (conflict && starting)}
      onCancel={cancel}
      footer={
        <>
          <button
            type="button"
            className="btn"
            disabled={linking || (starting && (cancelled.current || conflict))}
            onClick={cancel}
          >
            Cancel
          </button>
          {conflict ? (
            <button
              type="button"
              className="btn"
              disabled={starting}
              onClick={() => {
                setStarting(true)
                void api
                  .cancelDeviceFlow()
                  .then(() => {
                    setConflict(false)
                    setFailure(undefined)
                  })
                  .catch((error: Error) => setFailure(error.message))
                  .finally(() => setStarting(false))
              }}
            >
              Cancel authorization
            </button>
          ) : null}
          {action}
        </>
      }
    >
      {!connection ? (
        <div className="mb-3">
          <Input
            aria-label="Connection name"
            placeholder="Connection name"
            value={name}
            disabled={waiting || starting || linking}
            onChange={(event) => setName(event.target.value)}
          />
        </div>
      ) : null}
      <Tabs.Root
        value={way}
        onValueChange={(next) => {
          // The way is settled once a code is out: the code on the screen is
          // what the hub is polling for, and a tab that hid it would leave the
          // footer waiting for something the operator can no longer see.
          if (!waiting) setWay(next as Way)
        }}
        className="grid gap-4"
      >
        <Tabs.List
          aria-label="Ways to connect"
          className={connection ? 'hidden' : 'flex gap-1 border-b border-line'}
        >
          {(
            [
              ['authorize', 'Authorize'],
              ['token', 'Paste a token'],
            ] as const
          ).map(([value, label]) => (
            <Tabs.Tab key={value} value={value} disabled={waiting && value !== way} className={TAB}>
              {label}
            </Tabs.Tab>
          ))}
        </Tabs.List>
        <Tabs.Panel value="authorize" className="grid gap-4">
          {!deviceFlow ? (
            <div className="grid gap-2">
              <code className="w-fit rounded-md bg-paper px-2 py-1 font-mono text-2xs text-ink-2">
                DISTRIBUTED_GITHUB_CLIENT_ID=&lt;client-id&gt;
              </code>
              <a
                href={docsUrl('github-account.md')}
                target="_blank"
                rel="noreferrer"
                className="w-fit font-mono text-2xs text-link hover:text-accent-deep"
              >
                docs/github-account.md
              </a>
            </div>
          ) : done ? (
            <p className="text-sm text-ink-3">Authorized</p>
          ) : started !== undefined ? (
            <>
              <p className="max-w-md text-sm text-ink-3 text-pretty">
                {/*
                  A plain link. In a browser it opens a tab; in the desktop
                  window it is the same bundle and the same markup, and the
                  operator can as easily type the address into a phone.
                */}
                <a
                  href={started.verificationUri}
                  target="_blank"
                  rel="noreferrer"
                  className="text-ink underline"
                >
                  {started.verificationUri}
                </a>
              </p>
              <UserCode code={started.userCode} />
            </>
          ) : (
            <>
              {over === 'expired' ? (
                <p role="alert" className="text-xs text-bad-ink">
                  That code expired. Start again.
                </p>
              ) : null}
              {over === 'denied' ? (
                <p role="alert" className="text-xs text-bad-ink">
                  That request was declined on GitHub.
                </p>
              ) : null}
            </>
          )}
        </Tabs.Panel>
        <Tabs.Panel value="token" className="grid gap-4">
          <Field control label="Token">
            <Input
              value={token}
              onChange={(event) => setToken(event.target.value)}
              type="password"
              placeholder="ghp_…"
              aria-label="GitHub token"
              disabled={linking}
            />
          </Field>
        </Tabs.Panel>
      </Tabs.Root>
      {failure === undefined ? null : (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      )}
    </Modal>
  )
}

/**
 * The code, large enough to read off one screen while typing it into another.
 *
 * Copying is offered rather than assumed: `navigator.clipboard` needs a secure
 * context, and this app is served over plain HTTP often enough that a button
 * which silently does nothing would be worse than no button. Selecting the text
 * works everywhere, so that is the floor and copying is the bonus.
 *
 * In the desktop shell the write goes through its narrow preload bridge, the
 * same path terminal copies use.
 */
function UserCode({ code }: { code: string }) {
  const [copied, setCopied] = useState(false)
  const canCopy =
    inDesktopShell() || (typeof navigator !== 'undefined' && navigator.clipboard !== undefined)

  // "Copied" goes away on its own, and the timer that does it belongs to an
  // effect: this component is unmounted the moment the flow finishes, which is
  // well within the two seconds.
  useEffect(() => {
    if (!copied) return

    const timer = setTimeout(() => setCopied(false), 2000)

    return () => clearTimeout(timer)
  }, [copied])

  return (
    <div className="flex flex-wrap items-center gap-3">
      <output className="select-all font-mono text-2xl tracking-[0.2em] text-ink">{code}</output>
      {canCopy ? (
        <button
          type="button"
          className="btn"
          onClick={() => {
            void chooseClipboard()(code)
              .then(() => setCopied(true))
              // A refused clipboard is not worth a message: the code is on the
              // screen and can be selected.
              .catch(() => undefined)
          }}
        >
          {copied ? 'Copied' : 'Copy'}
        </button>
      ) : null}
    </div>
  )
}
