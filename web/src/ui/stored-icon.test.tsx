import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'

import { StoredIcon } from './stored-icon.tsx'

it('draws an operator picture as an image source', () => {
  const svg = `data:image/svg+xml;base64,${btoa('<svg xmlns="http://www.w3.org/2000/svg"/>')}`
  const markup = renderToStaticMarkup(<StoredIcon icon={svg} className="size-4" />)

  expect(markup).toMatch(/^<img /)
  expect(markup).toContain(`src="${svg}"`)
})

/**
 * The invariant `StoredIcon` exists for, enforced where it can be broken: in
 * the files that draw things. An `<img>` source is what makes an operator's
 * SVG inert, so the bundle draws a picture in one place, and a screen that
 * grows its own fails here rather than at a security review.
 *
 * The other way to draw a stored SVG — building a document out of it — is
 * biome's: `lint/security/noDangerouslySetInnerHtml` already makes each one
 * say in a comment what sanitised it.
 *
 * File images also use inert image sources: `file-icons` draws bundled SVGs,
 * `file-preview` draws the opened file in either pane, and `file-pane` retains
 * the existing image view for paths excluded from rich previews.
 */
const drawnElsewhere = ['ui/file-icons/icon.tsx', 'ui/file-preview.tsx', 'screens/file-pane.tsx']

/** Source with its comments taken out, so a mention of `<img>` is not a use. */
function code(source: string): string {
  return source.replaceAll(/\/\*[\s\S]*?\*\/|\/\/[^\n]*/g, '')
}

function sources(dir: string, found: string[] = []): string[] {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name)
    if (entry.isDirectory()) sources(path, found)
    else if (entry.name.endsWith('.tsx') && !entry.name.endsWith('.test.tsx')) found.push(path)
  }

  return found
}

it('limits image rendering to stored icons, bundled icons and file previews', () => {
  const root = join(import.meta.dirname, '..')
  const offenders = sources(root)
    .filter((path) => {
      const relative = path.slice(root.length + 1).replaceAll('\\', '/')
      if (relative === 'ui/stored-icon.tsx' || drawnElsewhere.includes(relative)) return false
      return code(readFileSync(path, 'utf8')).includes('<img')
    })
    .map((path) => path.slice(root.length + 1))

  expect(offenders).toEqual([])
})
