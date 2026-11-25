// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'

import { SidebarNode } from './sidebar.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

async function render(name: string, icon: string | undefined) {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<SidebarNode name={name} icon={icon} />))

  return host
}

it('names the machine when it has no picture', async () => {
  const host = await render('build-box-07.eu-west-1.internal', undefined)

  expect(host.querySelector('[data-node]')?.textContent).toBe('build-box-07.eu-west-1.internal')
  expect(host.querySelector('[data-node-icon]')).toBeNull()
})

// The picture takes the name's place on the line, and the name is what the
// image says, so the row still answers where the work is running.
it('draws the picture in the name’s place, keeping the name on it', async () => {
  const host = await render('bench', 'data:image/svg+xml;base64,PHN2Zy8+')

  const image = host.querySelector<HTMLImageElement>('[data-node-icon]')
  expect(image?.getAttribute('src')).toBe('data:image/svg+xml;base64,PHN2Zy8+')
  expect(image?.getAttribute('alt')).toBe('bench')
  expect(host.querySelector('[data-node]')).toBeNull()
})
