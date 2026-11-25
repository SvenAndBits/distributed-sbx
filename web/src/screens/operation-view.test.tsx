// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import type { OperationKind, TopicLifecycle } from '../api/protocol.ts'
import { OperationView } from './operation-progress.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

type Api = Parameters<typeof OperationView>[0]['api']

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
  document.body.innerHTML = ''
})

function running(kind: OperationKind, phase: string): TopicLifecycle {
  return {
    topicId: 'tpc_1',
    state: 'preparing',
    generation: 1,
    revision: 5,
    profile: {},
    operation: { id: 'opn_1', kind, status: 'running', generation: 1, phase },
  }
}

function failed(kind: OperationKind, phase: string, message: string): TopicLifecycle {
  return {
    topicId: 'tpc_1',
    state: 'failed',
    generation: 1,
    revision: 6,
    profile: {},
    operation: {
      id: 'opn_1',
      kind,
      status: 'failed',
      generation: 1,
      phase,
      failure: {
        category: 'infrastructure',
        code: 'preparation',
        message,
        retryable: false,
        at: new Date().toISOString(),
        generation: 1,
      },
    },
  }
}

/** The view over a hub whose record the test moves along. */
async function mount(first: TopicLifecycle) {
  let record = first
  let reads = 0
  const api: Api = {
    topicLifecycle: async () => {
      reads += 1

      return record
    },
    operationOutput: () => ({ close: () => undefined }),
    resetTopic: async () => undefined,
  }
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  const render = async (operation?: string) => {
    await act(async () => {
      root.render(
        <OperationView
          api={api}
          topic={{
            id: 'tpc_1',
            name: 'widgets',
            repo: 'acme/widgets',
            nodeName: 'box',
          }}
          operation={operation}
          onChanged={() => undefined}
          onDelete={() => undefined}
        />,
      )
    })
  }
  await render(first.operation?.id)

  return {
    /** What the overview now says this topic's operation is. */
    reports: (operation: string, next: TopicLifecycle) => {
      record = next

      return render(operation)
    },
    async move(next: TopicLifecycle) {
      record = next
      await act(async () => {
        await vi.advanceTimersByTimeAsync(1000)
      })
    },
    async tick() {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(5000)
      })
    },
    reads() {
      return reads
    },
    button(label: string) {
      return [...document.querySelectorAll('button')].find(
        (candidate) => candidate.textContent === label,
      )
    },
    steps() {
      return [...document.querySelectorAll<HTMLElement>('[data-step-state]')].map(
        (step) =>
          `${step.dataset.stepState}:${step.querySelector('div > div > span')?.textContent}`,
      )
    },
  }
}

it('draws a restart’s own steps through to its boot', async () => {
  const view = await mount(running('restart', 'reading the configuration'))
  await view.move(running('restart', 'booting from the snapshot'))
  expect(view.steps()).toEqual([
    'done:updating the checkout',
    'done:reading the configuration',
    'running:restarting the VM',
  ])
})

it('picks up an operation somebody else started, and reads again', async () => {
  // The row's own `⋯` carries Try again on a failed topic, and a second
  // client can retry from anywhere. A settled view has stopped reading, so
  // the overview is what tells it — and until it does, the screen offers a
  // recovery against a revision the hub has already moved past.
  const view = await mount(failed('prepare', 'running setup', 'setup 1/1 exited 1'))
  expect(view.reads()).toBe(1)
  expect(view.button('Try again')).toBeDefined()

  await view.reports('opn_2', running('prepare', 'creating the VM'))
  expect(view.reads()).toBeGreaterThan(1)
  expect(view.steps()).toEqual([
    'done:preparing the image',
    'running:creating the VM',
    'pending:cloning',
    'pending:running setup',
  ])
  expect(view.button('Try again')).toBeUndefined()

  // And it keeps reading the new one rather than settling on the old answer.
  await view.move(running('prepare', 'cloning'))
  expect(view.steps()).toEqual([
    'done:preparing the image',
    'done:creating the VM',
    'running:cloning',
    'pending:running setup',
  ])
})

it('reads a settled failure once and stops', async () => {
  const view = await mount(failed('prepare', 'running setup', 'setup 1/1 exited 1'))
  expect(view.reads()).toBe(1)
  expect(view.steps()).toEqual([
    'done:preparing the image',
    'done:creating the VM',
    'done:cloning',
    'failed:running setup',
  ])
  expect(document.body.textContent).toContain('setup 1/1 exited 1')

  // The clock is off: the record cannot move again until something here asks
  // it to, and a poll on a settled record is a request every 700ms for an
  // answer that was given once.
  await view.tick()
  expect(view.reads()).toBe(1)
})

it('offers the recovery the record allows, and starts reading again on it', async () => {
  const view = await mount(failed('prepare', 'running setup', 'setup 1/1 exited 1'))
  const again = view.button('Try again')
  expect(again).toBeDefined()
  expect(view.button('Destroy & recreate')).toBeUndefined()
  expect(view.button('Delete topic')).toBeDefined()

  await act(async () => {
    again?.click()
  })
  await view.tick()
  expect(view.reads()).toBeGreaterThan(1)
})

it('offers a failed restart the hard reset behind its question', async () => {
  const view = await mount(failed('restart', 'restarting the VM', 'the VM would not come back'))
  expect(view.button('Try again')).toBeUndefined()
  expect(view.button('Destroy & recreate')).toBeDefined()
})
