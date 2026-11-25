import { randomUUID } from 'node:crypto'
import { sshIdentity } from '../src/api/ssh-fixture.test-support.ts'
import type { FleetInventory, NodeView } from '../src/api/types.ts'
import { type APIRequestContext, expect, browserTest as test } from './test.ts'

// Private import drafts must not enter automatic trace, video or failure images.
test.use({ trace: 'off', video: 'off', screenshot: 'off' })

function environment() {
  const app = process.env.DISTRIBUTED_BROWSER_APP
  const hub = process.env.DISTRIBUTED_BROWSER_HUB
  const token = process.env.DISTRIBUTED_BROWSER_TOKEN
  if (!app || !hub || !token)
    throw new Error('The real browser app and authenticated hub are required')
  return { app, hub, headers: { authorization: `Bearer ${token}` } }
}

async function inventory(request: APIRequestContext) {
  const env = environment()
  const response = await request.get(`${env.hub}/api/fleet`, { headers: env.headers })
  expect(response.ok()).toBe(true)
  return (await response.json()) as FleetInventory
}

test('long valid machine names and labels stay within cards and machine pages', async ({
  page,
  request,
}) => {
  const env = environment()
  const nameBytesLimit = 128
  const aliasBytesLimit = 128
  const descriptionBytesLimit = 512
  const name = 'N'.repeat(nameBytesLimit)
  const alias = 'A'.repeat(aliasBytesLimit)
  const description = 'D'.repeat(descriptionBytesLimit)
  const label = `wrapping-${randomUUID()}`
  let machineId = ''
  let credentialId = ''
  try {
    let current = await inventory(request)
    const credential = await request.post(`${env.hub}/api/fleet/credentials/generate`, {
      headers: env.headers,
      data: { revision: current.revision, label },
    })
    expect(credential.ok()).toBe(true)
    current = (await credential.json()) as FleetInventory
    const key = current.credentials.find((one) => one.label === label)
    if (!key) throw new Error('The generated Fleet credential is required')
    credentialId = key.id
    const created = await request.post(`${env.hub}/api/fleet/machines`, {
      headers: env.headers,
      data: {
        revision: current.revision,
        machine: {
          name,
          aliases: [alias],
          description,
          endpoint: '127.0.0.1',
          port: 22,
          account: 'builder',
          credentialId,
          hostKey: sshIdentity().publicKey,
          nodeIds: [],
        },
      },
    })
    expect(created.ok()).toBe(true)
    current = (await created.json()) as FleetInventory
    const machine = current.machines.find((one) => one.name === name)
    if (!machine) throw new Error('The long-label Fleet machine is required')
    machineId = machine.id
    expect(machine.aliases).toEqual([alias])
    expect(machine.description).toBe(description)
    await page.goto(env.app)
    await page.getByRole('button', { name: 'Fleet', exact: true }).click()
    for (const width of [1280, 480]) {
      await page.setViewportSize({ width, height: 720 })
      const card = page.getByRole('listitem', { name, exact: true })
      await expect(card).toBeVisible()
      await page.evaluate(async () => {
        await document.fonts.ready
      })
      expect(
        await card.evaluate(
          (element) => element.clientWidth > 0 && element.scrollWidth <= element.clientWidth,
        ),
      ).toBe(true)
      await card.getByRole('button', { name: `Open ${name}`, exact: true }).click()
      const heading = page.getByRole('heading', { name, exact: true })
      await expect(heading).toBeVisible()
      expect(
        await heading.evaluate(
          (element) => element.clientWidth > 0 && element.scrollWidth <= element.clientWidth,
        ),
      ).toBe(true)
      const details = page.getByRole('main', { name: `${name} machine`, exact: true })
      expect(await details.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(
        true,
      )
      await details.getByRole('button', { name: '← Fleet', exact: true }).click()
    }
  } finally {
    if (machineId) {
      const current = await inventory(request)
      const removed = await request.delete(`${env.hub}/api/fleet/machines/${machineId}`, {
        headers: env.headers,
        data: { revision: current.revision },
      })
      expect(removed.ok()).toBe(true)
    }
    if (credentialId) {
      const current = await inventory(request)
      const removed = await request.delete(`${env.hub}/api/fleet/credentials/${credentialId}`, {
        headers: env.headers,
        data: { revision: current.revision },
      })
      expect(removed.ok()).toBe(true)
    }
  }
})

test('Fleet persists machines without policy and edits eligible nodes through real hubd', async ({
  page,
  request,
}, info) => {
  const env = environment()
  const name = `fleet-${randomUUID()}`
  const aliases = [`builder-${randomUUID()}`, `release-${randomUUID()}`]
  const description = 'Build and release machine'
  const label = `credential-${randomUUID()}`
  const generatedLabel = `generated-${randomUUID()}`
  const reusedLabel = `reused-${randomUUID()}`
  const reusedName = `reused-machine-${randomUUID()}`
  const credentialLabels = new Set([label, generatedLabel, reusedLabel])
  const machineNames = new Set([name, reusedName])
  const identity = sshIdentity()
  const host = sshIdentity()
  const nodesResponse = await request.get(`${env.hub}/api/nodes`, { headers: env.headers })
  expect(nodesResponse.ok()).toBe(true)
  const nodes = (await nodesResponse.json()) as NodeView[]
  const owner = nodes.find((node) => node.connected)
  if (!owner) throw new Error('Fleet browser proof requires an enrolled connected node')
  try {
    await page.goto(env.app)
    await page.getByRole('button', { name: 'Fleet', exact: true }).click()
    const screen = page.getByRole('main', { name: 'Fleet management', exact: true })
    await expect(screen.getByText('No machines', { exact: true })).toBeVisible()
    const emptyPicture = info.outputPath('fleet-empty.png')
    await page.screenshot({ path: emptyPicture })
    await info.attach('Fleet empty', { path: emptyPicture, contentType: 'image/png' })
    await screen.getByRole('button', { name: 'Add machine', exact: true }).click()
    const editor = page.getByRole('dialog', { name: 'Add machine', exact: true })
    await expect(editor.getByRole('combobox', { name: 'Access policy', exact: true })).toHaveCount(
      0,
    )
    const initialPort = editor.getByRole('textbox', { name: 'Port', exact: true })
    await expect(initialPort).toHaveValue('22')
    await initialPort.click()
    await initialPort.press('ControlOrMeta+A')
    await initialPort.pressSequentially('2222')
    await expect(initialPort).toHaveValue('2222')
    await initialPort.press('ControlOrMeta+A')
    await initialPort.press('Backspace')
    await expect(initialPort).toHaveValue('')
    await initialPort.fill('22')
    await expect(initialPort).toHaveValue('22')
    await initialPort.fill('')
    await expect(initialPort).toHaveValue('')
    await initialPort.fill('22')
    await expect(initialPort).toHaveValue('22')
    await editor.getByLabel('Machine name', { exact: true }).fill(name)
    await editor.getByLabel('Aliases', { exact: true }).fill(` ${aliases.join(' , ')} `)
    await editor.getByLabel('Description', { exact: true }).fill(description)
    await editor.getByLabel('SSH host', { exact: true }).fill('10.40.2.18')
    await editor.getByLabel('SSH account', { exact: true }).fill('diagnostics')
    await expect(editor.getByRole('tab', { name: 'Create', exact: true })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    await editor.getByRole('tab', { name: 'Create', exact: true }).focus()
    await page.keyboard.press('ArrowRight')
    // Base UI defaults to manual activation: arrows focus, Enter selects the tab.
    await expect(editor.getByRole('tab', { name: 'Import', exact: true })).toBeFocused()
    await page.keyboard.press('Enter')
    await expect(editor.getByRole('tab', { name: 'Import', exact: true })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    await editor.getByLabel('Key name', { exact: true }).fill(label)
    // The empty Import tab contains no private material and is safe to capture for UI review.
    const importPicture = info.outputPath('fleet-key-import-after.png')
    await page.screenshot({ path: importPicture })
    await info.attach('Fleet key import', { path: importPicture, contentType: 'image/png' })
    await editor.getByLabel('Key file', { exact: true }).setInputFiles({
      name: 'id_ed25519',
      mimeType: 'application/octet-stream',
      buffer: Buffer.from(identity.privateKey),
    })
    await expect(editor.getByLabel('SSH private key', { exact: true })).toHaveValue(
      identity.privateKey,
    )
    await expect(editor.getByRole('button', { name: 'Replace', exact: true })).toBeVisible()
    await expect(editor.getByText('id_ed25519', { exact: true })).toHaveCSS(
      'text-transform',
      'none',
    )
    await editor.getByRole('button', { name: 'Details on SSH private key', exact: true }).click()
    await expect(page.getByText('BEGIN', { exact: false })).toBeVisible()
    await page.keyboard.press('Escape')
    await editor.getByRole('button', { name: 'Details on SSH host key', exact: true }).click()
    await expect(
      page.getByText('cat /etc/ssh/ssh_host_ed25519_key.pub', { exact: true }),
    ).toBeVisible()
    await page.keyboard.press('Escape')
    const beforeImport = await inventory(request)
    await editor.getByRole('button', { name: 'Import key', exact: true }).click()
    await expect(editor.getByLabel('Public key', { exact: true })).toHaveValue(identity.publicKey)
    await expect(editor.getByLabel('SSH private key', { exact: true })).toHaveCount(0)
    const imported = await inventory(request)
    expect(imported.revision).toBe(beforeImport.revision + 1)
    expect(imported.machines).toEqual(beforeImport.machines)
    await editor.getByLabel('SSH host key', { exact: true }).fill(host.publicKey)
    await editor
      .getByRole('checkbox', { name: owner.displayName || owner.name, exact: true })
      .check()
    await editor.getByRole('button', { name: 'Add machine', exact: true }).click()
    await expect(editor).toHaveCount(0)
    const card = screen.getByRole('listitem', { name, exact: true })
    await expect(card).toContainText('diagnostics')
    await expect(card).toContainText('10.40.2.18:22')
    for (const alias of aliases) await expect(card).toContainText(alias)
    await expect(card).toContainText(description)
    await expect(card).not.toContainText(host.publicKey)
    await expect(card).not.toContainText(label)
    await expect(screen.getByRole('searchbox')).toHaveCount(0)
    const persisted = await inventory(request)
    const saved = persisted.machines.find((machine) => machine.name === name)
    expect(saved?.nodeIds).toEqual([owner.id])
    expect(saved?.aliases).toEqual(aliases)
    expect(saved?.description).toBe(description)
    expect(saved).not.toHaveProperty('policy')
    expect(persisted.credentials.find((credential) => credential.label === label)?.publicKey).toBe(
      identity.publicKey,
    )

    // Evidence captures the real product only after the private editor is unmounted.
    const picture = info.outputPath('fleet-management.png')
    await page.screenshot({ path: picture })
    await info.attach('Fleet management', { path: picture, contentType: 'image/png' })
    await card.getByRole('button', { name: `Open ${name}`, exact: true }).focus()
    await page.keyboard.press('Enter')
    const detail = page.getByRole('main', { name: `${name} machine`, exact: true })
    await expect(detail.getByRole('heading', { name, exact: true })).toBeFocused()
    await expect(detail).toContainText(host.publicKey)
    await expect(detail).toContainText(label)
    await expect(detail.getByRole('region', { name: 'Linked nodes' })).toContainText(
      owner.displayName || owner.name,
    )
    const detailPicture = info.outputPath('fleet-machine.png')
    await page.screenshot({ path: detailPicture })
    await info.attach('Fleet machine page', { path: detailPicture, contentType: 'image/png' })
    await page.reload()
    await expect(detail).toBeVisible()
    await expect(detail).toContainText(host.publicKey)
    await detail.getByRole('button', { name: `Edit ${name}`, exact: true }).click()
    await expect(page.getByRole('dialog', { name: 'Edit machine' })).toBeVisible()
    await page.getByRole('button', { name: 'Cancel', exact: true }).click()
    await page.goBack()
    await expect(card).toBeVisible()
    await expect(card.getByRole('button', { name: `Open ${name}`, exact: true })).toBeFocused()
    await card.getByRole('button', { name: `Open ${name}`, exact: true }).click()
    await detail.getByRole('button', { name: '← Fleet', exact: true }).click()
    await card.getByRole('button', { name: `Actions for ${name}`, exact: true }).click()
    await page.getByRole('menuitem', { name: `Edit ${name}`, exact: true }).click()
    const edit = page.getByRole('dialog', { name: 'Edit machine', exact: true })
    await expect(edit.getByLabel('Aliases', { exact: true })).toHaveValue(aliases.join(', '))
    await expect(edit.getByLabel('Description', { exact: true })).toHaveValue(description)
    const editedAliases = [`updated-${randomUUID()}`]
    await edit.getByLabel('Aliases', { exact: true }).fill(` ${editedAliases[0]} `)
    await edit.getByLabel('Description', { exact: true }).fill('Updated build machine')
    await expect(edit.getByRole('tab', { name: 'Existing', exact: true })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    await expect(edit.getByRole('combobox', { name: 'SSH key', exact: true })).toContainText(label)
    await edit.getByLabel('SSH host', { exact: true }).fill('2001:db8::2')
    const port = edit.getByLabel('Port', { exact: true })
    await expect(port).toHaveValue('22')
    // Playwright selects before focusing in fill(). Base UI's first-focus
    // handler moves the caret to the end, so focus before selecting to replace.
    await port.focus()
    await port.fill('2222')
    await expect(port).toHaveValue('2222')
    await edit.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(edit).toHaveCount(0)
    await expect(card).toContainText('[2001:db8::2]:2222')
    const updated = (await inventory(request)).machines.find((machine) => machine.name === name)
    expect(updated?.aliases).toEqual(editedAliases)
    expect(updated?.description).toBe('Updated build machine')
    await card.getByRole('button', { name: `Actions for ${name}`, exact: true }).click()
    await page.getByRole('menuitem', { name: `Remove ${name}`, exact: true }).click()
    await page
      .getByRole('alertdialog', { name: 'Remove machine', exact: true })
      .getByRole('button', { name: 'Remove', exact: true })
      .click()
    await expect(card).toHaveCount(0)

    // Generation persists a public credential before the machine transaction.
    await screen.getByRole('button', { name: 'Add machine', exact: true }).click()
    await editor.getByLabel('Key name', { exact: true }).fill(generatedLabel)
    const beforeGenerate = await inventory(request)
    await editor.getByRole('button', { name: 'Create key', exact: true }).click()
    const publicKey = editor.getByLabel('Public key', { exact: true })
    await expect(publicKey).toHaveValue(/^ssh-ed25519 /)
    const generated = await inventory(request)
    const generatedKey = generated.credentials.find((key) => key.label === generatedLabel)
    expect(generatedKey).toBeDefined()
    expect(generatedKey?.publicKey).toBe(await publicKey.inputValue())
    expect(generated.revision).toBe(beforeGenerate.revision + 1)
    expect(generated.machines).toEqual(beforeGenerate.machines)
    expect(generatedKey).not.toHaveProperty('privateKey')
    const generatedPicture = info.outputPath('fleet-key-created.png')
    await page.screenshot({ path: generatedPicture })
    await info.attach('Fleet generated public key', {
      path: generatedPicture,
      contentType: 'image/png',
    })
    await editor.getByLabel('Machine name', { exact: true }).fill(name)
    await editor.getByLabel('SSH host', { exact: true }).fill('10.40.2.19')
    await editor.getByLabel('SSH account', { exact: true }).fill('diagnostics')
    await editor.getByLabel('SSH host key', { exact: true }).fill(host.publicKey)
    await editor
      .getByRole('checkbox', { name: owner.displayName || owner.name, exact: true })
      .check()
    await editor.getByRole('button', { name: 'Add machine', exact: true }).click()
    await expect(editor).toHaveCount(0)
    const generatedMachine = await inventory(request)
    expect(generatedMachine.revision).toBe(generated.revision + 1)
    expect(generatedMachine.machines.find((machine) => machine.name === name)?.credentialId).toBe(
      generatedKey?.id,
    )
    await page.reload()
    await page.getByRole('button', { name: 'Fleet', exact: true }).click()
    await card.getByRole('button', { name: `Actions for ${name}`, exact: true }).click()
    await page.getByRole('menuitem', { name: `Edit ${name}`, exact: true }).click()
    await expect(edit.getByRole('combobox', { name: 'SSH key', exact: true })).toContainText(
      generatedLabel,
    )
    await expect(edit.getByLabel('Public key', { exact: true })).toHaveValue(
      generatedKey?.publicKey ?? '',
    )
    await edit.getByLabel('SSH account', { exact: true }).fill('generated-login')
    await edit.getByRole('button', { name: 'Save', exact: true }).click()
    await expect(edit).toHaveCount(0)
    expect(
      (await inventory(request)).machines.find((machine) => machine.name === name)?.credentialId,
    ).toBe(generatedKey?.id)

    // Cancel does not roll back a committed credential; Existing can reuse it.
    await screen.getByRole('button', { name: 'Add machine', exact: true }).click()
    await editor.getByLabel('Key name', { exact: true }).fill(reusedLabel)
    await editor.getByRole('button', { name: 'Create key', exact: true }).click()
    await expect(editor.getByLabel('Public key', { exact: true })).toHaveValue(/^ssh-ed25519 /)
    await editor.getByRole('button', { name: 'Cancel', exact: true }).click()
    const canceled = await inventory(request)
    const reusedKey = canceled.credentials.find((key) => key.label === reusedLabel)
    expect(reusedKey).toBeDefined()
    expect(reusedKey?.publicKey).not.toBe(generatedKey?.publicKey)
    await screen.getByRole('button', { name: 'Add machine', exact: true }).click()
    await editor.getByRole('tab', { name: 'Existing', exact: true }).click()
    await expect(editor.getByRole('button', { name: 'Add machine', exact: true })).toBeDisabled()
    await editor.getByRole('combobox', { name: 'SSH key', exact: true }).click()
    await page.getByRole('option', { name: reusedLabel, exact: false }).click()
    await expect(editor.getByLabel('Public key', { exact: true })).toHaveValue(
      reusedKey?.publicKey ?? '',
    )
    await editor.getByLabel('Machine name', { exact: true }).fill(reusedName)
    await editor.getByLabel('SSH host', { exact: true }).fill('10.40.2.20')
    await editor.getByLabel('SSH account', { exact: true }).fill('diagnostics')
    await editor.getByLabel('SSH host key', { exact: true }).fill(host.publicKey)
    await editor
      .getByRole('checkbox', { name: owner.displayName || owner.name, exact: true })
      .check()
    await editor.getByRole('button', { name: 'Add machine', exact: true }).click()
    await expect(editor).toHaveCount(0)
    const reused = await inventory(request)
    expect(reused.revision).toBe(canceled.revision + 1)
    expect(reused.machines.find((machine) => machine.name === reusedName)?.credentialId).toBe(
      reusedKey?.id,
    )
    const reusedCard = screen.getByRole('listitem', { name: reusedName, exact: true })
    await reusedCard.getByRole('button', { name: `Actions for ${reusedName}`, exact: true }).focus()
    await page.keyboard.press('Enter')
    await expect(page.getByRole('menuitem', { name: `Edit ${name}`, exact: true })).toHaveCount(0)
    await page.getByRole('menuitem', { name: `Edit ${reusedName}`, exact: true }).click()
    await expect(edit.getByLabel('Machine name', { exact: true })).toHaveValue(reusedName)
    await edit.getByRole('button', { name: 'Cancel', exact: true }).click()
  } finally {
    let current = await inventory(request)
    for (const machine of current.machines.filter((machine) => machineNames.has(machine.name))) {
      current = await inventory(request)
      const removed = await request.delete(`${env.hub}/api/fleet/machines/${machine.id}`, {
        headers: env.headers,
        data: { revision: current.revision },
      })
      expect(removed.ok()).toBe(true)
      current = (await removed.json()) as FleetInventory
    }
    current = await inventory(request)
    for (const credential of current.credentials.filter((credential) =>
      credentialLabels.has(credential.label),
    )) {
      current = await inventory(request)
      const removed = await request.delete(`${env.hub}/api/fleet/credentials/${credential.id}`, {
        headers: env.headers,
        data: { revision: current.revision },
      })
      expect(removed.ok()).toBe(true)
      current = (await removed.json()) as FleetInventory
    }
  }
})
