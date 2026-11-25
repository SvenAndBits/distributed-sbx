import { describe, expect, it } from 'vitest'
import { survivingTab } from './pane-tabs.ts'

describe('closing mixed panes', () => {
  const tabs = ['terminal:one', 'terminal:two', 'browser', 'file:a', 'file:b']
  it('prefers the surviving left neighbor, across pane kinds', () => {
    expect(
      survivingTab(
        tabs,
        tabs.filter((id) => id !== 'file:a'),
        'file:a',
      ),
    ).toBe('browser')
    expect(
      survivingTab(
        tabs,
        tabs.filter((id) => id !== 'browser'),
        'browser',
      ),
    ).toBe('terminal:two')
  })
  it('uses the right neighbor before the dashboard', () => {
    expect(survivingTab(tabs, tabs.slice(1), 'terminal:one')).toBe('terminal:two')
  })
  it('accounts for multiple shells disappearing in one poll', () => {
    expect(survivingTab(tabs, tabs.slice(2), 'terminal:two')).toBe('browser')
  })
  it('returns to the dashboard when the last pane closes', () => {
    expect(survivingTab(['browser'], [], 'browser')).toBeUndefined()
  })
})
