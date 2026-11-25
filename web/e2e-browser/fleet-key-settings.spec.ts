import { execFileSync } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { sshIdentity } from '../src/api/ssh-fixture.test-support.ts'
import type { FleetInventory } from '../src/api/types.ts'
import { expect, browserTest as test } from './test.ts'

// API seeds include private key material; never record traces, videos or failure images.
test.use({ trace: 'off', video: 'off', screenshot: 'off' })

test('Settings deletes only unused keys and recovers concurrent assignment and lost acknowledgement', async ({
  page,
  request,
}, info) => {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  const headers = { authorization: `Bearer ${token}` }
  const read = async () => {
    const response = await request.get(`${hub}/api/fleet`, { headers })
    expect(response.ok()).toBe(true)
    return (await response.json()) as FleetInventory
  }
  const label = `Delete ${randomUUID()}`
  const machineName = `Unshared ${randomUUID()}`
  const host = sshIdentity()
  try {
    await page.goto(app)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page
      .getByRole('navigation', { name: 'Settings sections' })
      .getByRole('link', { name: 'SSH keys', exact: true })
      .click()
    const section = page.locator('#fleet-key-settings')
    await section.getByRole('button', { name: 'Create SSH key', exact: true }).click()
    const create = page.getByRole('dialog', { name: 'Create SSH key', exact: true })
    await create.getByLabel('Key name', { exact: true }).fill(label)
    await create.getByRole('button', { name: 'Create key', exact: true }).click()
    await expect(create).toHaveCount(0)
    const key = (await read()).credentials.find((key) => key.label === label)
    if (!key) throw new Error('Created key must be persisted')
    const row = section.getByRole('group', { name: label, exact: true })
    const dialog = page.getByRole('dialog', { name: 'Delete SSH key', exact: true })
    const open = async () => {
      await row.getByRole('button', { name: `Actions for ${label}`, exact: true }).click()
      await page.getByRole('menuitem', { name: 'Delete key', exact: true }).click()
      await expect(dialog).toContainText(label)
      await expect(dialog).toContainText('0 machines')
    }
    const assign = async () => {
      const response = await request.post(`${hub}/api/fleet/machines`, {
        headers,
        data: {
          revision: (await read()).revision,
          machine: {
            name: machineName,
            endpoint: '192.0.2.25',
            port: 22,
            account: 'operator',
            credentialId: key.id,
            hostKey: host.publicKey,
            nodeIds: [],
          },
        },
      })
      expect(response.ok()).toBe(true)
    }
    const removeMachine = async () => {
      const current = await read()
      const machine = current.machines.find((machine) => machine.name === machineName)
      if (!machine) throw new Error('Assigned machine must exist')
      const response = await request.delete(`${hub}/api/fleet/machines/${machine.id}`, {
        headers,
        data: { revision: current.revision },
      })
      expect(response.ok()).toBe(true)
    }
    await open()
    const beforeCancel = await read()
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
    expect(await read()).toEqual(beforeCancel)
    await expect(
      row.getByRole('button', { name: `Actions for ${label}`, exact: true }),
    ).toBeFocused()

    // Assignment after opening cannot be adopted by the confirmation, even after polling.
    await open()
    await assign()
    await expect(
      section.getByRole('group', { name: label, exact: true, includeHidden: true }),
    ).toContainText(machineName)
    const refused = page.waitForResponse(
      (response) =>
        response.request().method() === 'DELETE' &&
        response.url().endsWith(`/api/fleet/credentials/${key.id}`),
    )
    await dialog.getByRole('button', { name: 'Delete key', exact: true }).click()
    const stale = await refused
    expect(stale.status()).toBe(409)
    expect((await stale.json()).conflict).toBe('revision')
    await expect(dialog).toContainText('Close and reopen')
    await expect(dialog.getByRole('button', { name: 'Delete key', exact: true })).toBeDisabled()
    await dialog.getByRole('button', { name: 'Cancel', exact: true }).click()
    await expect(row).toContainText('In use')
    await row.getByRole('button', { name: `Actions for ${label}`, exact: true }).click()
    await expect(page.getByRole('menuitem', { name: 'Delete key', exact: true })).toBeDisabled()
    const blockedPicture = info.outputPath('fleet-key-delete-blocked.png')
    await page.screenshot({ path: blockedPicture, animations: 'disabled' })
    await page.keyboard.press('Escape')
    // A fresh direct caller gets a definitive used-key refusal, not a stale revision.
    const used = await request.delete(`${hub}/api/fleet/credentials/${key.id}`, {
      headers,
      data: { revision: (await read()).revision },
    })
    expect(used.status()).toBe(409)
    expect((await used.json()).conflict).not.toBe('revision')
    await removeMachine()
    await expect(row).toContainText('Unused')
    await open()
    const confirmationPicture = info.outputPath('fleet-key-delete-confirmation.png')
    await page.screenshot({ path: confirmationPicture, animations: 'disabled' })
    await dialog.getByRole('button', { name: 'Delete key', exact: true }).click()
    await expect(dialog).toHaveCount(0)
    await expect(row).toHaveCount(0)
    await expect(section.getByRole('button', { name: 'Create SSH key', exact: true })).toBeFocused()
    expect((await read()).credentials.some((credential) => credential.id === key.id)).toBe(false)
    const afterPicture = info.outputPath('fleet-key-delete-after.png')
    await page.screenshot({ path: afterPicture, animations: 'disabled' })

    // Lose only the response to a real committed deletion. Polling cannot unlock writes.
    const generated = await request.post(`${hub}/api/fleet/credentials/generate`, {
      headers,
      data: { revision: (await read()).revision, label },
    })
    expect(generated.ok()).toBe(true)
    await expect(row).toBeVisible()
    await page.clock.install()
    let writes = 0
    await page.route('**/api/fleet/credentials/*', async (route) => {
      if (route.request().method() !== 'DELETE') return route.continue()
      writes++
      const response = await route.fetch()
      expect(response.ok()).toBe(true)
      await route.abort('failed')
    })
    await open()
    await dialog.getByRole('button', { name: 'Delete key', exact: true }).click()
    await expect(dialog).toContainText('Could not confirm the Fleet change')
    await expect(dialog.getByRole('button', { name: 'Delete key', exact: true })).toBeDisabled()
    await expect(
      section.getByRole('button', { name: 'Reload Fleet', exact: true, includeHidden: true }),
    ).toBeDisabled()
    await dialog.getByRole('button', { name: 'Close', exact: true }).click()
    await page.clock.runFor(6000)
    await expect(
      section.getByRole('button', { name: 'Create SSH key', exact: true }),
    ).toBeDisabled()
    await page.route('**/api/fleet', async (route) => route.abort('failed'))
    await section.getByRole('button', { name: 'Reload Fleet', exact: true }).click()
    await expect(section).toContainText('Failed to fetch')
    await expect(
      section.getByRole('button', { name: 'Create SSH key', exact: true }),
    ).toBeDisabled()
    await page.unroute('**/api/fleet')
    await section.getByRole('button', { name: 'Reload Fleet', exact: true }).click()
    await expect(section.getByRole('button', { name: 'Create SSH key', exact: true })).toBeEnabled()
    await expect(row).toHaveCount(0)
    expect(writes).toBe(1)
    expect((await read()).credentials.some((credential) => credential.label === label)).toBe(false)
  } finally {
    await page.unrouteAll({ behavior: 'wait' })
    for (const machine of (await read()).machines.filter(
      (machine) => machine.name === machineName,
    )) {
      const response = await request.delete(`${hub}/api/fleet/machines/${machine.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
    for (const key of (await read()).credentials.filter(
      (credential) => credential.label === label,
    )) {
      const response = await request.delete(`${hub}/api/fleet/credentials/${key.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
  }
})

test('Settings renames unused keys and recovers refused and uncertain renames without replay', async ({
  page,
  request,
}) => {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  const headers = { authorization: `Bearer ${token}` }
  const read = async () => {
    const response = await request.get(`${hub}/api/fleet`, { headers })
    expect(response.ok()).toBe(true)
    return (await response.json()) as FleetInventory
  }
  const prefix = `Rename ${randomUUID()}`
  let keyId = ''
  try {
    for (const suffix of ['unused', 'duplicate']) {
      const response = await request.post(`${hub}/api/fleet/credentials/generate`, {
        headers,
        data: { revision: (await read()).revision, label: `${prefix} ${suffix}` },
      })
      expect(response.ok()).toBe(true)
    }
    const before = await read()
    const key = before.credentials.find((credential) => credential.label === `${prefix} unused`)
    if (!key) throw new Error('Unused key seed must exist')
    keyId = key.id
    await page.goto(app)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page
      .getByRole('navigation', { name: 'Settings sections' })
      .getByRole('link', { name: 'SSH keys', exact: true })
      .click()
    const section = page.locator('#fleet-key-settings')
    const rename = page.getByRole('dialog', { name: 'Rename SSH key', exact: true })
    const open = async (label: string) => {
      const row = section.getByRole('group', { name: label, exact: true })
      await expect(row).toContainText('Unused')
      await row.getByRole('button', { name: `Actions for ${label}`, exact: true }).click()
      await page.getByRole('menuitem', { name: 'Rename', exact: true }).click()
    }
    await open(key.label)
    await rename.getByLabel('Key name', { exact: true }).fill(`${prefix} duplicate`)
    await rename.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(rename.getByRole('alert')).toBeVisible()
    await expect(rename.getByRole('button', { name: 'Save', exact: true })).toBeEnabled()
    expect((await read()).revision).toBe(before.revision)
    await rename.getByLabel('Key name', { exact: true }).fill(`${prefix} stale`)
    const concurrent = await request.patch(`${hub}/api/fleet/credentials/${key.id}`, {
      headers,
      data: { revision: before.revision, label: `${prefix} concurrent` },
    })
    expect(concurrent.ok()).toBe(true)
    await expect(
      section.getByRole('group', {
        name: `${prefix} concurrent`,
        exact: true,
        includeHidden: true,
      }),
    ).toHaveCount(1)
    await rename.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(rename).toContainText('Close and reopen')
    await expect(rename.getByRole('button', { name: 'Save', exact: true })).toBeDisabled()
    await rename.getByRole('button', { name: 'Cancel', exact: true }).click()
    await open(`${prefix} concurrent`)
    await rename.getByLabel('Key name', { exact: true }).fill(` ${prefix} renamed `)
    await rename.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(rename).toHaveCount(0)
    expect((await read()).credentials.find((credential) => credential.id === key.id)).toEqual({
      ...key,
      label: `${prefix} renamed`,
    })
    await page.clock.install()
    let writes = 0
    await page.route(`**/api/fleet/credentials/${key.id}`, async (route) => {
      writes++
      const response = await route.fetch()
      expect(response.ok()).toBe(true)
      await route.abort('failed')
    })
    await open(`${prefix} renamed`)
    await rename.getByLabel('Key name', { exact: true }).fill(`${prefix} uncertain`)
    await rename.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(rename).toContainText('Could not confirm the Fleet change')
    await rename.getByRole('button', { name: 'Close', exact: true }).click()
    await page.clock.runFor(6000)
    await expect(
      section.getByRole('button', { name: 'Create SSH key', exact: true }),
    ).toBeDisabled()
    await section.getByRole('button', { name: 'Reload Fleet', exact: true }).click()
    await expect(
      section.getByRole('group', { name: `${prefix} uncertain`, exact: true }),
    ).toBeVisible()
    await expect(section.getByRole('button', { name: 'Create SSH key', exact: true })).toBeEnabled()
    expect(writes).toBe(1)
    expect((await read()).machines).toEqual(before.machines)
  } finally {
    await page.unrouteAll({ behavior: 'wait' })
    for (const key of (await read()).credentials.filter(
      (credential) => credential.id === keyId || credential.label.startsWith(prefix),
    )) {
      const response = await request.delete(`${hub}/api/fleet/credentials/${key.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
  }
})

test('Settings browses real Fleet keys, references and public keys without exposing private material', async ({
  page,
  request,
}, info) => {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  const headers = { authorization: `Bearer ${token}` }
  const read = async () => {
    const response = await request.get(`${hub}/api/fleet`, { headers })
    expect(response.ok()).toBe(true)
    return (await response.json()) as FleetInventory
  }
  const label = `Settings key ${randomUUID()}`
  const names = [`Offline machine ${randomUUID()}`, `Unshared machine ${randomUUID()}`]
  const identity = sshIdentity()
  const host = sshIdentity()
  try {
    const initial = await read()
    const imported = await request.post(`${hub}/api/fleet/credentials`, {
      headers,
      data: { revision: initial.revision, label, privateKey: identity.privateKey },
    })
    expect(imported.ok()).toBe(true)
    const saved = (await imported.json()) as FleetInventory
    const key = saved.credentials.find((key) => key.label === label)
    if (!key) throw new Error('Imported credential must be present')
    expect(key.publicKey).toBe(identity.publicKey)
    expect(key).not.toHaveProperty('privateKey')
    for (const name of names) {
      const current = await read()
      const created = await request.post(`${hub}/api/fleet/machines`, {
        headers,
        data: {
          revision: current.revision,
          machine: {
            name,
            endpoint: '192.0.2.25',
            port: 22,
            account: 'operator',
            credentialId: key.id,
            hostKey: host.publicKey,
            nodeIds: [],
          },
        },
      })
      expect(created.ok()).toBe(true)
    }
    await page.goto(app)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    const navigation = page.getByRole('navigation', { name: 'Settings sections' })
    await navigation.getByRole('link', { name: 'SSH keys', exact: true }).click()
    const section = page.locator('#fleet-key-settings')
    const row = section.getByRole('group', { name: label, exact: true })
    await expect(row).toBeVisible()
    await expect(row).toContainText(key.algorithm)
    await expect(row).toContainText(key.fingerprint)
    await expect(row).toContainText('In use')
    for (const name of names) await expect(row).toContainText(name)
    await expect(section.getByRole('button', { name: 'Create SSH key', exact: true })).toBeVisible()
    await expect(section.locator('input[type="password"], textarea')).toHaveCount(0)
    const picture = info.outputPath('fleet-key-settings-after.png')
    await page.screenshot({ path: picture })
    await info.attach('Settings Fleet keys', { path: picture, contentType: 'image/png' })
    await row.getByRole('button', { name: `Actions for ${label}`, exact: true }).click()
    await page.getByRole('menuitem', { name: 'View public key', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: label, exact: true })
    await expect(dialog.getByLabel('Public key', { exact: true })).toHaveValue(key.publicKey)
    await expect(dialog).toContainText(key.algorithm)
    for (const name of names) await expect(dialog).toContainText(name)
    await expect(dialog).not.toContainText('PRIVATE KEY')
    await dialog.getByRole('button', { name: 'Copy public key', exact: true }).click()
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(key.publicKey)
    const publicPicture = info.outputPath('fleet-key-public-after.png')
    await page.screenshot({ path: publicPicture })
    await info.attach('Fleet public key', { path: publicPicture, contentType: 'image/png' })
    await dialog.getByRole('button', { name: 'Close', exact: true }).click()
    await expect(
      row.getByRole('button', { name: `Actions for ${label}`, exact: true }),
    ).toBeFocused()
    await expect(page.getByRole('dialog')).toHaveCount(0)
    const beforeRename = info.outputPath('fleet-key-rename-before.png')
    await page.screenshot({ path: beforeRename, animations: 'disabled' })
    await row.getByRole('button', { name: `Actions for ${label}`, exact: true }).click()
    await page.getByRole('menuitem', { name: 'Rename', exact: true }).click()
    const rename = page.getByRole('dialog', { name: 'Rename SSH key', exact: true })
    await expect(rename.getByLabel('Key name', { exact: true })).toHaveValue(label)
    await rename.getByLabel('Key name', { exact: true }).fill(`  ${label} renamed  `)
    const renamePicture = info.outputPath('fleet-key-rename-dialog.png')
    await page.screenshot({ path: renamePicture, animations: 'disabled' })
    await rename.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(rename).toHaveCount(0)
    const renamedRow = section.getByRole('group', { name: `${label} renamed`, exact: true })
    await expect(renamedRow).toBeVisible()
    for (const name of names) await expect(renamedRow).toContainText(name)
    const renamed = (await read()).credentials.find((credential) => credential.id === key.id)
    expect(renamed).toEqual({ ...key, label: `${label} renamed` })
    const afterRename = info.outputPath('fleet-key-rename-after.png')
    await page.screenshot({ path: afterRename, animations: 'disabled' })
    await navigation.getByRole('link', { name: 'SSH keys and signing', exact: true }).click()
    await expect(page.locator('#ssh-settings')).toBeVisible()
    await page.reload()
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await navigation.getByRole('link', { name: 'SSH keys', exact: true }).click()
    await expect(renamedRow).toBeVisible()
  } finally {
    for (const machine of (await read()).machines.filter((machine) =>
      names.includes(machine.name),
    )) {
      const response = await request.delete(`${hub}/api/fleet/machines/${machine.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
    for (const key of (await read()).credentials.filter(
      (key) => key.label === label || key.label === `${label} renamed`,
    )) {
      const response = await request.delete(`${hub}/api/fleet/credentials/${key.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
  }
})

test('Settings creates and imports reusable keys and recovers stale and unconfirmed writes without replay', async ({
  page,
  request,
}, info) => {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  const headers = { authorization: `Bearer ${token}` }
  const read = async () => {
    const response = await request.get(`${hub}/api/fleet`, { headers })
    expect(response.ok()).toBe(true)
    return (await response.json()) as FleetInventory
  }
  const prefix = `Settings create ${randomUUID()}`
  const generatedLabel = `${prefix} generated`
  const pasteLabel = `${prefix} paste`
  const encryptedLabel = `${prefix} encrypted`
  const pasted = sshIdentity()
  const encrypted = sshIdentity()
  const fixtureDirectory = await mkdtemp(join(tmpdir(), 'fleet-key-import-'))
  const fixturePath = join(fixtureDirectory, 'id_ed25519')
  const fixturePassphrase = 'browser-test-only-passphrase'
  await writeFile(fixturePath, encrypted.privateKey, { mode: 0o600 })
  execFileSync('ssh-keygen', ['-p', '-P', '', '-N', fixturePassphrase, '-f', fixturePath], {
    stdio: 'pipe',
  })
  const encryptedText = await readFile(fixturePath, 'utf8')
  expect(encryptedText).not.toBe(encrypted.privateKey)
  try {
    const initial = await read()
    await page.goto(app)
    await page.getByRole('button', { name: 'Settings', exact: true }).click()
    await page
      .getByRole('navigation', { name: 'Settings sections' })
      .getByRole('link', { name: 'SSH keys', exact: true })
      .click()
    const section = page.locator('#fleet-key-settings')
    await section.getByRole('button', { name: 'Create SSH key', exact: true }).click()
    const create = page.getByRole('dialog', { name: 'Create SSH key', exact: true })
    await create.getByLabel('Key name', { exact: true }).fill(generatedLabel)
    await expect(create).toContainText('Ed25519')
    const createPicture = info.outputPath('fleet-key-create-after.png')
    await page.screenshot({ path: createPicture })
    await create.getByRole('button', { name: 'Create key', exact: true }).click()
    await expect(create).toHaveCount(0)
    let current = await read()
    const generated = current.credentials.find((key) => key.label === generatedLabel)
    expect(generated?.algorithm).toBe('ssh-ed25519')
    expect(generated?.publicKey).toMatch(/^ssh-ed25519 /)
    expect(generated).not.toHaveProperty('privateKey')
    expect(current.machines).toEqual(initial.machines)

    await section.getByRole('button', { name: 'Import SSH key', exact: true }).click()
    const importing = page.getByRole('dialog', { name: 'Import SSH key', exact: true })
    await importing.getByLabel('Key name', { exact: true }).fill(pasteLabel)
    await expect(importing.getByLabel('SSH private key', { exact: true })).toHaveValue('')
    await expect(importing.getByLabel('Passphrase', { exact: true })).toHaveValue('')
    // This is the only import-form capture: no private material or passphrase has been entered.
    const importPicture = info.outputPath('fleet-key-import-empty-after.png')
    await page.screenshot({ path: importPicture })
    await importing.getByLabel('SSH private key', { exact: true }).fill('not an OpenSSH key')
    await importing.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(importing.getByRole('alert')).toBeVisible()
    await expect(importing.getByRole('button', { name: 'Import key', exact: true })).toBeEnabled()
    await importing.getByLabel('SSH private key', { exact: true }).fill(pasted.privateKey)
    await importing.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(importing).toHaveCount(0)
    expect((await read()).credentials.find((key) => key.label === pasteLabel)?.publicKey).toBe(
      pasted.publicKey,
    )

    await section.getByRole('button', { name: 'Import SSH key', exact: true }).click()
    await importing.getByLabel('Key name', { exact: true }).fill(encryptedLabel)
    await importing.getByLabel('Key file', { exact: true }).setInputFiles(fixturePath)
    await expect(importing.getByLabel('SSH private key', { exact: true })).toHaveValue(
      encryptedText,
    )
    await importing.getByLabel('Passphrase', { exact: true }).fill('wrong-passphrase')
    await importing.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(importing.getByRole('alert')).toBeVisible()
    await expect(importing.getByLabel('SSH private key', { exact: true })).toHaveValue(
      encryptedText,
    )
    await importing.getByLabel('Passphrase', { exact: true }).fill(fixturePassphrase)
    await importing.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(importing).toHaveCount(0)
    expect((await read()).credentials.find((key) => key.label === encryptedLabel)?.publicKey).toBe(
      encrypted.publicKey,
    )
    // A duplicate identity is a definitive refusal, and dismissal clears both secret inputs.
    await section.getByRole('button', { name: 'Import SSH key', exact: true }).click()
    await importing.getByLabel('Key name', { exact: true }).fill(`${prefix} duplicate`)
    await importing.getByLabel('SSH private key', { exact: true }).fill(pasted.privateKey)
    await importing.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(importing.getByRole('alert')).toBeVisible()
    await expect(importing.getByRole('button', { name: 'Import key', exact: true })).toBeEnabled()
    await importing.getByRole('button', { name: 'Cancel', exact: true }).click()
    await section.getByRole('button', { name: 'Import SSH key', exact: true }).click()
    await expect(importing.getByLabel('SSH private key', { exact: true })).toHaveValue('')
    await expect(importing.getByLabel('Passphrase', { exact: true })).toHaveValue('')
    await importing.getByRole('button', { name: 'Cancel', exact: true }).click()

    // A real concurrent transaction invalidates the draft, including after polling updates the list.
    await section.getByRole('button', { name: 'Create SSH key', exact: true }).click()
    await create.getByLabel('Key name', { exact: true }).fill(`${prefix} stale`)
    current = await read()
    const concurrent = await request.post(`${hub}/api/fleet/credentials/generate`, {
      headers,
      data: { revision: current.revision, label: `${prefix} concurrent` },
    })
    expect(concurrent.ok()).toBe(true)
    await expect(
      section.getByRole('group', {
        name: `${prefix} concurrent`,
        exact: true,
        includeHidden: true,
      }),
    ).toHaveCount(1)
    await create.getByRole('button', { name: 'Create key', exact: true }).click()
    await expect(create).toContainText('Close and reopen')
    await expect(create.getByRole('button', { name: 'Create key', exact: true })).toBeDisabled()
    await create.getByRole('button', { name: 'Cancel', exact: true }).click()

    // hubd commits the real write; only its acknowledgement is lost at the browser boundary.
    await page.clock.install()
    let writes = 0
    await page.route('**/api/fleet/credentials/generate', async (route) => {
      writes++
      const response = await route.fetch()
      expect(response.ok()).toBe(true)
      await route.abort('failed')
    })
    await section.getByRole('button', { name: 'Create SSH key', exact: true }).click()
    await create.getByLabel('Key name', { exact: true }).fill(`${prefix} uncertain`)
    await create.getByRole('button', { name: 'Create key', exact: true }).click()
    await expect(create).toContainText('Could not confirm the Fleet change')
    await expect(
      section.getByRole('button', { name: 'Reload Fleet', exact: true, includeHidden: true }),
    ).toBeDisabled()
    await create.getByRole('button', { name: 'Close', exact: true }).click()
    await page.clock.runFor(6000)
    await expect(
      section.getByRole('button', { name: 'Create SSH key', exact: true }),
    ).toBeDisabled()
    // Explicit recovery failures retain the write lock.
    await page.route('**/api/fleet', async (route) => route.abort('failed'))
    await section.getByRole('button', { name: 'Reload Fleet', exact: true }).click()
    await expect(section).toContainText('Failed to fetch')
    await expect(
      section.getByRole('button', { name: 'Import SSH key', exact: true }),
    ).toBeDisabled()
    await page.unroute('**/api/fleet')
    await section.getByRole('button', { name: 'Reload Fleet', exact: true }).click()
    await expect(section.getByRole('button', { name: 'Create SSH key', exact: true })).toBeEnabled()
    await expect(
      section.getByRole('group', { name: `${prefix} uncertain`, exact: true }),
    ).toBeVisible()
    expect(writes).toBe(1)
    await page.unroute('**/api/fleet/credentials/generate')
    // Machine creation can reuse all Settings keys; canceling the draft retains them.
    await page.getByRole('button', { name: 'Fleet', exact: true }).click()
    await page.getByRole('button', { name: 'Add machine', exact: true }).click()
    const editor = page.getByRole('dialog', { name: 'Add machine', exact: true })
    await editor.getByRole('tab', { name: 'Existing', exact: true }).click()
    const choice = editor.getByRole('combobox', { name: 'SSH key', exact: true })
    await choice.click()
    await page.getByRole('option', { name: pasteLabel, exact: true }).click()
    await expect(editor.getByLabel('Public key', { exact: true })).toHaveValue(pasted.publicKey)
    for (const label of [generatedLabel, encryptedLabel]) {
      await choice.click()
      await expect(page.getByRole('option', { name: label, exact: true })).toBeVisible()
      await page.keyboard.press('Escape')
    }
    await editor.getByRole('button', { name: 'Cancel', exact: true }).click()
    const final = await read()
    expect(final.machines).toEqual(initial.machines)
    expect(final.credentials.filter((key) => key.label.startsWith(prefix))).toHaveLength(5)
  } finally {
    await page.unrouteAll({ behavior: 'wait' })
    for (const key of (await read()).credentials.filter((key) => key.label.startsWith(prefix))) {
      const response = await request.delete(`${hub}/api/fleet/credentials/${key.id}`, {
        headers,
        data: { revision: (await read()).revision },
      })
      expect(response.ok()).toBe(true)
    }
    await rm(fixtureDirectory, { recursive: true })
  }
})
