import type { ComponentProps, ReactNode } from 'react'

/**
 * One card on the topic dashboard: a heading on the left, one control slot on
 * the right, and whatever the card is about under both.
 *
 * Every card on that screen is this one — the storage cards and the integration
 * cards each had their own before, and the three drifted apart in their
 * headings, their padding and what was allowed in the corner. The heading is a
 * node so that a card whose subject is a thing to turn on can put the switch
 * there and say it once, and `action` is where the `⋯` menu goes.
 *
 * `name` is the accessible name of both the section and the heading: a switch
 * in the heading would otherwise name the card after whatever the switch is
 * called this second.
 */
export function Card({
  className,
  name,
  title,
  action,
  children,
  ...rest
}: {
  className: string
  name: string
  /** The heading's contents; the name itself when there is nothing more to it. */
  title?: ReactNode
  action?: ReactNode
  children?: ReactNode
} & Omit<ComponentProps<'section'>, 'className' | 'children' | 'aria-label' | 'title'>) {
  return (
    <section
      // The rest land on the section, which is where a card's own state is
      // read: the network summary tints itself while a denial is recent, and a
      // wrapper around the card could not paint the card it wraps.
      {...rest}
      aria-label={name}
      className={`${className} w-full min-w-0 rounded-xl border border-line bg-card p-4 shadow-sm`}
    >
      <h2
        aria-label={name}
        className="mb-3 flex flex-wrap items-center justify-between gap-3 text-sm font-medium"
      >
        {title ?? name}
        {action}
      </h2>
      {children}
    </section>
  )
}
