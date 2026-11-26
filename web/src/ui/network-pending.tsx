/**
 * The status line a topic dashboard card shows while the topic's network
 * changes wait for a restart: the Vault card and the Fleet card, and the Fleet
 * access dialog.
 */
export function NetworkPending() {
  return (
    <p role="status" className="mt-2 font-mono text-2xs text-waiting-ink">
      Network changes pending · restart to apply
    </p>
  )
}
