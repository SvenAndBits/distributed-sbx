// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { Card, ReachMark, Row, Saving, SectionHeading } from './settings-row.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function mount(element: React.ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  act(() => root.render(element))
  return {
    container,
    render: (next: React.ReactNode) => act(() => root.render(next)),
    unmount: () => {
      act(() => root.unmount())
      container.remove()
    },
  }
}

it('draws a dot only when the row reports a state, and passes aria through', () => {
  const page = mount(
    <Card>
      <Row role="status" aria-label="Relay availability" dot="running" line="Configured" />
      <Row
        line="Rewrite Host header"
        note="preserved"
        actions={<button type="button">Go</button>}
      />
    </Card>,
  )
  try {
    const status = page.container.querySelector('[role="status"]')
    expect(status?.getAttribute('aria-label')).toBe('Relay availability')
    expect(status?.textContent).toBe('Configured')
    expect(page.container.querySelectorAll('.dot')).toHaveLength(1)
    expect(page.container.querySelector('.dot')?.getAttribute('data-choice')).toBe('running')
    expect(page.container.textContent).toContain('preserved')
    expect(page.container.querySelector('button')?.textContent).toBe('Go')
  } finally {
    page.unmount()
  }
})

it('says Saving only while a write is in flight', () => {
  const page = mount(<Saving busy={false} />)
  try {
    expect(page.container.textContent).toBe('')
    page.render(<Saving busy />)
    expect(page.container.textContent).toBe('Saving…')
    page.render(<Saving busy={false} />)
    expect(page.container.textContent).toBe('')
  } finally {
    page.unmount()
  }
})

it('marks what a setting reaches', () => {
  const page = mount(<ReachMark reach={{ sandbox: 'Sandboxed topics' }} />)
  try {
    const marks = [...page.container.querySelectorAll('[role="img"]')]
    expect(marks.map((mark) => mark.getAttribute('aria-label'))).toEqual(['Sandboxed topics'])

    page.render(<ReachMark reach="hub" />)
    const hub = page.container.querySelector('[role="img"]')
    expect(hub?.getAttribute('aria-label')).toBe('Hub only')
    expect(hub?.textContent).toBe('hub')
  } finally {
    page.unmount()
  }
})

it('opens what a section does, its commands and its documentation from the heading', async () => {
  const page = mount(
    <SectionHeading
      title="Sandbox logging"
      reach={{ sandbox: 'Sandboxed topics' }}
      about={{
        text: 'microVM runtime logs.',
        commands: [
          { where: 'On the node', run: 'ls ~/.distributed/data/runtime/sandboxes' },
          { where: 'On the node', run: 'du -sh ~/.distributed/data/runtime/sandboxes' },
        ],
        docs: 'sandboxing.md',
      }}
    />,
  )
  try {
    expect(page.container.querySelector('h3')?.textContent).toBe('Sandbox logging')
    const trigger = page.container.querySelector<HTMLButtonElement>(
      'button[aria-label="Details on Sandbox logging"]',
    )
    if (!trigger) throw new Error('no details trigger')
    await act(async () => trigger.click())
    const popup = document.querySelector('[role="dialog"]')
    if (!popup) throw new Error('no details popup')
    expect(popup.textContent).toContain('microVM runtime logs.')
    expect([...popup.querySelectorAll('code')].map((code) => code.textContent)).toEqual([
      'ls ~/.distributed/data/runtime/sandboxes',
      'du -sh ~/.distributed/data/runtime/sandboxes',
    ])
    // Consecutive commands in one place name it once.
    expect(popup.textContent?.match(/On the node/g)).toHaveLength(1)
    expect(popup.querySelector('a')?.getAttribute('href')).toBe(
      'https://github.com/SvenAndBits/distributed-sbx/blob/main/docs/sandboxing.md',
    )
  } finally {
    page.unmount()
  }
})

it('copies a command from the details popup where the clipboard is offered', async () => {
  // jsdom has no clipboard; this stands in for the browser's.
  expect('clipboard' in navigator).toBe(false)
  const written: string[] = []
  try {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: async (text: string) => void written.push(text) },
    })
    const page = mount(
      <SectionHeading
        title="Terminal shell"
        reach={{ sandbox: 'Sandboxed topics' }}
        about={{ text: 'Shells.', commands: [{ where: 'On the node', run: 'command -v fish' }] }}
      />,
    )
    try {
      const trigger = page.container.querySelector<HTMLButtonElement>(
        'button[aria-label="Details on Terminal shell"]',
      )
      if (!trigger) throw new Error('no details trigger')
      await act(async () => trigger.click())
      const copy = document.querySelector<HTMLButtonElement>(
        'button[aria-label="Copy command -v fish"]',
      )
      if (!copy) throw new Error('no copy button')
      await act(async () => copy.click())
      expect(written).toEqual(['command -v fish'])
    } finally {
      page.unmount()
    }
  } finally {
    Reflect.deleteProperty(navigator, 'clipboard')
  }
})
