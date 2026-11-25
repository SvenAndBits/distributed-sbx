// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'
import type { BrowserRequest, TopicView } from '../api/types.ts'
import { BrowserRequests } from './browser-requests.ts'
import { BrowserRequestsBadge } from './browser-requests-popover.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('lists topic-attributed requests under their topic without leaking URL secrets', async () => {
  const view: TopicView = {
    nodeId: 'node',
    nodeName: 'workstation',
    topic: {
      id: 'topic',
      name: 'Accounts',
      repo: '',
      dir: '',
      createdAt: '',
    },
    archived: false,
    stopped: false,
  }
  const login: BrowserRequest = {
    id: 'login',
    topicId: 'topic',
    url: 'https://accounts.example.com/authorize?state=do-not-render',
    createdAt: '',
  }
  const request: BrowserRequest = {
    id: 'invalid',
    topicId: 'topic',
    url: 'http://example.com:99999/?secret=do-not-render',
    createdAt: '',
  }
  const api = {
    origin: 'https://hub.example',
    handleBrowserRequest: vi.fn(async () => {}),
    openRelayLease: vi.fn(async () => {
      throw new Error('Malformed request must not mint a relay')
    }),
  }
  const values = new Map<string, string>()
  const processor = new BrowserRequests(
    api,
    {
      getItem: (key) => values.get(key) ?? null,
      setItem: (key, value) => {
        values.set(key, value)
      },
    },
    async () => {
      throw new Error('The browser blocked the new tab')
    },
    () => {},
  )
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  try {
    await act(async () =>
      root.render(
        <BrowserRequestsBadge view={view} requests={[login, request]} processor={processor} />,
      ),
    )
    const badge = host.querySelector<HTMLButtonElement>(
      'button[aria-label="2 browser requests for Accounts"]',
    )
    if (!badge) throw new Error('Accessible browser request badge missing')
    await act(async () => badge.click())
    const popup = document.querySelector<HTMLElement>('[role="dialog"]')
    if (!popup) throw new Error('Request popover must open')
    expect(popup.querySelector('h2')?.textContent).toBe('Browser requests for Accounts')
    expect(popup.textContent).toContain('https://accounts.example.com/authorize')
    expect(popup.textContent).toContain('Invalid browser URL')
    expect(popup.innerHTML).not.toContain('do-not-render')
    const buttons = [...popup.querySelectorAll<HTMLButtonElement>('button')]
    const opens = buttons.filter((button) => button.textContent === 'Open')
    const dismisses = buttons.filter((button) => button.textContent === 'Dismiss')
    expect(opens).toHaveLength(2)
    expect(dismisses).toHaveLength(2)
    const open = opens[1]
    const dismiss = dismisses[1]
    if (!open || !dismiss) throw new Error('Request controls missing')
    expect(open.disabled).toBe(false)
    expect(dismiss.disabled).toBe(false)
    await act(async () => dismiss.click())
    expect(api.handleBrowserRequest).toHaveBeenCalledWith('invalid')
    expect(api.openRelayLease).not.toHaveBeenCalled()
    await act(async () =>
      root.render(<BrowserRequestsBadge view={view} requests={[]} processor={processor} />),
    )
    expect(host.textContent).toBe('')
    expect(document.querySelector('[role="dialog"]')).toBeNull()
  } finally {
    await act(async () => root.unmount())
    host.remove()
  }
})
