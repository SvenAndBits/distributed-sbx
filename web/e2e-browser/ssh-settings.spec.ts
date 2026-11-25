import { randomUUID } from 'node:crypto'
import { sshIdentity } from '../src/api/ssh-fixture.test-support.ts'
import type { HubSettingsStatus, SSHSettings } from '../src/api/types.ts'
import { onTheClipboard } from './clipboard.ts'
import {
  type APIRequestContext,
  expect,
  type Locator,
  type Page,
  browserTest as test,
} from './test.ts'

// Import exercises ephemeral private inputs. Evidence is captured explicitly only
// after asserting they are empty or absent, never by automatic trace/video frames.
test.use({ trace: 'off', video: 'off', screenshot: 'off' })

function environment() {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  return { app, hub, headers: { authorization: `Bearer ${token}` } }
}

async function status(request: APIRequestContext) {
  const env = environment()
  const response = await request.get(`${env.hub}/api/settings`, { headers: env.headers })
  expect(response.ok()).toBe(true)
  const settings = (await response.json()) as HubSettingsStatus
  expect(settings).not.toHaveProperty('gpg')
  return settings.ssh
}

async function save(request: APIRequestContext, revision: number, settings: SSHSettings) {
  const env = environment()
  const response = await request.put(`${env.hub}/api/settings/ssh`, {
    headers: env.headers,
    data: { revision, settings },
  })
  expect(response.status()).toBe(204)
}

async function choose(page: Page, within: Locator, label: string, option: string) {
  await within.getByRole('combobox', { name: label, exact: true }).click()
  await page.getByRole('option', { name: option, exact: true }).click()
}

/** A key row's `⋯`, then one of its items. */
async function keyAction(page: Page, row: Locator, label: string, action: string) {
  await row.getByRole('button', { name: `Actions for ${label}` }).click()
  await page.getByRole('menuitem', { name: action, exact: true }).click()
}

test('imports public identities without defaults, edits signing explicitly and protects selected keys', async ({
  page,
  request,
}, testInfo) => {
  const env = environment()
  const original = await status(request)
  expect(original.keys).toEqual([])
  expect(original.authenticationKeyId).toBe('')
  expect(original.signingKeyId).toBe('')
  const auth = sshIdentity()
  const signer = sshIdentity()
  const label = `Authentication ${randomUUID()}`
  const signingLabel = `Signing ${randomUUID()}`
  const passphrase = `ephemeral-${randomUUID()}`
  const writes: string[] = []
  page.on('request', (request) => {
    if (request.method() !== 'GET' && request.url().includes('/api/settings/ssh'))
      writes.push(request.url())
  })
  try {
    await page.goto(env.app)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page.getByRole('link', { name: 'SSH keys and signing', exact: true }).click()
    const section = page.getByRole('region', { name: 'SSH keys and signing', exact: true })
    await expect(section).toContainText('Agent discovery')
    await expect(section).toContainText('Unsigned')
    const openImport = async () => {
      await section.getByRole('button', { name: 'Import SSH key', exact: true }).click()
      return page.getByRole('dialog', { name: 'Import SSH key', exact: true })
    }
    let importer = await openImport()
    await importer.getByLabel('OpenSSH private key', { exact: true }).fill(auth.privateKey)
    await importer.getByLabel('Passphrase', { exact: true }).fill(passphrase)
    await page.keyboard.press('Escape')
    await expect(section.getByRole('button', { name: 'Import SSH key' })).toBeFocused()
    importer = await openImport()
    await expect(importer.getByLabel('OpenSSH private key', { exact: true })).toHaveValue('')
    await expect(importer.getByLabel('Passphrase', { exact: true })).toHaveValue('')
    const emptyImportImage = testInfo.outputPath('ssh-import-empty.png')
    await page.screenshot({ path: emptyImportImage })
    await testInfo.attach('Empty SSH import form', {
      path: emptyImportImage,
      contentType: 'image/png',
    })
    await importer.getByLabel('Label', { exact: true }).fill(label)
    await importer.getByLabel('OpenSSH private key', { exact: true }).fill(auth.privateKey)
    await importer.getByLabel('Passphrase', { exact: true }).fill(passphrase)
    await importer.getByRole('button', { name: 'Import', exact: true }).click()
    await expect(importer).toHaveCount(0)
    await expect(section.getByRole('button', { name: 'Import SSH key' })).toBeFocused()
    let current = await status(request)
    expect(current.authenticationKeyId).toBe('')
    expect(current.signingKeyId).toBe('')
    expect(current.keys).toHaveLength(1)
    const first = current.keys[0]
    if (!first) throw new Error('The imported key must be returned as public metadata')
    expect(first.fingerprint).toBe(auth.fingerprint)
    expect(first.publicKey).toBe(auth.publicKey)
    expect(Object.keys(first).sort()).toEqual([
      'algorithm',
      'createdAt',
      'fingerprint',
      'id',
      'label',
      'publicKey',
    ])
    expect(JSON.stringify(current)).not.toContain(passphrase)
    expect(JSON.stringify(current)).not.toContain('PRIVATE KEY')
    importer = await openImport()
    await expect(importer.getByLabel('OpenSSH private key', { exact: true })).toHaveValue('')
    await expect(importer.getByLabel('Passphrase', { exact: true })).toHaveValue('')
    await importer.getByLabel('Label', { exact: true }).fill(signingLabel)
    await importer.getByLabel('OpenSSH private key', { exact: true }).fill(signer.privateKey)
    await importer.getByRole('button', { name: 'Import', exact: true }).click()
    await expect(importer).toHaveCount(0)
    current = await status(request)
    const second = current.keys.find((key) => key.label === signingLabel)
    if (!second) throw new Error('A second independent key must exist')
    expect(current.authenticationKeyId).toBe('')
    expect(current.signingKeyId).toBe('')
    const authRow = section.getByRole('listitem', { name: label, exact: true })
    const signingRow = section.getByRole('listitem', { name: signingLabel, exact: true })
    await page.evaluate(() => navigator.clipboard.writeText('public-key-sentinel'))
    await keyAction(page, authRow, label, 'Copy public key')
    await expect.poll(() => onTheClipboard(page)).toBe(auth.publicKey)
    await expect(authRow).not.toContainText('in use')

    // Only the out-of-reach public GitHub registration observations are scripted.
    // Imports, defaults, revision conflicts and deletes keep using real hubd/SQLite.
    await page.route('**/api/settings', async (route) => {
      const response = await route.fetch()
      expect(response.ok()).toBe(true)
      const result = (await response.json()) as HubSettingsStatus
      result.ssh.registration = {
        [first.id]: { authentication: 'registered', signing: 'not-registered' },
        [second.id]: { authentication: 'unknown', signing: 'registered' },
      }
      await route.fulfill({ response, json: result })
    })
    // Any write reads the status back; choosing the key that is already chosen
    // is the cheapest one, and the registration facts arrive with the answer.
    await choose(page, section, 'GitHub authentication key', 'Agent discovery')
    await expect(authRow).toContainText('GitHub auth registered · signing not registered')
    await expect(signingRow).toContainText('GitHub auth unknown · signing registered')
    await expect(section).not.toContainText('Verified')
    await expect(page.getByLabel('OpenSSH private key', { exact: true })).toHaveCount(0)
    await expect(page.getByLabel('Passphrase', { exact: true })).toHaveCount(0)
    const keysImage = testInfo.outputPath('ssh-public-key-list.png')
    await page.screenshot({ path: keysImage })
    await testInfo.attach('SSH public key list and registration facts', {
      path: keysImage,
      contentType: 'image/png',
    })

    // The choices are inline and save as they are made. A signer needs a
    // committer first: the choice is refused and stays where it was.
    await choose(page, section, 'GitHub authentication key', label)
    await expect.poll(async () => (await status(request)).authenticationKeyId).toBe(first.id)
    await choose(page, section, 'Commit signing key', signingLabel)
    await expect(section.getByRole('alert')).toContainText('committer')
    await expect(section.getByRole('combobox', { name: 'Commit signing key' })).toHaveText(
      /Unsigned/,
    )
    const openCommitter = async () => {
      await section.getByRole('button', { name: 'Edit committer', exact: true }).click()
      return page.getByRole('dialog', { name: 'Committer', exact: true })
    }
    let committer = await openCommitter()
    await expect(committer.getByLabel('Committer name', { exact: true })).toHaveValue('')
    await expect(committer.getByLabel('Committer email', { exact: true })).toHaveValue('')
    await committer.getByRole('button', { name: 'Cancel' }).click()
    for (const [name, email, summary] of [
      ['Explicit Operator', '', 'Explicit Operator'],
      ['', 'explicit@example.test', 'explicit@example.test'],
      ['', '', 'not set'],
    ] as const) {
      committer = await openCommitter()
      await committer.getByLabel('Committer name', { exact: true }).fill(name)
      await committer.getByLabel('Committer email', { exact: true }).fill(email)
      await committer.getByRole('button', { name: 'Save' }).click()
      await expect(committer).toHaveCount(0)
      current = await status(request)
      expect(current.committerName).toBe(name)
      expect(current.committerEmail).toBe(email)
      expect(current.signingKeyId).toBe('')
      const committerRow = section.getByRole('button', { name: 'Edit committer' }).locator('..')
      await expect(committerRow).toHaveText(`Committer${summary}Edit`)
      await choose(page, section, 'Commit signing key', signingLabel)
      await expect(section.getByRole('alert')).toContainText('committer name and email')
      await expect(section.getByRole('combobox', { name: 'Commit signing key' })).toHaveText(
        /Unsigned/,
      )
      // Reopening reads the persisted partial identity, not the previous draft.
      committer = await openCommitter()
      await expect(committer.getByLabel('Committer name', { exact: true })).toHaveValue(name)
      await expect(committer.getByLabel('Committer email', { exact: true })).toHaveValue(email)
      await committer.getByRole('button', { name: 'Cancel' }).click()
    }
    committer = await openCommitter()
    await committer.getByLabel('Committer name', { exact: true }).fill('Explicit Operator')
    await committer.getByLabel('Committer email', { exact: true }).fill('explicit@example.test')
    await expect(page.getByLabel('OpenSSH private key', { exact: true })).toHaveCount(0)
    await expect(page.getByLabel('Passphrase', { exact: true })).toHaveCount(0)
    await committer.getByRole('button', { name: 'Save' }).click()
    await expect(committer).toHaveCount(0)
    await choose(page, section, 'Commit signing key', signingLabel)
    await expect.poll(async () => (await status(request)).signingKeyId).toBe(second.id)
    committer = await openCommitter()
    const beforeInvalid = writes.length
    for (const field of ['Committer name', 'Committer email']) {
      const input = committer.getByLabel(field, { exact: true })
      const value = await input.inputValue()
      await input.fill('')
      await committer.getByRole('button', { name: 'Save' }).click()
      await expect(committer).toBeVisible()
      expect(
        await input.evaluate((element: HTMLInputElement) => element.validity.valueMissing),
      ).toBe(true)
      expect(writes).toHaveLength(beforeInvalid)
      await input.fill(value)
    }
    await committer.getByRole('button', { name: 'Cancel' }).click()
    const hostDialog = async () => {
      await section.getByRole('button', { name: 'Add host', exact: true }).click()
      return page.getByRole('dialog', { name: 'Trusted host', exact: true })
    }
    const trusted = `git.internal.test ${auth.publicKey}`
    const adding = await hostDialog()
    await adding.getByRole('tab', { name: 'Paste' }).click()
    await adding.getByLabel('known_hosts line', { exact: true }).fill(trusted)
    await adding.getByRole('button', { name: 'Add' }).click()
    await expect(adding).toHaveCount(0)
    const settingsImage = testInfo.outputPath('ssh-public-settings.png')
    await page.screenshot({ path: settingsImage })
    await testInfo.attach('SSH public configuration', {
      path: settingsImage,
      contentType: 'image/png',
    })
    current = await status(request)
    expect(current.authenticationKeyId).toBe(first.id)
    expect(current.signingKeyId).toBe(second.id)
    expect(current.committerName).toBe('Explicit Operator')
    expect(current.committerEmail).toBe('explicit@example.test')
    expect(current.knownHosts).toContain(original.knownHosts.trim())
    expect(current.knownHosts).toContain(trusted)
    await expect(section.getByRole('listitem', { name: 'git.internal.test' })).toBeVisible()
    await expect(authRow).toContainText('in use')
    await expect(signingRow).toContainText('in use')

    await choose(page, section, 'GitHub authentication key', 'Agent discovery')
    await expect.poll(async () => (await status(request)).authenticationKeyId).toBe('')
    current = await status(request)
    expect(current.signingKeyId).toBe(second.id)
    await expect(section).toContainText('Agent discovery')
    await expect(authRow).not.toContainText('in use')
    await expect(signingRow).toContainText('in use')

    committer = await openCommitter()
    await save(request, current.revision, {
      authenticationKeyId: '',
      signingKeyId: second.id,
      committerName: 'Changed elsewhere',
      committerEmail: current.committerEmail,
      additionalKnownHosts: current.additionalKnownHosts,
    })
    const beforeConflict = writes.length
    await committer.getByRole('button', { name: 'Save' }).click()
    await expect(committer.getByRole('alert')).toContainText('Close and reopen')
    await expect(committer.getByRole('button', { name: 'Save' })).toBeDisabled()
    expect(writes).toHaveLength(beforeConflict + 1)
    expect((await status(request)).committerName).toBe('Changed elsewhere')
    await committer.getByRole('button', { name: 'Cancel' }).click()
    await expect(section).toContainText('Changed elsewhere')
    await choose(page, section, 'Commit signing key', 'Unsigned')
    await expect.poll(async () => (await status(request)).signingKeyId).toBe('')
    current = await status(request)
    expect(current.committerName).toBe('Changed elsewhere')
    expect(current.committerEmail).toBe('explicit@example.test')
    await expect(section).toContainText('Changed elsewhere <explicit@example.test>')
    committer = await openCommitter()
    await expect(committer.getByLabel('Committer name', { exact: true })).toHaveValue(
      'Changed elsewhere',
    )
    await expect(committer.getByLabel('Committer email', { exact: true })).toHaveValue(
      'explicit@example.test',
    )
    await committer.getByRole('button', { name: 'Cancel' }).click()
    const unsignedImage = testInfo.outputPath('ssh-unsigned-retained-identity.png')
    await page.screenshot({ path: unsignedImage })
    await testInfo.attach('Unsigned configuration retains committer identity', {
      path: unsignedImage,
      contentType: 'image/png',
    })
    await section.getByRole('button', { name: 'Remove git.internal.test' }).click()
    await expect
      .poll(async () => (await status(request)).additionalKnownHosts)
      .toBe(original.additionalKnownHosts)
    for (const [row, name] of [
      [authRow, label],
      [signingRow, signingLabel],
    ] as const) {
      await keyAction(page, row, name, 'Delete key')
      const question = page.getByRole('alertdialog', { name: 'Delete SSH key?' })
      await question.getByRole('button', { name: 'Delete', exact: true }).click()
      await expect(question).toHaveCount(0)
      await expect(row).toHaveCount(0)
      await expect(section.getByRole('button', { name: 'Import SSH key' })).toBeFocused()
    }
    expect((await status(request)).keys).toEqual([])
    const storage = await page.evaluate(() =>
      JSON.stringify({ local: { ...localStorage }, session: { ...sessionStorage } }),
    )
    expect(storage).not.toContain(auth.privateKey)
    expect(storage).not.toContain(passphrase)
  } finally {
    const current = await status(request)
    const {
      authenticationKeyId,
      signingKeyId,
      committerName,
      committerEmail,
      additionalKnownHosts,
    } = original
    await save(request, current.revision, {
      authenticationKeyId,
      signingKeyId,
      committerName,
      committerEmail,
      additionalKnownHosts,
    })
    const remaining = (await status(request)).keys.filter(
      (key) => key.label === label || key.label === signingLabel,
    )
    for (const key of remaining) {
      const latest = await status(request)
      const response = await request.delete(`${env.hub}/api/settings/ssh/keys/${key.id}`, {
        headers: env.headers,
        data: { revision: latest.revision },
      })
      expect(response.status()).toBe(204)
    }
  }
})

for (const outcome of ['cancel', 'delete'] as const) {
  test(`SSH key deletion ${outcome} restores focus to its surviving control`, async ({
    page,
    request,
  }) => {
    const env = environment()
    const label = `Focus ${randomUUID()}`
    const original = await status(request)
    const imported = await request.post(`${env.hub}/api/settings/ssh/keys`, {
      headers: env.headers,
      data: {
        revision: original.revision,
        label,
        privateKey: sshIdentity().privateKey,
        passphrase: '',
      },
    })
    expect(imported.status()).toBe(204)
    try {
      await page.goto(env.app)
      await page.getByRole('button', { name: 'Settings', exact: true }).click()
      const section = page.getByRole('region', { name: 'SSH keys and signing' })
      const row = section.getByRole('listitem', { name: label, exact: true })
      const opener = row.getByRole('button', { name: `Actions for ${label}` })
      await expect(opener).toBeEnabled()
      await keyAction(page, row, label, 'Delete key')
      const question = page.getByRole('alertdialog', { name: 'Delete SSH key?' })
      if (outcome === 'cancel') {
        await question.getByRole('button', { name: 'Cancel', exact: true }).click()
        await expect(question).toHaveCount(0)
        await expect(row).toBeVisible()
        await expect(opener).toBeFocused()
      } else {
        await question.getByRole('button', { name: 'Delete', exact: true }).click()
        await expect(question).toHaveCount(0)
        await expect(row).toHaveCount(0)
        await expect(section.getByRole('button', { name: 'Import SSH key' })).toBeFocused()
      }
    } finally {
      const current = await status(request)
      const remaining = current.keys.find((key) => key.label === label)
      if (remaining) {
        const removed = await request.delete(`${env.hub}/api/settings/ssh/keys/${remaining.id}`, {
          headers: env.headers,
          data: { revision: current.revision },
        })
        expect(removed.status()).toBe(204)
      }
    }
  })
}
