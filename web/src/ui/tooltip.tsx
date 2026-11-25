import { Tooltip as BaseTooltip } from '@base-ui/react/tooltip'
import type { ReactElement, ReactNode } from 'react'

/** A visual label attached to the caller's existing element. */
export function Tooltip({ content, children }: { content: ReactNode; children: ReactElement }) {
  return (
    // Tooltips must not stay open over sibling controls or intercept their pointer events.
    <BaseTooltip.Root disableHoverablePopup>
      <BaseTooltip.Trigger render={children} />
      <BaseTooltip.Portal>
        {/* Above a modal's z-50 and a select's z-[70]: a tooltip on a control inside a dialog must show. */}
        <BaseTooltip.Positioner className="pointer-events-none z-[80]">
          <BaseTooltip.Popup
            role="tooltip"
            className="max-w-72 rounded-lg border border-line bg-card px-2 py-1 font-mono text-2xs
              wrap-break-word text-ink-2 shadow-lg"
          >
            {content}
          </BaseTooltip.Popup>
        </BaseTooltip.Positioner>
      </BaseTooltip.Portal>
    </BaseTooltip.Root>
  )
}
