import { Select as BaseSelect } from '@base-ui/react/select'
import { HeldInDialog } from './kit.tsx'

/**
 * One choice among a short list of names, as a button that opens a list.
 *
 * The behaviour is Base UI's — where the popup lands, what the arrow keys do,
 * what closes it — for the reason every primitive here is: a `<select>`
 * cannot be styled and a hand-rolled list fails at the screen edge. What is
 * left here is the appearance, in one place, so that the next choice on the
 * settings screen cannot drift from the SSH key choices that had it first.
 */
export function Select<T extends string>({
  label,
  items,
  value,
  disabled = false,
  onChange,
  className = '',
}: {
  /** What a screen reader calls the control. */
  label: string
  items: { value: T; label: string }[]
  value: T
  disabled?: boolean
  onChange: (value: T) => void
  /** Appended to the trigger, for a caller that sets its width. */
  className?: string
}) {
  return (
    <BaseSelect.Root
      items={items}
      value={value}
      disabled={disabled}
      onValueChange={(next) => {
        if (next !== null) onChange(next)
      }}
    >
      <BaseSelect.Trigger aria-label={label} className={`btn justify-between ${className}`}>
        <BaseSelect.Value />
        <BaseSelect.Icon className="text-dim">▾</BaseSelect.Icon>
      </BaseSelect.Trigger>
      <BaseSelect.Portal>
        {/*
          Above a modal's z-50: the image version is chosen inside the new-topic
          dialog and the change-image dialog, and a list under the modal's inert
          overlay can be seen but not clicked.
        */}
        <BaseSelect.Positioner sideOffset={4} alignItemWithTrigger={false} className="z-[70]">
          {/*
            Never narrower than the trigger it came from — a list that opens
            half the width of the control it belongs to reads as a different
            control. The 12rem floor under it is for the other direction: the
            log level and the SSH keys have triggers narrower than their own
            longest option.
          */}
          <BaseSelect.Popup className="max-h-72 min-w-[max(12rem,var(--anchor-width,0px))] max-w-[calc(100vw-3rem)] overflow-auto rounded-lg border border-line bg-card p-1 shadow-lg outline-none">
            <HeldInDialog />
            <BaseSelect.List>
              {items.map((option) => (
                <BaseSelect.Item
                  key={option.value}
                  value={option.value}
                  className="flex items-center gap-2 rounded px-2 py-1.5 text-xs outline-none data-highlighted:bg-wash"
                >
                  <BaseSelect.ItemIndicator>✓</BaseSelect.ItemIndicator>
                  <BaseSelect.ItemText>{option.label}</BaseSelect.ItemText>
                </BaseSelect.Item>
              ))}
            </BaseSelect.List>
          </BaseSelect.Popup>
        </BaseSelect.Positioner>
      </BaseSelect.Portal>
    </BaseSelect.Root>
  )
}
