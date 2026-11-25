import { number } from './format.ts'
import { Modal } from './kit.tsx'
import { Tooltip } from './tooltip.tsx'

/**
 * The known-domain groups a denied destination belongs to, one badge each.
 * The tooltip names the rule Allow would write, which for a wildcard entry is
 * a whole domain rather than the one name that was denied.
 */
export function KnownGroups({ groups, rule }: { groups?: string[]; rule?: string }) {
  if (groups === undefined || groups.length === 0) return null

  return groups.map((group) =>
    rule ? (
      // The badge itself is the trigger, so Base UI's props land on a DOM element.
      <Tooltip key={group} content={rule}>
        <span className={BADGE}>{group}</span>
      </Tooltip>
    ) : (
      <span key={group} className={BADGE}>
        {group}
      </span>
    ),
  )
}

const BADGE =
  'inline-flex rounded-full border border-current bg-category-blue-wash px-1.5 py-px font-mono text-2xs leading-tight text-category-blue'

/** One rule the batch writes: the destinations it lets through, under its first group. */
export interface KnownRule {
  rule: string
  group: string
  hosts: string[]
}

/**
 * The rules a list of denials would write for its known domains, one per rule:
 * a wildcard entry covers every denied name under it.
 */
export function knownRules(
  denials: { allow?: string; known?: string[]; hostname: string; peer: string }[],
): KnownRule[] {
  const rules = new Map<string, KnownRule>()
  for (const denial of denials) {
    const group = denial.known?.[0]
    if (denial.allow === undefined || group === undefined) continue
    const host = denial.hostname || denial.peer
    const known = rules.get(denial.allow)
    if (known === undefined) {
      rules.set(denial.allow, { rule: denial.allow, group, hosts: [host] })
    } else if (!known.hosts.includes(host)) {
      known.hosts.push(host)
    }
  }
  return [...rules.values()]
}

/** "N known domains", the count the batch button and its dialog agree on. */
export function knownCount(count: number): string {
  return `${number(count)} known domain${count === 1 ? '' : 's'}`
}

/** The confirmation before a batch: every rule it writes, grouped. */
export function AllowKnownDialog({
  rules,
  subtitle,
  disabled,
  onCancel,
  onAllow,
}: {
  rules: KnownRule[]
  subtitle: string
  disabled: boolean
  onCancel: () => void
  onAllow: () => void
}) {
  const groups = new Map<string, KnownRule[]>()
  for (const rule of rules) groups.set(rule.group, [...(groups.get(rule.group) ?? []), rule])

  return (
    <Modal
      title="Allow known domains"
      subtitle={subtitle}
      onCancel={onCancel}
      footer={
        <>
          <button type="button" className="btn" onClick={onCancel}>
            Cancel
          </button>
          <button type="button" className="btn btn-primary" disabled={disabled} onClick={onAllow}>
            Allow {knownCount(rules.length)}
          </button>
        </>
      }
    >
      {[...groups].map(([group, list]) => (
        <section key={group} aria-label={group}>
          <h3 className="mb-1.5 text-xs font-medium">{group}</h3>
          <ul className="grid gap-1">
            {list.map((known) => (
              <li
                key={known.rule}
                className="flex flex-wrap gap-x-2 font-mono text-xs break-all text-ink-2"
              >
                {known.rule}
                {/* A suffix rule says which denied names it covers; an exact one is its name. */}
                {known.rule.split(':')[0]?.startsWith('.') ? (
                  <span className="text-2xs text-faint">{known.hosts.join(', ')}</span>
                ) : null}
              </li>
            ))}
          </ul>
        </section>
      ))}
    </Modal>
  )
}
