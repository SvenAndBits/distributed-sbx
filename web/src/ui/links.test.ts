import { beforeEach, expect, it } from 'vitest'

import { follow, type OpenExternally, openAndExplain, openable } from './links.ts'

/**
 * What a click on a link written by another machine is allowed to do.
 *
 * No terminal here, deliberately. Finding a URL in a screenful of output is
 * xterm's own job and is tested where it lives; what is tested here is the
 * decision this app makes about what xterm found — which gestures open
 * anything, which addresses are addresses, and what the operator is told when
 * one of them does not open.
 */

let opened: string[]
let refused: string[]
/** What the way out answers, so a test can make it fail. */
let answer: () => Promise<void>
/** Settled by `report`, so a test waits for the refusal rather than for ticks. */
let said: Promise<string>
let say: (reason: string) => void

const opener: OpenExternally = async (href) => {
  opened.push(href)
  await answer()
}

const report = (reason: string): void => {
  refused.push(reason)
  say(reason)
}

/** A click as this code reads one: its activation modifiers. */
function click(modifiers: { ctrl?: boolean; meta?: boolean; alt?: boolean } = {}) {
  return {
    ctrlKey: modifiers.ctrl === true,
    metaKey: modifiers.meta === true,
    altKey: modifiers.alt === true,
  }
}

beforeEach(() => {
  opened = []
  refused = []
  answer = () => Promise.resolve()
  said = new Promise<string>((resolve) => {
    say = resolve
  })
})

it('opens an http and an https link when the modifier is held', () => {
  follow('https://example.com/agents/42', click({ ctrl: true }), opener, report)
  follow('http://10.0.0.4:3000/preview', click({ meta: true }), opener, report)

  expect(opened).toEqual(['https://example.com/agents/42', 'http://10.0.0.4:3000/preview'])
  expect(refused).toEqual([])
})

it('does nothing at all on a click with no modifier', () => {
  follow('https://example.com/agents/42', click(), opener, report)

  expect(opened).toEqual([])
  // Not even a complaint: a bare click in a terminal is a selection or a
  // mis-drag, and saying something about every one of them would write on the
  // screen the operator is reading.
  expect(refused).toEqual([])
})

it('accepts the cross-platform internal-opening gesture', () => {
  follow('https://example.com/agents/42', click({ alt: true }), opener, report)
  expect(opened).toEqual(['https://example.com/agents/42'])
  expect(refused).toEqual([])
})

it('refuses a scheme a browser would not have followed', () => {
  for (const uri of [
    'file:///etc/shadow',
    'javascript:alert(1)',
    'vscode://file/home/operator/.ssh/id_ed25519',
    'not a url at all',
  ]) {
    follow(uri, click({ ctrl: true }), opener, report)
  }

  expect(opened).toEqual([])
  expect(refused).toEqual(Array(4).fill('only http and https links open from a terminal'))
})

it('says so when the way out refuses', async () => {
  answer = () => Promise.reject(new Error('the browser blocked the new tab'))

  follow('https://example.com/agents/42', click({ ctrl: true }), opener, report)

  expect(await said).toBe('the browser blocked the new tab')
  expect(refused).toEqual(['the browser blocked the new tab'])
})

it('answers with a desktop opener refusal for an interface to show', async () => {
  answer = () => Promise.reject(new Error('the operating system refused the link'))

  expect(await openAndExplain('https://example.com/pull/42', opener)).toBe(
    'the operating system refused the link',
  )
  expect(opened).toEqual(['https://example.com/pull/42'])
})

it('answers what is openable and what is not', () => {
  expect(openable('https://example.com/a?b=c#d')).toBe('https://example.com/a?b=c#d')
  expect(openable('HTTPS://EXAMPLE.COM')).toBe('https://example.com/')
  expect(openable('mailto:someone@example.com')).toBeUndefined()
  expect(openable('')).toBeUndefined()
})
