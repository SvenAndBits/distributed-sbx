import { cardBody, projectIdOf, projectPageSettled, projectsTab } from './projects.ts'
import { expect, type Page, browserTest as test } from './test.ts'

const APP = process.env.DISTRIBUTED_BROWSER_APP ?? ''
const HUB = process.env.DISTRIBUTED_BROWSER_HUB ?? ''
const BEARER = process.env.DISTRIBUTED_BROWSER_TOKEN ?? ''
const REPO = 'acme/ledger'
let PATH = ''
const FIRST =
  '# kept by the hub\nbuild: {dockerfile: containers/dev.Dockerfile}\nharnesses: [claude-code]\nnetwork:\n  allow: [example.com]\n'
const SECOND = 'network:\n  allow: [other.example.com]\n'
const RECIPE = 'FROM scratch\nCOPY payload /payload\n'
const headers = { authorization: `Bearer ${BEARER}` }
const screen = (page: Page) => page.getByRole('region', { name: 'Project configuration editor' })
const editor = (page: Page) =>
  screen(page).getByLabel('Project configuration YAML', { exact: true })
const recipe = (page: Page) => screen(page).getByLabel('Hub Dockerfile', { exact: true })

test.beforeEach(async ({ request }) => {
  const projectId = await projectIdOf(request, REPO)
  PATH = `/api/project-config/${projectId}`
  const starred = await request.put(`${HUB}/api/project-favorites/${projectId}`, { headers })
  expect(starred.ok()).toBe(true)
  const answer = await request.get(`${HUB}${PATH}`, { headers })
  expect(answer.ok()).toBe(true)
  expect(await answer.json()).toMatchObject({
    present: false,
    dockerfile: '',
    dockerfileEnabled: false,
  })
})

test.afterEach(async ({ request }) => {
  const answer = await request.get(`${HUB}${PATH}`, { headers })
  expect(answer.ok()).toBe(true)
  const config = (await answer.json()) as { generation: number; present: boolean }
  if (config.present) {
    const deleted = await request.delete(`${HUB}${PATH}`, {
      headers,
      data: { generation: config.generation },
    })
    expect(deleted.ok()).toBe(true)
  }
  const unstarred = await request.delete(
    `${HUB}/api/project-favorites/${await projectIdOf(request, REPO)}`,
    { headers },
  )
  expect(unstarred.ok()).toBe(true)
})

async function openEditor(page: Page): Promise<void> {
  await projectPageSettled(page, REPO)
  await page
    .getByRole('region', { name: 'Configuration' })
    .getByRole('button', { name: 'Edit' })
    .click()
  await expect(screen(page)).toBeVisible()
  await expect(editor(page)).toBeVisible()
  // Permanent hidden panel is already mounted, not constructed on first selection.
  await expect(recipe(page)).toHaveCount(1)
}
async function openProject(page: Page): Promise<void> {
  await projectsTab(page).click()
  await cardBody(page, REPO).click()
  await expect(page.getByRole('heading', { name: REPO })).toBeVisible()
}
async function expectYaml(page: Page, text: string): Promise<void> {
  await expect
    .poll(async () => (await editor(page).locator('.cm-line').allTextContents()).join('\n'))
    .toBe(text)
}
async function replaceYaml(page: Page, text: string): Promise<void> {
  await editor(page).click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.insertText(text)
  await expectYaml(page, text)
}
async function replaceRecipe(page: Page, text: string): Promise<void> {
  await screen(page).getByRole('tab', { name: 'Dockerfile', exact: true }).click()
  await recipe(page).click()
  await page.keyboard.press('ControlOrMeta+a')
  await page.keyboard.insertText(text)
}

test('edits, validates and deletes the atomic hub bundle while preserving editor history', async ({
  page,
  request,
}) => {
  await page.goto(APP)
  await openProject(page)
  await openEditor(page)
  await replaceYaml(page, 'network:\n  unknown: true\n')
  await expect(screen(page).getByRole('button', { name: 'Save', exact: true })).toBeDisabled()
  await expect(screen(page).getByRole('list', { name: 'Problems' })).toBeVisible()
  await replaceYaml(page, FIRST)
  await editor(page).getByText('allow', { exact: true }).hover()
  await expect(page.locator('.cm-tooltip-hover')).toContainText(
    'Egress allowlist. Everything not matched is denied.',
  )
  await replaceRecipe(page, RECIPE)
  await expect(screen(page)).toContainText('containers/dev.Dockerfile')
  await expect(screen(page)).toContainText('Not used')
  await screen(page).getByRole('switch', { name: 'Use hub Dockerfile' }).click()
  await expect(screen(page).getByRole('tab', { name: 'Dockerfile', exact: true })).toHaveAttribute(
    'aria-selected',
    'true',
  )
  const put = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === PATH && response.request().method() === 'PUT',
  )
  await recipe(page).focus()
  await page.keyboard.press('ControlOrMeta+s')
  expect((await put).ok()).toBe(true)
  await expect(screen(page).getByText('Unsaved', { exact: true })).toHaveCount(0)
  await expect(screen(page)).toBeVisible()
  const saved = await request.get(`${HUB}${PATH}`, { headers })
  expect(saved.ok()).toBe(true)
  expect(await saved.json()).toMatchObject({
    yaml: FIRST,
    dockerfile: RECIPE,
    dockerfileEnabled: true,
    present: true,
  })

  await screen(page).getByRole('tab', { name: 'sandbox.yaml', exact: true }).click()
  await expectYaml(page, FIRST)
  await screen(page).getByRole('tab', { name: 'Dockerfile', exact: true }).click()
  await recipe(page).click()
  await page.keyboard.press('ControlOrMeta+z')
  await expect(recipe(page)).not.toContainText('COPY payload')
  await page.keyboard.press('ControlOrMeta+Shift+z')
  await expect(recipe(page)).toContainText('COPY payload')
  await screen(page).getByRole('switch', { name: 'Use hub Dockerfile' }).click()
  await screen(page).getByRole('button', { name: 'Save', exact: true }).click()
  await expect(screen(page).getByText('Unsaved', { exact: true })).toHaveCount(0)
  const disabled = await request.get(`${HUB}${PATH}`, { headers })
  expect(disabled.ok()).toBe(true)
  expect(await disabled.json()).toMatchObject({ dockerfile: RECIPE, dockerfileEnabled: false })
  await screen(page).getByRole('button', { name: 'Configuration actions' }).click()
  await page.getByRole('menuitem', { name: 'Delete configuration' }).click()
  const deletion = page.getByRole('alertdialog', { name: 'Delete project configuration?' })
  await expect(deletion).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(screen(page).getByRole('button', { name: 'Configuration actions' })).toBeFocused()
  await screen(page).getByRole('button', { name: 'Configuration actions' }).click()
  await page.getByRole('menuitem', { name: 'Delete configuration' }).click()
  await deletion.getByRole('button', { name: 'Keep editing' }).click()
  await expect(screen(page).getByRole('button', { name: 'Configuration actions' })).toBeFocused()
  await screen(page).getByRole('button', { name: 'Configuration actions' }).click()
  await page.getByRole('menuitem', { name: 'Delete configuration' }).click()
  await page
    .getByRole('alertdialog', { name: 'Delete project configuration?' })
    .getByRole('button', { name: 'Delete configuration' })
    .click()
  await expect(editor(page)).toHaveText('')
  const removed = await request.get(`${HUB}${PATH}`, { headers })
  expect(removed.ok()).toBe(true)
  expect(await removed.json()).toMatchObject({
    yaml: '',
    dockerfile: '',
    dockerfileEnabled: false,
    present: false,
  })
})

test('a real concurrent bundle update preserves drafts and requires confirmation before reload', async ({
  page,
  request,
}) => {
  await page.goto(APP)
  await openProject(page)
  await openEditor(page)
  await replaceYaml(page, FIRST)
  await replaceRecipe(page, RECIPE)
  const current = await request.get(`${HUB}${PATH}`, { headers })
  expect(current.ok()).toBe(true)
  const { generation } = (await current.json()) as { generation: number }
  const changed = await request.put(`${HUB}${PATH}`, {
    headers,
    data: { yaml: SECOND, generation, dockerfile: 'FROM busybox\n', dockerfileEnabled: false },
  })
  expect(changed.ok()).toBe(true)
  const conflict = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === PATH && response.request().method() === 'PUT',
  )
  await screen(page).getByRole('button', { name: '← Project' }).click()
  const leaving = page.getByRole('alertdialog', { name: 'Unsaved project configuration' })
  await leaving.getByRole('button', { name: 'Save & return' }).click()
  expect((await conflict).status()).toBe(409)
  await expect(leaving).toBeVisible()
  await leaving.getByRole('button', { name: 'Keep editing' }).click()
  await expect(recipe(page)).toContainText('COPY payload')
  await screen(page).getByRole('button', { name: 'Reload', exact: true }).click()
  const confirm = page.getByRole('alertdialog', { name: 'Discard changes and reload?' })
  await confirm.getByRole('button', { name: 'Keep editing' }).click()
  await expect(recipe(page)).toContainText('COPY payload')
  await screen(page).getByRole('button', { name: 'Reload', exact: true }).click()
  await confirm.getByRole('button', { name: 'Discard & reload' }).click()
  await expect(recipe(page)).toContainText('FROM busybox')
  await screen(page).getByRole('tab', { name: 'sandbox.yaml', exact: true }).click()
  await expectYaml(page, SECOND)
})

test('an address change during a delete question replaces it with the unsaved-changes question', async ({
  page,
}) => {
  await page.goto(APP)
  await openProject(page)
  await openEditor(page)
  // Delete is offered for a stored configuration, and the question needs unsaved changes behind it.
  await replaceYaml(page, FIRST)
  await screen(page).getByRole('button', { name: 'Save', exact: true }).click()
  await expect(screen(page).getByText('Unsaved', { exact: true })).toHaveCount(0)
  await replaceYaml(page, SECOND)
  await screen(page).getByRole('button', { name: 'Configuration actions' }).click()
  await page.getByRole('menuitem', { name: 'Delete configuration' }).click()
  const deletion = page.getByRole('alertdialog', { name: 'Delete project configuration?' })
  await expect(deletion).toBeVisible()
  // Browser Back and an edited address both arrive as a hash change.
  await page.evaluate(() => {
    window.location.hash = 'fleet'
  })
  const leaving = page.getByRole('alertdialog', { name: 'Unsaved project configuration' })
  await expect(leaving).toBeVisible()
  await expect(deletion).toHaveCount(0)
  await expect(page.locator('[role="dialog"], [role="alertdialog"]')).toHaveCount(1)
  await leaving.getByRole('button', { name: 'Keep editing' }).click()
  await expect(leaving).toHaveCount(0)
  await expect(screen(page)).toBeVisible()
})

test('remembers the configuration subpage and owning project across reload and Return', async ({
  page,
  request,
}) => {
  const projectId = String(await projectIdOf(request, REPO))
  const remembered = () =>
    page.evaluate(
      () =>
        JSON.parse(localStorage.getItem('distributed.view') ?? '{}') as {
          screen?: string
          project?: string
          address?: string
        },
    )
  await page.goto(APP)
  await openProject(page)
  await openEditor(page)
  await replaceYaml(page, FIRST)
  await screen(page).getByRole('button', { name: 'Save', exact: true }).click()
  await expect(screen(page).getByText('Unsaved', { exact: true })).toHaveCount(0)
  await expect.poll(remembered).toMatchObject({ screen: 'project-config', project: projectId })
  expect((await remembered()).address).toBeUndefined()
  await page.reload()
  await expect(screen(page)).toBeVisible()
  await expectYaml(page, FIRST)
  await expect(screen(page)).toContainText(REPO)
  await screen(page).getByRole('button', { name: '← Project' }).click()
  await expect(page.getByRole('heading', { name: REPO })).toBeVisible()
  await expect.poll(remembered).toMatchObject({ screen: 'project', project: projectId })
  await page.reload()
  await expect(page.getByRole('heading', { name: REPO })).toBeVisible()
  await openEditor(page)
  // An explicit address still takes priority over the remembered project subpage.
  await page.goto('about:blank')
  await page.goto(`${APP}#fleet`)
  await expect(
    page
      .getByRole('navigation', { name: 'Screens' })
      .getByRole('button', { name: 'Fleet', exact: true }),
  ).toHaveAttribute('aria-current', 'true')
  await expect(screen(page)).toHaveCount(0)
  await expect.poll(remembered).toMatchObject({ screen: 'fleet', address: 'fleet' })
})

test('guards global clicks, hotkeys, browser addresses, Return and logout before committing navigation', async ({
  page,
  request,
}) => {
  // Own this browser session: accepting logout must not invalidate the fleet's saved login.
  await page.context().clearCookies()
  let logoutRequests = 0
  page.on('request', (outgoing) => {
    if (new URL(outgoing.url()).pathname === '/api/auth/logout') logoutRequests++
  })
  await page.goto(APP)
  await page.getByLabel('Password').fill(process.env.DISTRIBUTED_BROWSER_PASSWORD ?? '')
  await page.getByRole('button', { name: 'Log in', exact: true }).click()
  await expect(page.getByRole('navigation', { name: 'Screens' })).toBeVisible()
  await openProject(page)
  await openEditor(page)
  await replaceYaml(page, FIRST)
  const pending = page.getByRole('alertdialog', { name: 'Unsaved project configuration' })
  expect(
    await page.evaluate(() => {
      const event = new Event('beforeunload', { cancelable: true })
      window.dispatchEvent(event)
      return event.defaultPrevented
    }),
  ).toBe(true)
  await page
    .getByRole('navigation', { name: 'Screens' })
    .getByRole('button', { name: 'Nodes', exact: true })
    .click()
  await expect(pending).toBeVisible()
  await pending.getByRole('button', { name: 'Keep editing' }).click()
  await expect(screen(page)).toBeVisible()
  await screen(page).getByRole('button', { name: '← Project' }).focus()
  await page.keyboard.press('ControlOrMeta+,')
  await expect(pending).toBeVisible()
  await pending.getByRole('button', { name: 'Keep editing' }).click()
  // Address-driven navigation is restored while the pending action is undecided.
  await page.evaluate(() => {
    window.location.hash = 'fleet'
  })
  await expect(pending).toBeVisible()
  await expect.poll(() => page.evaluate(() => location.hash)).toBe('')
  await pending.getByRole('button', { name: 'Keep editing' }).click()
  await expect.poll(() => page.evaluate(() => location.hash)).toBe('')
  await page.evaluate(() => {
    history.pushState(null, '', '#fleet')
    window.dispatchEvent(new PopStateEvent('popstate'))
  })
  await expect(pending).toBeVisible()
  await expect.poll(() => page.evaluate(() => location.hash)).toBe('')
  await pending.getByRole('button', { name: 'Keep editing' }).click()
  await page.getByRole('button', { name: 'Log out', exact: true }).click()
  await expect(pending).toBeVisible()
  expect(logoutRequests).toBe(0)
  await pending.getByRole('button', { name: 'Keep editing' }).click()
  expect(logoutRequests).toBe(0)
  const stillAuthenticated = await page.context().request.get(`${HUB}${PATH}`)
  expect(stillAuthenticated.status()).toBe(200)
  await screen(page).getByRole('button', { name: '← Project' }).click()
  await pending.getByRole('button', { name: 'Save & return' }).click()
  await expect(screen(page)).toHaveCount(0)
  await expect(page.getByRole('heading', { name: REPO })).toBeVisible()
  expect(
    await page.evaluate(() => {
      const event = new Event('beforeunload', { cancelable: true })
      window.dispatchEvent(event)
      return event.defaultPrevented
    }),
  ).toBe(false)
  const saved = await request.get(`${HUB}${PATH}`, { headers })
  expect(saved.ok()).toBe(true)
  expect(await saved.json()).toMatchObject({
    yaml: FIRST,
    dockerfile: '',
    dockerfileEnabled: false,
  })
  await openEditor(page)
  await replaceYaml(page, SECOND)
  await page
    .getByRole('navigation', { name: 'Screens' })
    .getByRole('button', { name: 'Nodes', exact: true })
    .click()
  await pending.getByRole('button', { name: 'Discard changes' }).click()
  await expect(screen(page)).toHaveCount(0)
  await openProject(page)
  await openEditor(page)
  await replaceYaml(page, SECOND)
  await page.getByRole('button', { name: 'Log out', exact: true }).click()
  await expect(pending).toBeVisible()
  expect(logoutRequests).toBe(0)
  const logout = page.waitForResponse(
    (response) =>
      new URL(response.url()).pathname === '/api/auth/logout' &&
      response.request().method() === 'POST',
  )
  await pending.getByRole('button', { name: 'Discard changes' }).click()
  expect((await logout).ok()).toBe(true)
  expect(logoutRequests).toBe(1)
  await expect(page.getByRole('button', { name: 'Log in', exact: true })).toBeVisible()
  const loggedOut = await page.context().request.get(`${HUB}${PATH}`)
  expect(loggedOut.status()).toBe(401)
})
