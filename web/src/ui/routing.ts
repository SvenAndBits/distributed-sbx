import type { Overview } from '../api/types.ts'
import type { RememberedSelection } from './view-memory.ts'

/** The address the app answers to: the screen `#fleet`. */
export type Addressed = 'fleet'

const addressed: string[] = ['fleet']

/** Whether this screen has an address of its own. */
export function hasAddress(screen: string): screen is Addressed {
  return addressed.includes(screen)
}

/**
 * The screen a hash names, and the one it leaves alone: a hash nobody here
 * owns keeps the operator where they are, unless where they are was a screen
 * that hash no longer names.
 */
export function screenFromHash<Screen extends string>(
  hash: string,
  current: Screen,
  home: Screen,
): Screen {
  for (const screen of addressed) {
    if (hash.startsWith(`#${screen}`)) return screen as Screen
  }

  return hasAddress(current) ? home : current
}

/**
 * The address to remember for a screen that has one: the hash without its
 * `#`. A hash that names another screen leaves the screen's own bare address.
 */
export function rememberedAddress(screen: Addressed, hash: string): string {
  const [path = '', query = ''] = hash.replace(/^#/, '').split('?')
  if (path !== screen) return screen

  return query === '' ? screen : `${screen}?${query}`
}

/** What a remembered selection selects on the fleet as it is now: undefined once the topic is gone. */
export function restoredSelection(
  overview: Overview,
  remembered: RememberedSelection,
): RememberedSelection | undefined {
  const { nodeId, topicId } = remembered
  const view = overview.topics.find((one) => one.nodeId === nodeId && one.topic.id === topicId)

  return view === undefined ? undefined : { nodeId, topicId }
}
