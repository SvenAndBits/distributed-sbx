// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { ShellList } from '../api/protocol.ts'
import { ShellListEditor } from './shell-list.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const shells: ShellList = {
  entries: [
    { kind: 'fish', enabled: true },
    { kind: 'zsh', enabled: true },
    { kind: 'bash', enabled: true },
    { kind: 'nu', enabled: false },
    { kind: 'custom', enabled: false },
    { kind: 'sh', enabled: true },
  ],
}

async function mount(
  list: ShellList,
  onSave: (next: ShellList) => Promise<ShellList> = async (next) => next,
) {
  const saved: ShellList[] = []
  const failures: string[] = []
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () =>
    root.render(
      <ShellListEditor
        shells={list}
        onSave={(next) => {
          saved.push(next)
          return onSave(next)
        }}
        onFailure={(message) => failures.push(message)}
      />,
    ),
  )
  const switchFor = (name: string) => {
    const found = host.querySelector<HTMLElement>(`[role="switch"][aria-label="${name} is tried"]`)
    if (!found) throw new Error(`no switch for ${name}`)
    return found
  }
  return {
    host,
    saved,
    failures,
    switchFor,
    unmount: async () => {
      await act(async () => root.unmount())
      host.remove()
    },
  }
}

it('lists every entry in order, with sh last, off the sortable list and always on', async () => {
  const page = await mount(shells)
  try {
    const rows = [...page.host.querySelectorAll('[role="row"]')].map((row) =>
      row.getAttribute('data-shell'),
    )
    expect(rows).toEqual(['fish', 'zsh', 'bash', 'nu', 'custom'])
    const sh = page.host.querySelector('[data-shell="sh"]')
    expect(sh?.getAttribute('role')).toBeNull()
    expect(page.switchFor('sh').getAttribute('aria-checked')).toBe('true')
    expect(page.switchFor('sh').getAttribute('aria-disabled')).toBe('true')
  } finally {
    await page.unmount()
  }
})

it('switches an entry off in place and saves the whole list with sh pinned last', async () => {
  const page = await mount(shells)
  try {
    await act(async () => page.switchFor('zsh').click())
    expect(page.switchFor('zsh').getAttribute('aria-checked')).toBe('false')
    expect(page.saved).toEqual([
      {
        entries: [
          { kind: 'fish', enabled: true },
          { kind: 'zsh', enabled: false },
          { kind: 'bash', enabled: true },
          { kind: 'nu', enabled: false },
          { kind: 'custom', enabled: false, paths: [], args: [] },
          { kind: 'sh', enabled: true },
        ],
      },
    ])
  } finally {
    await page.unmount()
  }
})

it('opens the custom entry when switched on and saves its paths and arguments when a field is left', async () => {
  const page = await mount(shells)
  try {
    expect(page.host.querySelector('[aria-label="Custom shell paths, one per line"]')).toBeNull()
    await act(async () => page.switchFor('Custom').click())
    const paths = page.host.querySelector<HTMLTextAreaElement>(
      '[aria-label="Custom shell paths, one per line"]',
    )
    const args = page.host.querySelector<HTMLTextAreaElement>(
      '[aria-label="Custom shell arguments, one per line"]',
    )
    if (!paths || !args) throw new Error('the custom fields did not open')
    const type = (field: HTMLTextAreaElement, value: string) => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')?.set
      setter?.call(field, value)
      field.dispatchEvent(new Event('input', { bubbles: true }))
    }
    // Switching Custom on wrote it with no paths yet.
    expect(page.saved[0]?.entries[4]).toEqual({
      kind: 'custom',
      enabled: true,
      paths: [],
      args: [],
    })
    await act(async () => {
      type(paths, '/opt/homebrew/bin/nu\n\n/usr/bin/nu\n')
      type(args, '--login')
    })
    expect(page.saved).toHaveLength(1)
    await act(async () => args.dispatchEvent(new FocusEvent('focusout', { bubbles: true })))
    expect(page.saved).toHaveLength(2)
    expect(page.saved[1]?.entries[4]).toEqual({
      kind: 'custom',
      enabled: true,
      paths: ['/opt/homebrew/bin/nu', '/usr/bin/nu'],
      args: ['--login'],
    })
  } finally {
    await page.unmount()
  }
})

it('writes a change made during a write once, with the list as it stands by then', async () => {
  let release!: (list: ShellList) => void
  const page = await mount(
    shells,
    (next) =>
      new Promise((resolve) => {
        release = (list) => resolve(list)
        void next
      }),
  )
  try {
    await act(async () => page.switchFor('zsh').click())
    await act(async () => page.switchFor('bash').click())
    await act(async () => page.switchFor('nu').click())
    // Two more changes while the first write is out: one write follows it.
    expect(page.saved).toHaveLength(1)
    expect(page.host.textContent).toContain('Saving…')
    await act(async () => release(page.saved[0] as ShellList))
    expect(page.saved).toHaveLength(2)
    expect(page.saved[1]?.entries.map((entry) => entry.enabled)).toEqual([
      true,
      false,
      false,
      true,
      false,
      true,
    ])
    await act(async () => release(page.saved[1] as ShellList))
    expect(page.saved).toHaveLength(2)
    expect(page.host.textContent).not.toContain('Saving…')
  } finally {
    await page.unmount()
  }
})

it('drops a change queued behind a refused write, since it was made on top of it', async () => {
  let refuse!: (error: Error) => void
  const page = await mount(
    shells,
    () =>
      new Promise((_, reject) => {
        refuse = reject
      }),
  )
  try {
    await act(async () => page.switchFor('zsh').click())
    await act(async () => page.switchFor('bash').click())
    expect(page.saved).toHaveLength(1)
    await act(async () => refuse(new Error('the shell list could not be saved')))
    // No second write: the queued change was built on the refused one.
    expect(page.saved).toHaveLength(1)
    expect(page.failures).toEqual(['the shell list could not be saved'])
    expect(page.switchFor('zsh').getAttribute('aria-checked')).toBe('true')
    expect(page.switchFor('bash').getAttribute('aria-checked')).toBe('true')
  } finally {
    await page.unmount()
  }
})

it('does not write when a custom field is left unchanged', async () => {
  const page = await mount(shells)
  try {
    await act(async () => page.switchFor('Custom').click())
    expect(page.saved).toHaveLength(1)
    const paths = page.host.querySelector<HTMLTextAreaElement>(
      '[aria-label="Custom shell paths, one per line"]',
    )
    if (!paths) throw new Error('the custom fields did not open')
    await act(async () => paths.dispatchEvent(new FocusEvent('focusout', { bubbles: true })))
    expect(page.saved).toHaveLength(1)
  } finally {
    await page.unmount()
  }
})

it('puts the list back to what the hub last confirmed when a write is refused', async () => {
  const page = await mount(shells, async () => {
    throw new Error('the shell list could not be saved')
  })
  try {
    await act(async () => page.switchFor('zsh').click())
    expect(page.failures).toEqual(['the shell list could not be saved'])
    expect(page.switchFor('zsh').getAttribute('aria-checked')).toBe('true')
    expect(page.host.textContent).not.toContain('Saving…')
  } finally {
    await page.unmount()
  }
})
