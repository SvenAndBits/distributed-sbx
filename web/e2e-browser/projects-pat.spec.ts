import { openProject } from './projects.ts'
import { GITHUB_LOGIN } from './setup.ts'
import { expect, type Page, browserTest as test } from './test.ts'

/**
 * A project's per-repository access token, on the project's own page: stored,
 * validated on save, and shown as a capability rather than a secret. A valid
 * token is what turns sandbox support on for that repository.
 *
 * The token is validated on the hub against GitHub, which the run points at a
 * stub — but the stub answers `/user` with no scope header and 404s the
 * repository probe, so a real save would land a valid-but-powerless token and
 * never the capabilities this section is about. So the per-repository
 * credential routes are stubbed here, as a back end that is not the thing under
 * test. What is under test is the screen: that it
 * shows the last four, the token's kind, who it authenticates as, what it can
 * do, its expiry and its validity, and never the token.
 */

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''

const REPO = 'acme/payments-api'
const TOKEN = 'github_pat_the-operator-pasted-this'
const LAST4 = 'this'

/** The section the token lives in, so nothing here matches another section. */
const section = (page: Page) => page.getByRole('region', { name: 'GitHub token' })

test('stores a PAT and shows what validating it found', async ({ page }) => {
  // The credential store, owned by this test: a repo → status map the stubbed
  // routes read and write, so the GET after a save reflects the save.
  const stored = new Map<string, Record<string, unknown>>()

  await page.route('**/api/project-credentials/**', async (route) => {
    const path = new URL(route.request().url()).pathname
    const repo = decodeURIComponent(path.replace('/api/project-credentials/', ''))
    const method = route.request().method()

    if (method === 'PUT') {
      const status = {
        present: true,
        projectId: Number(repo),
        repo: REPO,
        login: GITHUB_LOGIN,
        last4: LAST4,
        kind: 'fine-grained',
        read: true,
        write: true,
        pr: true,
        // Far enough out that the section reads as valid rather than expiring,
        // which is a different word and a different colour.
        expiry: '2099-01-01T00:00:00Z',
        valid: true,
        updatedAt: '2026-08-12T09:00:00Z',
      }
      stored.set(repo, status)

      return route.fulfill({ json: status })
    }
    if (method === 'DELETE') {
      stored.delete(repo)

      return route.fulfill({ status: 204, body: '' })
    }

    // GET: what is stored, or the absent shape naming the repository.
    return route.fulfill({
      json: stored.get(repo) ?? {
        present: false,
        projectId: Number(repo),
        repo: REPO,
        login: '',
        last4: '',
        kind: '',
        read: false,
        write: false,
        pr: false,
        expiry: '',
        valid: false,
        updatedAt: '',
      },
    })
  })
  // An explicit format, so the expected text does not depend on the browser's locale.
  await page.addInitScript(() => {
    localStorage.setItem(
      'distributed.formats',
      JSON.stringify({ date: 'iso', time: 'h24', number: 'comma-dot' }),
    )
  })

  await page.goto(APP)
  await openProject(page, REPO)

  const token = section(page)

  // The precondition: no token is stored, so the section says so before a save
  // can be shown to change it.
  await expect(token).toContainText('none stored')

  await token.getByLabel('Personal access token').fill(TOKEN)
  await token.getByRole('button', { name: 'Save token' }).click()

  // Saved: what validating it found is on the page, in the section, with no
  // dialog anywhere — the last four, its kind, who it is, what it can do, when
  // it stops and that GitHub accepted it.
  //
  // The pill is matched exactly. `toContainText('valid')` would pass on
  // "validated", which is a label two lines below it, and on "invalid", which
  // is the opposite of what this asserts.
  await expect(token.getByText('valid', { exact: true })).toBeVisible()
  await expect(token).toContainText(`fine-grained · ${GITHUB_LOGIN} · ····${LAST4}`)
  await expect(token).toContainText('read, write, open pull requests')
  // Formatted in the page rather than in the runner: `when` uses the
  // browser's timezone, and the runner's need not be the browser's. The
  // format itself is pinned before the page loads.
  for (const moment of ['2099-01-01T00:00:00Z', '2026-08-12T09:00:00Z']) {
    const said = await page.evaluate((value) => {
      const at = new Date(value)
      const two = (n: number) => String(n).padStart(2, '0')
      // YYYY-MM-DD HH:mm:ss in the browser's timezone, which is what `when` uses.
      return `${at.getFullYear()}-${two(at.getMonth() + 1)}-${two(at.getDate())} ${two(at.getHours())}:${two(at.getMinutes())}:${two(at.getSeconds())}`
    }, moment)
    await expect(token).toContainText(said)
  }

  // Never shown back: the field is empty after the save, not seeded with the
  // stored token. Asserted on the field's value, since an input's value is not
  // page text and a body-text check would pass regardless.
  await expect(token.getByLabel('Personal access token')).toHaveValue('')
  await expect(page.locator('body')).not.toContainText(TOKEN)

  await token.getByRole('button', { name: 'Remove' }).click()
  await expect(token).toContainText('none stored')
})
