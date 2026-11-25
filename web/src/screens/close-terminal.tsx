import { chooseClipboard } from '../ui/clipboard.ts'
import { number } from '../ui/format.ts'
import { Modal } from '../ui/kit.tsx'
import { type CloseTrouble, isGuard, isRetryable, pidList, treeRows } from '../ui/terminal-close.ts'

/**
 * Closing a terminal that still has work in it.
 *
 * One dialog with four states, and it does not move between them: it opens when
 * the node refuses the close, stays put while the kill runs, and either
 * disappears because the tree is gone or becomes the report of what would not
 * die. A close that worked says nothing — the tab is gone, which is what was
 * asked for.
 *
 * Nothing here offers to undo. SIGKILL has none, and a button that implied one
 * would be lying about a build that is already over.
 */

/** A close the operator has been asked about, and where it has got to. */
export interface Closing {
  /** The topic it belongs to, carried so the answer does not depend on what is selected. */
  topicId: string
  terminalId: string
  /** What the tab is called, so the dialog names the shell it is about. */
  label: string
  trouble: CloseTrouble
  /** The kill is running: the answer has been given and cannot be called back. */
  working: boolean
}

export function CloseTerminal({
  closing,
  onCancel,
  onConfirm,
  opener,
}: {
  closing: Closing
  onCancel: () => void
  /** Close it anyway. The same call again, with the operator's answer on it. */
  onConfirm: () => void
  opener?: React.ComponentProps<typeof Modal>['opener']
}) {
  const { trouble, working } = closing
  const rows = treeRows(trouble.processes)
  const guard = isGuard(trouble)

  return (
    <Modal
      opener={opener}
      title={title(closing)}
      subtitle={
        closing.label === '' ? closing.terminalId : `${closing.terminalId} · ${closing.label}`
      }
      // A question with nothing behind it: what it offers to do cannot be
      // undone, and a misplaced click is how somebody dismisses a question they
      // had not read. Escape still answers it, up until the kill starts.
      insists
      onCancel={() => {
        // While the kill is running there is no answer left to give. Dismissing
        // would hide an outcome nobody else is going to report — including the
        // processes that survived, which are nameable here and nowhere else.
        if (!working) onCancel()
      }}
      footer={footer(closing, onCancel, onConfirm)}
    >
      <p className="text-sm text-ink-2">{lede(closing)}</p>

      {rows.length === 0 ? null : (
        <ul
          className="grid gap-0.5 overflow-x-auto rounded-md border border-line bg-wash-1 p-2.5
          font-mono text-2xs whitespace-pre text-ink-2"
        >
          {rows.map((row) => (
            <li key={row.process.pid}>
              <span className="text-faint">{lead(row.depth, row.last)}</span>
              {row.process.command === ''
                ? 'a process that no longer names itself'
                : row.process.command}
              <span className="text-faint"> {row.process.pid}</span>
            </li>
          ))}
        </ul>
      )}

      {guard ? (
        <p className="font-mono text-2xs text-faint">
          {rows.length === 1 ? '1 process' : `${number(rows.length)} processes`} under the shell
        </p>
      ) : null}
    </Modal>
  )
}

/** What the dialog is called, which is a different question in each state. */
function title(closing: Closing): string {
  if (closing.working) return 'Stopping the processes…'

  switch (closing.trouble.kind) {
    case 'busy':
      return 'Close this terminal?'
    case 'unsignalled':
      return 'Nothing was stopped'
    case 'survivors':
      return `${counted(closing.trouble.processes.length, 'process', 'processes')} would not stop`
    default:
      return 'The terminal was not closed'
  }
}

/** The sentence above the list. */
function lede(closing: Closing): string {
  if (closing.working) return 'Waiting for the machine to confirm every one of them has gone.'

  switch (closing.trouble.kind) {
    case 'busy':
      return 'These are running in it. Closing stops all of them, and nothing brings them back.'
    case 'unsignalled':
      return (
        'The node could not read its process table, so nothing was signalled — the shell and ' +
        'everything under it are still running.'
      )
    case 'survivors':
      return (
        'The terminal is closed. These are still running and are no longer attached to ' +
        'anything on that machine.'
      )
    default:
      return closing.trouble.message
  }
}

/**
 * The buttons, which are what each state actually asks for.
 *
 * `survivors` is the one with no way forward and says so: the shell is gone, so
 * there is no terminal left to close, and the pids are what the operator needs
 * to go and deal with them.
 */
function footer(closing: Closing, onCancel: () => void, onConfirm: () => void) {
  if (closing.working) {
    return (
      <>
        <button type="button" className="btn" disabled>
          Cancel
        </button>
        <button type="button" className="btn btn-danger" disabled>
          Stopping…
        </button>
      </>
    )
  }

  if (isGuard(closing.trouble)) {
    return (
      <>
        <button type="button" className="btn" onClick={onCancel}>
          Cancel
        </button>
        <button type="button" className="btn btn-danger" onClick={onConfirm}>
          Close and stop them
        </button>
      </>
    )
  }

  return (
    <>
      {closing.trouble.processes.length === 0 ? null : (
        <button
          type="button"
          className="btn"
          onClick={() => {
            void chooseClipboard()(pidList(closing.trouble.processes))
          }}
        >
          Copy pids
        </button>
      )}
      <button type="button" className="btn" onClick={onCancel}>
        Dismiss
      </button>
      {isRetryable(closing.trouble) ? (
        <button type="button" className="btn btn-danger" onClick={onConfirm}>
          Try again
        </button>
      ) : null}
    </>
  )
}

/** The `├─` and `└─` at the front of a row, indented to its depth. */
function lead(depth: number, last: boolean): string {
  return '   '.repeat(depth) + (last ? '└─ ' : '├─ ')
}

function counted(many: number, one: string, more: string): string {
  return `${number(many)} ${many === 1 ? one : more}`
}
