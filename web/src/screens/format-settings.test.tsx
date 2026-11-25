// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

import { chooseFormats } from '../ui/format.ts'
import { FormatSettings } from './format-settings.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
const roots: Root[] = []
afterEach(async () => {
  vi.restoreAllMocks()
  await act(async () => {
    for (const root of roots.splice(0)) root.unmount()
  })
  chooseFormats({ date: 'system', time: 'system', number: 'system' })
  localStorage.clear()
  document.body.replaceChildren()
  vi.useRealTimers()
})

async function mount() {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  roots.push(root)
  await act(async () => root.render(<FormatSettings />))
  return host
}

function trigger(label: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[aria-label="${label}"]`)
  if (found === null) throw new Error(`No control: ${label}`)
  return found
}

function row(line: string): string {
  const rows = [...document.querySelectorAll('#format-settings .font-mono')]
  const found = rows.find((element) => element.firstElementChild?.textContent === line)
  if (found?.parentElement === null || found === undefined) throw new Error(`No row: ${line}`)
  return found.parentElement.textContent?.slice(line.length) ?? ''
}

async function pick(label: string, option: string) {
  await act(async () => {
    trigger(label).click()
  })
  const item = [...document.querySelectorAll<HTMLElement>('[role="option"]')].find((element) =>
    element.textContent?.endsWith(option),
  )
  if (item === undefined) throw new Error(`No option: ${option}`)
  await act(async () => {
    item.click()
  })
}

it('saves each choice and redraws the preview in it', async () => {
  vi.useFakeTimers({ toFake: ['Date'] })
  vi.setSystemTime(new Date(2026, 9, 3, 14, 5, 9))
  await mount()
  expect(trigger('Date format').textContent).toContain('System (')

  await pick('Date format', 'DD.MM.YYYY')
  await pick('Time format', '24-hour (14:05)')
  await pick('Number format', '1.234,5')

  expect(JSON.parse(localStorage.getItem('distributed.formats') ?? '')).toEqual({
    date: 'dmy-dot',
    time: 'h24',
    number: 'dot-comma',
  })
  expect(row('Date and time')).toBe('03.10.2026 14:05:09')
  expect(row('Table column')).toBe('03 Oct 14:0503 Oct 2025')
  expect(row('Number')).toBe('1.234.567,89')
  expect(row('Size')).toBe('5,1 MB')

  await pick('Time format', '12-hour (2:05 PM)')
  expect(row('Date and time')).toBe('03.10.2026 2:05:09 PM')
  expect(row('Table column')).toBe('03 Oct 02:05 PM03 Oct 2025')
})

it('reports a choice it could not save', async () => {
  await mount()
  vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
    throw new Error('quota exceeded')
  })
  await pick('Time format', '24-hour (14:05)')
  expect(document.body.textContent).toContain('Could not save formats: quota exceeded')
})

it('follows a choice another window of the same profile stored', async () => {
  await mount()
  expect(trigger('Date format').textContent).toContain('System (')

  // given another window wrote the choice to the shared storage
  localStorage.setItem(
    'distributed.formats',
    JSON.stringify({ date: 'iso', time: 'h24', number: 'system' }),
  )
  // when the browser tells this window
  await act(async () => {
    window.dispatchEvent(new StorageEvent('storage', { key: 'distributed.formats' }))
  })
  // then
  expect(trigger('Date format').textContent).toContain('YYYY-MM-DD')
  expect(trigger('Time format').textContent).toContain('24-hour')
})

it('reads a choice another window stored while no screen was listening', async () => {
  // given another window wrote the choice before this screen subscribed
  localStorage.setItem(
    'distributed.formats',
    JSON.stringify({ date: 'mdy', time: 'h12', number: 'system' }),
  )
  // when the screen mounts
  await mount()
  // then
  expect(trigger('Date format').textContent).toContain('MM/DD/YYYY')
  expect(trigger('Time format').textContent).toContain('12-hour')
})
