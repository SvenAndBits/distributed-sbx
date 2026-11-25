// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeAll, expect, it } from 'vitest'

import { chooseTheme } from '../theme.ts'
import { NamedIcon } from './icon.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

beforeAll(() => {
  // jsdom has no media queries; the desktop's answer is out of reach here, and
  // every test below overrides it with a chosen theme anyway.
  const desktop = {
    matches: true,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }
  Object.assign(window, { matchMedia: () => desktop })
})

const roots: Root[] = []

afterEach(() => {
  for (const root of roots.splice(0)) act(() => root.unmount())
  chooseTheme('system')
  document.body.innerHTML = ''
})

function draw(icon: string): HTMLElement {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  roots.push(root)
  act(() => root.render(<NamedIcon icon={icon} />))

  return host
}

function shown(host: HTMLElement): string {
  const img = host.querySelector('img')
  if (img === null) throw new Error('NamedIcon drew no image')

  return img.dataset.icon ?? ''
}

it('draws the light twin on the light palette', () => {
  chooseTheme('light')
  expect(shown(draw('next'))).toBe('next_light')
})

it('draws the default on the dark palette', () => {
  chooseTheme('dark')
  expect(shown(draw('next'))).toBe('next')
})

it('draws the default on the light palette when there is no twin', () => {
  chooseTheme('light')
  expect(shown(draw('docker'))).toBe('docker')
})

it('redraws when the theme changes under it', () => {
  chooseTheme('dark')
  const host = draw('bun')
  act(() => chooseTheme('light'))
  expect(shown(host)).toBe('bun_light')
})
