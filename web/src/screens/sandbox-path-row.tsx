import { useEffect, useState } from 'react'

import type { NodeView } from '../api/types.ts'
import { canCopy, copyText } from '../ui/copy.ts'
import { IconButton } from '../ui/kit.tsx'
import { machineName } from '../ui/machines.ts'
import { Row } from '../ui/settings-row.tsx'

/**
 * One machine's last-reported sandbox directory, under the switch it belongs
 * to: the runtime log root under Logging, the instrumentation directory under
 * Instrumentation.
 */
export function SandboxPathRow({ node, path }: { node: NodeView; path: string }) {
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), 2000)
    return () => clearTimeout(timer)
  }, [copied])

  return (
    <Row
      sub
      dot={node.connected ? 'running' : 'idle'}
      line={
        <>
          {machineName(node)}
          {node.connected ? null : <span className="text-faint"> · away, last reported</span>}
        </>
      }
      note={<code className="select-all break-all">{path}</code>}
      actions={
        canCopy() ? (
          <IconButton
            label={copied ? 'Copied' : 'Copy path'}
            onClick={() => {
              void copyText(path)
                .then(() => setCopied(true))
                .catch(() => undefined)
            }}
          >
            {copied ? '✓' : '⧉'}
          </IconButton>
        ) : null
      }
    />
  )
}
