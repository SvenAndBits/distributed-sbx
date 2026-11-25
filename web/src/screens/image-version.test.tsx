// @vitest-environment jsdom
import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'

import { createClient } from '../api/client.ts'
import { ImageVersionDialog } from './image-version.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close()
})

/** Waits for an answer from the loopback hub to reach the screen. */
async function settle(done: () => boolean) {
  for (let attempt = 0; attempt < 200; attempt += 1) {
    if (done()) return
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 10))
    })
  }
  throw new Error('the dialog never settled')
}

const lifecycle = {
  topicId: 'tpc_1',
  state: 'ready',
  generation: 3,
  revision: 7,
  imageTag: '2.1.0',
  profile: {},
}

async function open() {
  const resets: Record<string, unknown>[] = []
  const accepted: number[] = []
  const server = createServer((request, response) => {
    const url = request.url ?? ''
    const json = (status: number, body: unknown) =>
      response.writeHead(status, { 'content-type': 'application/json' }).end(JSON.stringify(body))
    if (url.endsWith('/sandbox/images'))
      return json(200, {
        current: '2.1.0',
        versions: ['2.1.0', '2.0.0'],
        harnesses: { '2.1.0': ['claude-code', 'opencode'], '2.0.0': ['claude-code', 'opencode'] },
      })
    if (url.endsWith('/reset')) {
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        resets.push(JSON.parse(Buffer.concat(chunks).toString()))
        response.writeHead(204).end()
      })

      return
    }

    return json(200, lifecycle)
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  const api = createClient(`http://127.0.0.1:${(server.address() as AddressInfo).port}`)
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <ImageVersionDialog
        api={api}
        topic={{ id: 'tpc_1', name: 'distributed' }}
        onCancel={() => undefined}
        onAccepted={() => accepted.push(1)}
      />,
    ),
  )
  const button = (text: string) =>
    [...document.querySelectorAll('button')].find((candidate) => candidate.textContent === text)
  const dialog = () => document.querySelector('[role="dialog"], [role="alertdialog"]')
  cleanup.push(async () => {
    await act(async () => root.unmount())
    host.remove()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  })

  return { resets, accepted, button, dialog }
}

/** Picks a version out of the open picker. */
async function choose(version: string) {
  const trigger = document.querySelector<HTMLElement>('[aria-label="Image"]')
  if (!trigger) throw new Error('no picker')
  await act(async () => trigger.click())
  const option = [...document.querySelectorAll('[role="option"]')].find(
    (candidate) => candidate.textContent === version,
  )
  if (!(option instanceof HTMLElement)) throw new Error(`no ${version} option`)
  await act(async () => option.click())
}

it('opens on the version the topic is pinned to and offers nothing until it moves', async () => {
  const page = await open()
  await settle(() => document.querySelector('[aria-label="Image"]') !== null)
  expect(page.dialog()?.textContent).toContain('distributed · ready · image 2.1.0')
  // Half the field, because the choice is a version number. jsdom measures
  // nothing, so the width is asserted as the rule that sets it.
  expect(document.querySelector('[aria-label="Image"]')?.className).toContain('w-1/2')
  expect(page.button('Continue')?.disabled).toBe(true)

  await choose('2.0.0')
  expect(page.button('Continue')?.disabled).toBe(false)
})

it('asks about the rebuild, names the move, and sends the chosen version with it', async () => {
  const page = await open()
  await settle(() => document.querySelector('[aria-label="Image"]') !== null)
  await choose('2.0.0')

  const advance = page.button('Continue')
  if (!advance) throw new Error('no Continue')
  await act(async () => advance.click())
  await settle(() => page.dialog()?.textContent?.includes('revision 7') === true)
  const question = page.dialog()
  expect(question?.textContent).toContain('image 2.1.0 → 2.0.0')
  expect(question?.textContent).toContain('rebuilt from image 2.0.0')

  // Back is the way to the picker, and it changes nothing on the hub.
  const back = page.button('Back')
  if (!back) throw new Error('no Back')
  await act(async () => back.click())
  expect(document.querySelector('[aria-label="Image"]')).not.toBeNull()
  expect(page.resets).toHaveLength(0)

  await act(async () => page.button('Continue')?.click())
  await settle(() => page.dialog()?.textContent?.includes('revision 7') === true)
  await act(async () => page.button('Destroy & recreate')?.click())
  await settle(() => page.accepted.length === 1)
  expect(page.resets).toEqual([{ mode: 'hard', expectedRevision: 7, imageTag: '2.0.0' }])
})
