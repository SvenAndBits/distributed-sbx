import type { Page } from '@playwright/test'
import type { SandboxHealth } from '../src/api/protocol.ts'
import type { NodeView } from '../src/api/types.ts'

/**
 * The hub's overview, with the fixture's own answers written into it.
 *
 * The browser fixture's node has no fork runtime and no KVM, so every
 * sandboxed topic it is asked for really fails to prepare — and a failed
 * environment is a screen of its own, which is not what most of the suite is
 * about. A spec that wants the topic's ordinary screens says so here.
 *
 * One route per page holding a list of patches, rather than a route per
 * caller: Playwright runs the last handler registered and stops when it
 * fulfils, so a second caller's route would silently take the first one's
 * answer back out.
 */
interface OverviewAnswer {
  topics: {
    topic: { id: string; name: string }
    nodeAway?: boolean
    lifecycle?: unknown
    health?: SandboxHealth
  }[]
}

const patches = new WeakMap<Page, ((overview: OverviewAnswer) => void)[]>()

export async function patchOverview(
  page: Page,
  patch: (overview: OverviewAnswer) => void,
): Promise<void> {
  const registered = patches.get(page)
  if (registered !== undefined) {
    registered.push(patch)

    return
  }

  const mine = [patch]
  patches.set(page, mine)
  await page.route('**/api/overview', async (route) => {
    const answer = await route.fetch()
    const overview = (await answer.json()) as OverviewAnswer
    for (const apply of mine) apply(overview)
    await route.fulfill({ response: answer, json: overview })
  })
}

/** A ready environment, as the hub records one. */
export function readyLifecycle(topicId: string) {
  return {
    topicId,
    state: 'ready',
    generation: 1,
    revision: 4,
    profile: {},
    operation: { id: 'opn_ready', kind: 'prepare', status: 'succeeded', generation: 1 },
  }
}

/**
 * Reports every node as able to run sandboxes. The fixture's node has no VM
 * runtime, so it reports none, and a node that cannot run sandboxes can host
 * no topic: the New topic dialog lists it as unusable. A spec that creates a
 * topic scripts only this capability report; everything else stays real.
 */
export async function capableNodes(page: Page): Promise<void> {
  await page.route('**/api/nodes', async (route) => {
    const answer = await route.fetch()
    const body = (await answer.json()) as NodeView[]
    for (const node of body) {
      if (node.health) node.health.sandbox = { supported: true, healthy: true, reason: '' }
    }
    await route.fulfill({ response: answer, json: body })
  })
}
