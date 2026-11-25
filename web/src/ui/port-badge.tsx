import { NamedIcon } from './file-icons/icon.tsx'

/**
 * What holds a listening port, as a pill: a container, a runtime, a server or
 * a program by its own name. The colour follows `data-kind` — a container
 * blue, each runtime its own, servers and anything unknown neutral.
 */
export function PortBadge({ badge }: { badge: { kind: string; label: string; icon: string } }) {
  return (
    <span className="port-badge" data-kind={badge.kind === 'runtime' ? badge.label : badge.kind}>
      <NamedIcon icon={badge.icon} />
      {badge.label}
    </span>
  )
}
