import { useState } from 'react'
import source from '../../../docs/vault-configuration.md?raw'
import { GuideDialog } from './guide-dialog.tsx'

/** The packaged reference works offline in both the browser and desktop hub. */
export function VaultGuide() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <button
        type="button"
        className="shrink-0 font-mono text-2xs text-link hover:underline"
        onClick={() => setOpen(true)}
      >
        Configure profiles ↗
      </button>
      {open ? (
        <GuideDialog
          title="Vault configuration guide"
          source={source}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </>
  )
}
