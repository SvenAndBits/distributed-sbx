import { randomUUID } from 'node:crypto'
import { join } from 'node:path'
import { stringify } from 'yaml'
import type {
  GoogleStatus,
  NodeView,
  RegistryDiscovery,
  SandboxProbeAnswer,
  VaultConfig,
} from '../src/api/types.ts'
import { capableNodes } from './lifecycle.ts'
import { projectIdOf } from './projects.ts'
import { NODE } from './setup.ts'
import {
  type APIRequestContext,
  browserTest as base,
  expect,
  type Page,
  unrouteAllAndWait,
} from './test.ts'
import { test as workerTest } from './worker-test.ts'

const REPO = 'acme/payments-api'

function environment() {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  const projects = process.env.DISTRIBUTED_BROWSER_GITHUB_PROJECT_DIR
  if (!app || !hub || !token || !projects)
    throw new Error(
      'The real browser suite app, hub, token and GitHub project directory are required',
    )
  return { app, hub, dir: join(projects, REPO), headers: { authorization: `Bearer ${token}` } }
}

const reader = {
  gcp: {
    serviceAccount: 'reader@project-one.iam.gserviceaccount.com',
    defaultProject: 'project-one',
    create: false,
    bindings: [],
  },
  network: { allow: ['logging.googleapis.com'] },
  terraform: { output: '' },
}
const writer = {
  ...reader,
  gcp: {
    ...reader.gcp,
    serviceAccount: 'writer@project-one.iam.gserviceaccount.com',
    defaultProject: 'project-two',
  },
}
const registry = {
  host: 'us-docker.pkg.dev',
  gcp: reader.gcp,
  guest: true,
  terraform: { output: '' },
}
const config: VaultConfig = { profiles: { reader, writer }, registries: [registry], secrets: [] }
const mintedHost = 'europe-npm.pkg.dev:443'

const test = base.extend<{
  project: { id: number; nodeId: string; declare: (integrations: VaultConfig) => Promise<void> }
}>({
  project: async ({ request }, use) => {
    const { hub, headers, dir } = environment()
    const id = await projectIdOf(request, REPO)
    const { id: nodeId } = await node(request)
    const url = `${hub}/api/project-config/${id}`
    const before = await request.get(url, { headers })
    await expect(before).toBeOK()
    const previous = (await before.json()) as { generation: number; present: boolean }
    // The worker owns its fleet, but later specs use the same project.
    expect(previous.present).toBe(false)
    let generation = previous.generation
    const declare = async ({ profiles, registries, secrets }: VaultConfig) => {
      const yaml = stringify({
        integrations: {
          profiles: profiles ?? {},
          registries: registries ?? [],
          secrets: (secrets ?? []).map(({ name, gcp }) => ({ name, gcp })),
        },
        secrets: {
          allow: Object.fromEntries((secrets ?? []).map(({ name }) => [name, [mintedHost]])),
        },
      })
      const saved = await request.put(url, { headers, data: { generation, yaml } })
      await expect(saved).toBeOK()
      const current = (await saved.json()) as { generation: number }
      generation = current.generation
      // This node cannot boot a VM, but it can locate the checkout and compose its config.
      const checked = await request.post(`${hub}/api/nodes/${nodeId}/sandbox-probes`, {
        headers,
        data: { projectId: id, clone: false },
      })
      await expect(checked).toBeOK()
      expect(await checked.json()).toMatchObject({ dir, eligible: true, capable: false })
    }
    try {
      await use({ id, nodeId, declare })
    } finally {
      if (generation !== previous.generation) {
        const removed = await request.delete(url, { headers, data: { generation } })
        await expect(removed).toBeOK()
      }
    }
  },
})

const unresolved: RegistryDiscovery = {
  mode: 'combined',
  image: 'docker.io/library/alpine:latest',
  dockerfile: 'Dockerfile',
  diagnostics: [
    {
      severity: 'warning',
      code: 'missing_arg',
      message: 'FROM argument BASE_IMAGE has no value.',
      file: 'Dockerfile',
      line: 3,
      instruction: `FROM \${BASE_IMAGE}`,
      reference: `\${BASE_IMAGE}`,
      argument: 'BASE_IMAGE',
      remediation: 'Set build.args.BASE_IMAGE in .distributed/sandbox.yaml.',
    },
  ],
}

const connected: GoogleStatus = {
  clientId: 'fixture-client',
  configured: true,
  connected: true,
  reconnectRequired: false,
  secretsAvailable: true,
  subject: 'fixture-operator',
  email: 'operator@example.test',
  revision: 1,
  updatedAt: '',
}

async function node(request: APIRequestContext): Promise<NodeView> {
  const env = environment()
  const response = await request.get(`${env.hub}/api/nodes`, { headers: env.headers })
  expect(response.ok()).toBe(true)
  const nodes = (await response.json()) as NodeView[]
  const chosen = nodes.find((candidate) => candidate.name === NODE)
  if (!chosen) throw new Error(`The real fixture node ${NODE} is required`)
  return chosen
}

function probe(integrations: VaultConfig = config, dockerfile = false): SandboxProbeAnswer {
  return {
    capable: true,
    eligible: true,
    dir: environment().dir,
    integrations,
    registryHosts: ['us-docker.pkg.dev', 'docker.io'],
    registryDiscovery: dockerfile
      ? {
          mode: 'dockerfile',
          dockerfile: 'Dockerfile',
          diagnostics: [
            {
              severity: 'info',
              code: 'static_scan',
              message: 'Static discovery cannot enumerate downloads inside RUN instructions.',
            },
          ],
        }
      : { mode: 'image', image: 'us-docker.pkg.dev/project-one/base:latest', diagnostics: [] },
  }
}

/** No VM or paid Google access in this tier; browser controls and hub approval writes are real. */
async function boundaryReplies(
  page: Page,
  answer: () => SandboxProbeAnswer,
  google: () => GoogleStatus = () => connected,
) {
  await page.route('**/api/nodes/*/sandbox-probes', (route) => route.fulfill({ json: answer() }))
  await page.route('**/api/google', (route) => route.fulfill({ json: google() }))
  await capableNodes(page)
}

async function openCreate(page: Page, app = environment().app) {
  await page.goto(app)
  await page
    .getByRole('navigation', { name: 'Topics' })
    .getByRole('button', { name: 'New topic', exact: true })
    .click()
  const dialog = page.getByRole('dialog', { name: 'New topic', exact: true })
  await dialog.getByRole('radio', { name: /acme\/payments-api/ }).check()
  await dialog
    .getByRole('radiogroup', { name: 'Node', exact: true })
    .getByRole('radio', { name: NODE, exact: true })
    .check()
  return dialog
}

test('a hub that will not say what its Docker default is says so, and the recheck asks again', async ({
  page,
}) => {
  let refuse = true
  await page.route('**/api/settings/sandbox-storage', (route) =>
    refuse
      ? route.fulfill({ status: 503, json: { error: 'the storage settings are unavailable' } })
      : route.continue(),
  )
  await boundaryReplies(page, () => probe())
  const dialog = await openCreate(page)
  const docker = dialog.getByRole('switch', { name: 'Docker', exact: true })
  // No row rather than a switch stating a default nobody read, and the reason
  // where the operator is looking.
  await expect(docker).toHaveCount(0)
  await expect(dialog.getByRole('alert')).toContainText('the storage settings are unavailable')
  refuse = false
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(docker).toHaveCount(1)
  await expect(dialog.getByRole('alert')).toHaveCount(0)
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('agent availability does not block creation; routine static discovery is neutral', async ({
  page,
}) => {
  await boundaryReplies(
    page,
    () => probe({ profiles: config.profiles, registries: null, secrets: null }, true),
    () => ({ ...connected, connected: false }),
  )
  const dialog = await openCreate(page)
  await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
  const picker = dialog.getByRole('combobox', { name: 'Change profiles & injections…' })
  await picker.click()
  await page.getByRole('option', { name: /reader/ }).click()
  await page.keyboard.press('Escape')
  const chosen = dialog.getByRole('list', { name: 'Selected GCP profiles', exact: true })
  await expect(dialog.getByRole('switch', { name: 'Build integration' })).toBeDisabled()
  await expect(dialog.getByRole('switch', { name: 'Build integration' })).not.toBeChecked()
  // Nothing mapped, so the row is off and counts nothing; and routine static
  // discovery has nothing for the operator to do about it either way.
  await expect(dialog).not.toContainText('registries')
  await expect(dialog).not.toContainText('Static discovery cannot enumerate downloads')
  await expect(dialog).toContainText('Google authorization required')
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled()
  const mcp = dialog.getByRole('switch', { name: 'Distributed MCP server', exact: true })
  await expect(mcp).not.toBeChecked()
  await expect(mcp).toBeEnabled()
  await mcp.check()
  await expect(mcp).toBeChecked()
  await expect(chosen).toContainText('reader')
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('profile groups keep literal project IDs, numbers and unset values with keyboard selection', async ({
  page,
}) => {
  const profiles = {
    zulu: reader,
    alpha: reader,
    numeric: { ...reader, gcp: { ...reader.gcp, defaultProject: '123456' } },
    literalLabel: { ...reader, gcp: { ...reader.gcp, defaultProject: 'No default project' } },
    unset: { ...reader, gcp: { ...reader.gcp, defaultProject: '' } },
  }
  await boundaryReplies(page, () => probe({ profiles, registries: null, secrets: null }))
  const dialog = await openCreate(page)
  await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
  const picker = dialog.getByRole('combobox', { name: 'Change profiles & injections…' })
  await picker.focus()
  await page.keyboard.press('ArrowDown')
  const list = page.getByRole('listbox')
  const groups = list.getByRole('group')
  await expect(groups).toHaveCount(4)
  await expect(groups.nth(0)).toHaveAccessibleName('123456')
  await expect(groups.nth(1)).toHaveAccessibleName('No default project')
  await expect(groups.nth(2)).toHaveAccessibleName('project-one')
  await expect(groups.nth(3)).toHaveAccessibleName('No default project')
  await expect(groups.nth(1).getByRole('option')).toHaveText(/literalLabel/)
  await expect(groups.nth(3).getByRole('option')).toHaveText(/unset/)
  await expect(groups.nth(2).getByRole('option')).toHaveText([
    `alpha${reader.gcp.serviceAccount}`,
    `zulu${reader.gcp.serviceAccount}`,
  ])
  await page.keyboard.press('Home')
  await page.keyboard.press('Enter')
  await expect(groups.nth(0).getByRole('option')).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('End')
  await page.keyboard.press('Enter')
  await expect(groups.nth(3).getByRole('option')).toHaveAttribute('aria-selected', 'true')
  await page.keyboard.press('Escape')
  await expect(picker).toBeFocused()
  await expect(
    dialog.getByRole('list', { name: 'Selected GCP profiles', exact: true }).getByRole('listitem'),
  ).toHaveCount(2)
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('new-topic configuration loading, failure, empty guide and recheck preserve unrelated choices', async ({
  page,
  context,
}, testInfo) => {
  let release = () => {}
  const held = new Promise<void>((resolve) => {
    release = resolve
  })
  let answer: SandboxProbeAnswer | { failure: { stage: string; error: string } } = probe({
    profiles: null,
    registries: null,
    secrets: null,
  })
  await page.route('**/api/nodes/*/sandbox-probes', async (route) => {
    await held
    await route.fulfill({ json: answer })
  })
  await page.route('**/api/google', (route) => route.fulfill({ json: connected }))
  await page.goto(environment().app)
  await page
    .getByRole('navigation', { name: 'Topics' })
    .getByRole('button', { name: 'New topic', exact: true })
    .click()
  const dialog = page.getByRole('dialog', { name: 'New topic', exact: true })
  await dialog.getByRole('radio', { name: /acme\/payments-api/ }).check()
  await expect(dialog).toContainText('Reading configuration…')
  await expect(dialog).not.toContainText('No profiles configured')
  // Nothing has been read, so the build row counts nothing.
  await expect(dialog).not.toContainText('registries')
  release()
  await expect(dialog).toContainText('No profiles configured')
  await expect(dialog.getByRole('switch', { name: 'GCP auth integration' })).toBeDisabled()
  await expect(dialog.getByRole('combobox', { name: 'Change profiles & injections…' })).toHaveCount(
    0,
  )
  await dialog.screenshot({ path: testInfo.outputPath('empty-profiles.png') })
  await dialog.getByRole('radio', { name: /opencode/ }).check()
  const guide = dialog.getByRole('button', { name: 'Configure profiles ↗' })
  const external: string[] = []
  page.on('request', (request) => {
    if (request.url().startsWith('https://github.com')) external.push(request.url())
  })
  await context.setOffline(true)
  await guide.click()
  const document = page.getByRole('dialog', { name: 'Vault configuration guide', exact: true })
  await expect(document.locator('.markdown-body')).toContainText('integrations')
  await expect(document.locator('.markdown-body h1')).toBeVisible()
  await document.screenshot({ path: testInfo.outputPath('offline-guide.png') })
  expect(external).toEqual([])
  await page.keyboard.press('Escape')
  await expect(guide).toBeFocused()
  await context.setOffline(false)
  answer = {
    failure: { stage: 'config read or parse', error: 'sandbox.yaml: invalid profiles map' },
  }
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(dialog).toContainText('sandbox.yaml: invalid profiles map')
  await expect(dialog).not.toContainText('No profiles configured')
  answer = probe({ profiles: config.profiles, registries: null, secrets: null })
  await dialog.getByRole('button', { name: 'Retry', exact: true }).click()
  await expect(dialog.getByRole('combobox', { name: 'Image' })).toBeVisible()
  await expect(dialog.getByRole('radio', { name: /opencode/ })).toBeChecked()
  await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
  const picker = dialog.getByRole('combobox', { name: 'Change profiles & injections…' })
  const chosen = dialog.getByRole('list', { name: 'Selected GCP profiles', exact: true })
  await picker.click()
  await page.getByRole('option', { name: /reader/ }).click()
  await page.getByRole('option', { name: /writer/ }).click()
  await page.keyboard.press('Escape')
  answer = probe({ profiles: { reader: writer, writer }, registries: null, secrets: null })
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(chosen.getByRole('listitem')).toHaveText([`writer${writer.gcp.serviceAccount}`])
  await expect(dialog.getByRole('switch', { name: 'GCP auth integration' })).toBeChecked()
  await picker.click()
  await expect(page.getByRole('option', { name: /reader/ })).toHaveAttribute(
    'aria-selected',
    'false',
  )
  await page.getByRole('option', { name: /reader/ }).click()
  await page.keyboard.press('Escape')
  answer = probe({
    profiles: { reader: { ...writer, network: { allow: ['storage.googleapis.com'] } }, writer },
    registries: null,
    secrets: null,
  })
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(chosen.getByRole('listitem')).toHaveText([`writer${writer.gcp.serviceAccount}`])
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(dialog.getByRole('button', { name: 'Recheck configuration' })).toBeEnabled()
  await dialog.screenshot({ path: testInfo.outputPath('rechecked-form.png') })
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('only an actionable registry warning reaches the new-topic block', async ({
  page,
}, testInfo) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.emulateMedia({ colorScheme: 'dark' })
  let answer = {
    ...probe({ profiles: null, registries: null, secrets: null }),
    registryDiscovery: unresolved,
  }
  await boundaryReplies(page, () => answer)
  const dialog = await openCreate(page)
  const build = dialog.getByRole('switch', { name: 'Build integration', exact: true })
  await expect(build).toBeVisible()
  // Nothing is mapped here, so the row is off and counts nothing — the
  // warning is about the project either way.
  await expect(build).not.toBeChecked()
  await expect(dialog).not.toContainText('registries')
  // The correction the node found, in its own words, under the row it is
  // about — and nothing else the operator cannot act on.
  await expect(dialog).toContainText('Set build.args.BASE_IMAGE in .distributed/sandbox.yaml.')
  await expect(dialog).not.toContainText('FROM argument BASE_IMAGE has no value.')
  await dialog.screenshot({ path: testInfo.outputPath('integrations-dark-narrow.png') })
  expect(await dialog.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true)
  answer = {
    ...answer,
    registryDiscovery: {
      mode: 'dockerfile',
      diagnostics: [
        {
          severity: 'info',
          code: 'unsupported_expansion',
          message: 'The static scanner does not support this valid expansion.',
          file: 'Dockerfile',
          line: 3,
          reference: `\${BASE_IMAGE:-alpine}`,
        },
      ],
    },
  }
  await dialog.getByRole('button', { name: 'Recheck configuration' }).click()
  await expect(dialog).not.toContainText('Set build.args.BASE_IMAGE in .distributed/sandbox.yaml.')
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('nested OAuth configuration returns to the same new-topic form and offers Connect', async ({
  page,
}) => {
  let google = { ...connected, configured: false, connected: false, clientId: '' }
  await boundaryReplies(
    page,
    () => probe(),
    () => google,
  )
  await page.route('**/api/google/client', async (route) => {
    expect(route.request().postDataJSON()).toEqual({
      clientId: 'nested-client',
      clientSecret: 'nested-secret',
    })
    google = { ...google, configured: true, clientId: 'nested-client', revision: 2 }
    await route.fulfill({ json: google })
  })
  const dialog = await openCreate(page)
  await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
  const picker = dialog.getByRole('combobox', { name: 'Change profiles & injections…' })
  const chosen = dialog.getByRole('list', { name: 'Selected GCP profiles', exact: true })
  await picker.click()
  await page.getByRole('option', { name: /reader/ }).click()
  await page.keyboard.press('Escape')
  await dialog.getByRole('button', { name: 'Configure OAuth client' }).click()
  let client = page.getByRole('dialog', { name: 'Configure OAuth client', exact: true })
  // A page of the New topic dialog, in its place rather than over it.
  await expect(client.getByRole('button', { name: 'Back to New topic' })).toBeVisible()
  await expect(page.locator('[role="dialog"], [role="alertdialog"]')).toHaveCount(1)
  await client.getByRole('button', { name: 'Cancel', exact: true }).click()
  await expect(chosen).toContainText('reader')
  await dialog.getByRole('button', { name: 'Configure OAuth client' }).click()
  client = page.getByRole('dialog', { name: 'Configure OAuth client', exact: true })
  await client.getByRole('textbox', { name: 'Google client ID', exact: true }).fill('nested-client')
  await client.getByLabel('Google client secret', { exact: true }).fill('nested-secret')
  await client.getByRole('button', { name: 'Save client', exact: true }).click()
  await expect(client).not.toBeVisible()
  await expect(dialog.getByRole('button', { name: 'Connect Google', exact: true })).toBeVisible()
  await expect(chosen).toContainText('reader')
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled()
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
})

test('unavailable Google credential storage is explained in a popover over New topic', async ({
  page,
}) => {
  let google = { ...connected, secretsAvailable: false }
  await boundaryReplies(
    page,
    () => probe(),
    () => google,
  )
  const dialog = await openCreate(page)
  await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
  const details = dialog.getByRole('button', { name: 'View details' })
  await details.click()
  const storage = page.getByRole('dialog', { name: 'Google credential storage' })
  await expect(storage).toContainText('hubd service logs')
  // Still the New topic dialog underneath, with the popover above it.
  await expect(dialog).toBeVisible()
  // A press on the scrim answers the popover alone and keeps the form.
  await page.mouse.click(5, 5)
  await expect(storage).toHaveCount(0)
  await expect(dialog).toBeVisible()
  await details.click()
  await storage.getByRole('button', { name: 'Close' }).click()
  await expect(storage).toHaveCount(0)
  await expect(details).toBeFocused()

  // A status read that still finds no storage leaves the explanation open. The
  // read may be the recheck or the status poll; both run the same refresh.
  await details.click()
  const rechecked = page.waitForResponse((response) =>
    new URL(response.url()).pathname.endsWith('/api/google'),
  )
  await storage.getByRole('button', { name: 'Recheck storage' }).click()
  await rechecked
  await expect(storage).toContainText('hubd service logs')

  // Once a read finds the storage back, whether the recheck or the status
  // poll, the popover closes with the warning row it was anchored to.
  google = { ...connected }
  await expect(storage).toHaveCount(0)
  await expect(details).toHaveCount(0)
  await expect(dialog).toBeVisible()

  // And it does not come back on its own when the storage is lost again.
  google = { ...connected, secretsAvailable: false }
  await expect(details).toBeVisible()
  await expect(storage).toHaveCount(0)

  // With no popover open, a press on the scrim closes New topic as before.
  await page.mouse.click(5, 5)
  await expect(dialog).toHaveCount(0)
})

workerTest(
  'credential-required builds wait for reconnect without losing create selections or replaying create',
  async ({ page, context, app }) => {
    let google = { ...connected, connected: false, reconnectRequired: true }
    let createRequests = 0
    page.on('request', (request) => {
      if (request.url().endsWith('/api/topics') && request.method() === 'POST') createRequests += 1
    })
    await boundaryReplies(
      page,
      () => probe(),
      () => google,
    )
    const state = randomUUID()
    let releaseCompletion = () => {}
    const completionHeld = new Promise<void>((resolve) => {
      releaseCompletion = resolve
    })
    await page.route('**/api/google/authorize', (route) => {
      const { redirectUri } = route.request().postDataJSON() as { redirectUri: string }
      expect(new URL(redirectUri).origin).toBe(new URL(app).origin)
      const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
      url.search = new URLSearchParams({
        state,
        response_type: 'code',
        redirect_uri: redirectUri,
        code_challenge_method: 'S256',
        code_challenge: 'vault-browser-challenge',
      }).toString()
      return route.fulfill({
        json: { url: url.href, state, expiresAt: new Date(Date.now() + 300_000).toISOString() },
      })
    })
    await context.route('https://accounts.google.com/o/oauth2/v2/auth?**', (route) => {
      const authorization = new URL(route.request().url())
      const redirect = authorization.searchParams.get('redirect_uri')
      if (!redirect) throw new Error('A real callback URI is required')
      const target = new URL(redirect)
      target.searchParams.set('state', state)
      target.searchParams.set('code', 'vault-returned-code')
      return route.fulfill({
        contentType: 'text/html',
        body: `<script>location.replace(${JSON.stringify(target.href)})</script>`,
      })
    })
    await page.route('**/api/google/complete', async (route) => {
      expect(route.request().postDataJSON()).toEqual({ state, code: 'vault-returned-code' })
      await completionHeld
      google = { ...connected, revision: 2 }
      return route.fulfill({ json: google })
    })
    const dialog = await openCreate(page, app)
    await dialog.getByRole('switch', { name: 'GCP auth integration' }).check()
    await dialog.getByRole('combobox', { name: 'Change profiles & injections…' }).click()
    await page.getByRole('option', { name: /reader/ }).click()
    await page.keyboard.press('Escape')
    await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled()
    const completing = page.waitForRequest((request) =>
      request.url().endsWith('/api/google/complete'),
    )
    await dialog.getByRole('button', { name: 'Reconnect Google' }).click()
    await completing
    try {
      await expect(dialog.getByRole('status')).toHaveText('Saving Google connection…')
      await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toBeDisabled()
      await page.keyboard.press('Escape')
      await expect(dialog).toBeVisible()
      await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled()
      expect(createRequests).toBe(0)
    } finally {
      releaseCompletion()
    }
    await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled()
    await expect(dialog.getByRole('switch', { name: 'GCP auth integration' })).toBeChecked()
    await expect(
      dialog.getByRole('list', { name: 'Selected GCP profiles', exact: true }),
    ).toContainText('reader')
    await expect(dialog.getByRole('switch', { name: 'Build integration' })).toBeChecked()
    expect(createRequests).toBe(0)
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
  },
)

for (const dismissal of ['Cancel', 'Escape'] as const) {
  workerTest(
    `${dismissal} cancels a pre-finalization Google login and discards the held authorization`,
    async ({ page, app }) => {
      await boundaryReplies(
        page,
        () => probe(),
        () => ({ ...connected, connected: false, reconnectRequired: true }),
      )
      let release = () => {}
      const held = new Promise<void>((resolve) => {
        release = resolve
      })
      let completeRequests = 0
      page.on('request', (request) => {
        if (request.url().endsWith('/api/google/complete')) completeRequests += 1
      })
      await page.route('**/api/google/authorize', async (route) => {
        const { redirectUri } = route.request().postDataJSON() as { redirectUri: string }
        await held
        const state = randomUUID()
        const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
        url.search = new URLSearchParams({
          state,
          response_type: 'code',
          redirect_uri: redirectUri,
          code_challenge_method: 'S256',
          code_challenge: 'cancelled-challenge',
        }).toString()
        await route.fulfill({
          json: { state, url: url.href, expiresAt: new Date(Date.now() + 300_000).toISOString() },
        })
      })
      const dialog = await openCreate(page, app)
      const requested = page.waitForRequest((request) =>
        request.url().endsWith('/api/google/authorize'),
      )
      const opened = page.waitForEvent('popup')
      await dialog.getByRole('button', { name: 'Reconnect Google' }).click()
      const popup = await opened
      await requested
      const closed = popup.waitForEvent('close')
      try {
        await expect(dialog.getByRole('button', { name: 'Cancel', exact: true })).toBeEnabled()
        if (dismissal === 'Cancel')
          await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
        else await page.keyboard.press('Escape')
        await expect(dialog).not.toBeVisible()
        await closed
      } finally {
        release()
      }
      await unrouteAllAndWait(page)
      expect(completeRequests).toBe(0)
      expect(popup.isClosed()).toBe(true)
    },
  )
}

// The recheck is one press for the whole dialog, and it sits in the dialog's
// own footer, left of the two buttons that finish it.
test('the new-topic recheck is the first control in the dialog footer', async ({ page }) => {
  await boundaryReplies(page, () => probe())
  const dialog = await openCreate(page)
  const recheck = dialog.getByRole('button', { name: 'Recheck configuration', exact: true })
  const cancel = dialog.getByRole('button', { name: 'Cancel', exact: true })
  const [recheckBox, cancelBox] = await Promise.all([recheck.boundingBox(), cancel.boundingBox()])
  if (!recheckBox || !cancelBox) throw new Error('The footer controls must be on screen')
  expect(
    Math.abs(recheckBox.y + recheckBox.height / 2 - (cancelBox.y + cancelBox.height / 2)),
  ).toBeLessThanOrEqual(cancelBox.height)
  expect(recheckBox.x).toBeLessThan(cancelBox.x)
  await cancel.click()
})
