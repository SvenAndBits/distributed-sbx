// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import type { NodeView, ProjectMove } from '../api/types.ts'
import { ProjectMoveNotices } from './project-moves.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

afterEach(() => {
  document.body.innerHTML = ''
})

const found: ProjectMove = {
  id: 1,
  projectId: 1,
  provider: 'github',
  instance: 'https://github.com',
  from: 'Oldco/build-runners',
  to: 'newco/build-runners',
  upstreamId: 774120331,
  refused: false,
  detectedAt: new Date().toISOString(),
  nodes: [],
}

async function mount(moves: ProjectMove[], moving: string[] = []) {
  const onMove = vi.fn()
  const onRetry = vi.fn()
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const nodes: NodeView[] = []
  await act(async () => {
    root.render(
      <ProjectMoveNotices
        moves={moves}
        nodes={nodes}
        moving={moving}
        onMove={onMove}
        onRetry={onRetry}
      />,
    )
  })

  return { host, onMove, onRetry }
}

it('offers Move and nothing to dismiss', async () => {
  const { host, onMove } = await mount([found])

  const buttons = [...host.querySelectorAll('button')]
  expect(buttons.map((button) => button.textContent)).toEqual(['Move'])
  expect(host.textContent).toContain('Oldco/build-runners moved to newco/build-runners')
  expect(host.textContent).toContain('project · github')

  await act(async () => {
    buttons[0]?.click()
  })
  expect(onMove).toHaveBeenCalledWith('1')
})

it('holds the button while the move runs', async () => {
  const { host } = await mount([found], ['1'])

  const button = host.querySelector('button')
  expect(button?.textContent).toBe('Moving…')
  expect(button?.disabled).toBe(true)
  expect(host.querySelector('[aria-label="Move progress"]')?.textContent).toContain('hubd')
})

it('draws nothing once there is no move', async () => {
  const { host } = await mount([])

  expect(host.innerHTML).toBe('')
})

it('offers Try again, not Move, on a refused move, and holds it while GitHub is asked', async () => {
  const refused = { ...found, refused: true, targetUpstreamId: 902118554 }
  const { host, onMove, onRetry } = await mount([refused])

  const buttons = [...host.querySelectorAll('button')]
  expect(buttons.map((button) => button.textContent)).toEqual(['Try again'])
  expect(host.textContent).toContain('Move refused')
  await act(async () => {
    buttons[0]?.click()
  })
  expect(onRetry).toHaveBeenCalledWith('1')
  expect(onMove).not.toHaveBeenCalled()

  document.body.innerHTML = ''
  const pending = await mount([refused], ['1'])
  const button = pending.host.querySelector('button')
  expect(button?.textContent).toBe('Trying again…')
  expect(button?.disabled).toBe(true)
})
