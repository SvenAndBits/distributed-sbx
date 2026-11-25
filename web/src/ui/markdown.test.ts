// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'

import { markdownLink, renderMarkdown } from './markdown.ts'

/**
 * The claim under test is the security one: whatever a file in an agent's
 * working directory says, what reaches the document is markup the pane can
 * live with. jsdom, because dompurify sanitises with a real DOM.
 */

describe('renderMarkdown', () => {
  it('renders headings, code and emphasis', () => {
    const html = renderMarkdown('# Title\n\nSome `code` and *emphasis*.')
    expect(html).toContain('<h1 id="title">Title</h1>')
    expect(html).toContain('<code>code</code>')
    expect(html).toContain('<em>emphasis</em>')
  })

  it('strips a script tag, whether markdown or raw HTML carried it', () => {
    const html = renderMarkdown('# fine\n\n<script>document.title = "owned"</script>')
    expect(html).toContain('<h1 id="fine">fine</h1>')
    expect(html).not.toContain('<script')
    expect(html).not.toContain('owned')
  })

  it('strips an event handler off an element it keeps', () => {
    const html = renderMarkdown('<img src="x.png" onerror="alert(1)">')
    expect(html).toContain('<img')
    expect(html).not.toContain('onerror')
  })

  it('refuses a javascript: href', () => {
    const html = renderMarkdown('[click](javascript:alert(1))')
    expect(html).not.toContain('javascript:')
  })

  it('sends every kept link to a new tab, with its opener cut', () => {
    const html = renderMarkdown('[docs](https://example.com/docs)')
    expect(html).toContain('href="https://example.com/docs"')
    expect(html).toContain('target="_blank"')
    expect(html).toContain('rel="noopener noreferrer"')
  })

  it('leaves a relative image src alone, to 404 harmlessly', () => {
    // The precondition of the comment in `markdown.ts`: nothing rewrites the
    // src, so it resolves against the app's origin and misses.
    const html = renderMarkdown('![diagram](./diagram.png)')
    expect(html).toContain('src="./diagram.png"')
  })

  it('renders YAML fields as escaped table rows and keeps the Markdown body', () => {
    const html = renderMarkdown(
      '---\r\nname: sandbox-builds\r\ndescription: >\r\n  Build containers\r\n  in a sandbox.\r\ntags: [docker, tls]\r\nenabled: true\r\nextra:\r\n  value: "<img src=x onerror=alert(1)>"\r\n---\r\n# Builds',
    )
    const host = document.createElement('div')
    host.innerHTML = html
    expect(host.querySelectorAll('tr')).toHaveLength(5)
    expect(host.querySelector('th')?.textContent).toBe('name')
    expect(host.querySelectorAll('td')[1]?.textContent).toBe('Build containers in a sandbox.\n')
    expect(host.querySelectorAll('td')[2]?.textContent).toContain('- docker')
    expect(host.querySelectorAll('td')[4]?.textContent).toContain('<img src=x onerror=alert(1)>')
    expect(host.querySelector('img')).toBeNull()
    expect(host.querySelector('h1')?.textContent).toBe('Builds')
    expect(host.querySelector('hr')).toBeNull()
  })

  it('shows invalid frontmatter as source and leaves later thematic breaks as Markdown', () => {
    const html = renderMarkdown('---\nname: [broken\n---\n# Body\n\n---\n\nText')
    expect(html).toContain('<code>name: [broken</code>')
    expect(html).toContain('<h1 id="body">Body</h1>')
    expect(html).toContain('<hr>')
  })

  it('assigns heading fragments from rendered text with duplicate suffixes', () => {
    const html = renderMarkdown(
      '## Some `code` & *text*\n\n## Some `code` & *text*\n\n## Héllo 世界',
    )
    expect(html).toContain('id="some-code--text"')
    expect(html).toContain('id="some-code--text-1"')
    expect(html).toContain('id="héllo-世界"')
  })

  it('preserves explicit anchors and avoids generated heading collisions with them', () => {
    const html = renderMarkdown(
      '[Install](#install)\n\n## Install\n\n<h2 id="install">Installation instructions</h2>\n\n<a id="details"></a>\n\n## Details',
    )
    const host = document.createElement('div')
    host.innerHTML = html
    expect(host.querySelector('#install')?.textContent).toBe('Installation instructions')
    expect(host.querySelector('#install-1')?.textContent).toBe('Install')
    expect(host.querySelector('#details-1')?.textContent).toBe('Details')
    expect(host.querySelector('a[href]')?.getAttribute('href')).toBe('#install')
  })
})

describe('markdownLink', () => {
  it.each([
    ['./next.md#some-heading', '/work/docs/next.md', 'some-heading'],
    ['../a%20file.md', '/work/a file.md', ''],
    ['/work/README.md', '/work/README.md', ''],
    ['#some-heading', '/work/docs/current.md', 'some-heading'],
  ])('resolves %s on the node', (href, path, fragment) => {
    expect(markdownLink(href, '/work/docs/current.md', '/work')).toEqual({
      kind: 'local',
      path,
      fragment,
    })
  })
  it.each(['https://example.com', 'mailto:a@example.com', '//example.com'])(
    'retains external destination %s',
    (href) => {
      expect(markdownLink(href, '/work/docs/current.md', '/work')).toEqual({ kind: 'external' })
    },
  )
  it.each(['../../secret', '/work-other/file', './%XX', './next.md#%XX'])(
    'reports unreadable destination %s',
    (href) => {
      expect(markdownLink(href, '/work/docs/current.md', '/work').kind).toBe('error')
    },
  )
})
