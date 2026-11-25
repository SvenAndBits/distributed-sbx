import { useState } from 'react'
import type { HubConfigurationStatus } from '../api/types.ts'
import { number } from '../ui/format.ts'
import { Modal } from '../ui/kit.tsx'
import { Notice } from '../ui/notice.tsx'
import { Card, Row } from '../ui/settings-row.tsx'

/** A hub-wide condition, not a dismissible node report or browser-local toast. */
export function HubConfiguration({ status }: { status: HubConfigurationStatus | undefined }) {
  const [reviewing, setReviewing] = useState(false)
  const [copied, setCopied] = useState(false)
  const [failure, setFailure] = useState('')
  // Defend the operator from a warning after its underlying mismatch resolves.
  if (!status || status.differences.length === 0) return null
  const count = status.differences.length
  const command = 'distributed-doctor fix hubd.config.accepted'

  return (
    <>
      <Notice
        severity="warning"
        className="border-b border-line"
        label="Hub configuration mismatch"
      >
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <span className="font-mono text-2xs text-dim">hubd · configuration</span>
          <span>
            {number(count)} {count === 1 ? 'change' : 'changes'} pending · Accepted configuration in
            use
          </span>
          <button type="button" className="btn" onClick={() => setReviewing(true)}>
            Review changes
          </button>
        </div>
      </Notice>
      {reviewing ? (
        <Modal
          title="Pending hub configuration"
          wide
          onCancel={() => setReviewing(false)}
          footer={
            <button type="button" className="btn" onClick={() => setReviewing(false)}>
              Close
            </button>
          }
        >
          <Card>
            <div className="overflow-x-auto">
              <table className="w-full text-left text-xs">
                <thead>
                  <tr>
                    {['Setting', 'Accepted · in use', 'Desired'].map((label) => (
                      <th key={label} className="px-3 py-2 font-medium text-ink-3">
                        {label}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {status.differences.map((diff) => (
                    <tr key={diff.key} className="border-t border-line">
                      <th className="px-3 py-3 font-mono text-2xs font-medium">
                        {diff.key.replace('DISTRIBUTED_', '')}
                      </th>
                      <td className="px-3 py-3 font-mono break-all">{diff.accepted || '∅'}</td>
                      <td className="px-3 py-3 font-mono break-all text-waiting-ink">
                        {diff.desired || '∅'}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Row
              line={command}
              actions={
                <button
                  type="button"
                  className="btn"
                  onClick={async () => {
                    try {
                      await navigator.clipboard.writeText(command)
                      setCopied(true)
                      setFailure('')
                    } catch (error) {
                      setFailure(error instanceof Error ? error.message : String(error))
                    }
                  }}
                >
                  {copied ? 'Copied' : 'Copy command'}
                </button>
              }
            />
          </Card>
          <Notice severity="error">{failure}</Notice>
        </Modal>
      ) : null}
    </>
  )
}
