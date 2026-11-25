import { openOthers, openProject, projectsTab } from './projects.ts'
import { NODE, NODE_WITH_NOWHERE_TO_WORK, NODE_WITHOUT_CHECKOUT } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const REPO = 'acme/payments-api'
const UNCHECKED = 'acme/ledger'

function fleetOf(
  page: Page,
): Promise<{ name: string; health?: { sandbox: { reason: string } } }[]> {
  return page
    .waitForResponse((answer) => new URL(answer.url()).pathname.endsWith('/api/nodes'))
    .then((answer) => answer.json())
}

test('opens a project from the folded section and comes back', async ({ page }) => {
  await page.goto(APP)
  await openProject(page, REPO)
  await expect(projectsTab(page)).toHaveAttribute('aria-current', 'true')
  await page.getByRole('button', { name: '← Projects' }).click()
  await expect(page.getByRole('main', { name: 'Projects' })).toBeVisible()
  await openOthers(page)
  await expect(page.getByRole('button', { name: REPO, exact: true })).toBeVisible()
})

test('asks each connected node about readiness without checking out the project', async ({
  page,
}) => {
  const fleet = fleetOf(page)
  await page.goto(APP)
  await openProject(page, UNCHECKED)
  const readiness = page.getByRole('region', { name: 'Readiness' })
  for (const node of [NODE, NODE_WITHOUT_CHECKOUT, NODE_WITH_NOWHERE_TO_WORK]) {
    await expect(readiness.getByRole('row').filter({ hasText: node })).toHaveCount(1)
  }
  const row = readiness.getByRole('row').filter({ hasText: NODE })
  await expect(row).toContainText('not checked out')
  const reason = (await fleet).find((node) => node.name === NODE)?.health?.sandbox.reason ?? ''
  expect(reason).not.toBe('')
  await expect(row).toContainText(reason)
})

test('allows a denied destination through the hub project config', async ({ page }) => {
  const writes: { hosts: string[] }[] = []
  let reads = 0
  await page.route('**/api/project-denials/**', (route) => {
    reads++
    return route.fulfill({
      json: {
        destinations: [
          {
            direction: 'egress',
            protocol: 'tcp',
            peerKind: 'address',
            peer: '203.0.113.4',
            port: '443',
            hostname: 'registry.npmjs.org',
            packets: 7,
            topics: 2,
            firstSeen: '2026-08-20T09:00:00Z',
            lastSeen: '2026-08-24T09:00:00Z',
            allow: 'registry.npmjs.org:443',
          },
        ],
      },
    })
  })
  await page.route('**/api/project-config/*/allow', (route) => {
    writes.push(route.request().postDataJSON() as { hosts: string[] })
    return route.fulfill({
      json: {
        yaml: 'network:\n  allow: [registry.npmjs.org:443]\n',
        generation: 1,
        present: true,
        dockerfile: '',
        dockerfileEnabled: false,
      },
    })
  })
  await page.goto(APP)
  await openProject(page, REPO)
  const denials = page.getByRole('region', { name: 'Denied destinations' })
  await expect(denials.getByText('registry.npmjs.org:443', { exact: false })).toBeVisible()
  const before = reads
  await denials.getByRole('button', { name: 'Allow registry.npmjs.org:443' }).click()
  await expect.poll(() => writes.length).toBe(1)
  expect(writes).toEqual([{ hosts: ['registry.npmjs.org:443'] }])
  await expect.poll(() => reads).toBeGreaterThan(before)
})
