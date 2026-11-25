import DOMPurify from 'dompurify'
import { marked } from 'marked'
import { isMap, parseDocument, stringify } from 'yaml'

/**
 * Markdown to HTML the pane can trust.
 *
 * `marked` parses and `dompurify` cleans what it made, in that order and
 * always: a hand-rolled parser is subtly wrong forever, and the file came out
 * of an agent's working directory — markdown is allowed to carry raw HTML, so
 * without the sanitiser this pane is an XSS hole with the operator's hub
 * cookie behind it. Nothing marked emits reaches the document unsanitised.
 */

// External links must not navigate the hub or retain its window as an opener.
// File previews intercept local links before the browser follows them.
DOMPurify.addHook('afterSanitizeAttributes', (node) => {
  if (node.tagName === 'A' && node.hasAttribute('href')) {
    node.setAttribute('target', '_blank')
    node.setAttribute('rel', 'noopener noreferrer')
  }
})

/**
 * `source` rendered and sanitised.
 *
 * Relative image sources are left as they are: they resolve against the app's
 * own origin, where no such file is served, so they 404 into a broken-image
 * glyph — harmless, and honest about the fact that the pane cannot reach the
 * machine's disk without a credential an `img src` cannot carry.
 */
export function renderMarkdown(source: string): string {
  const frontmatter = /^(?:\uFEFF)?---\r?\n([\s\S]*?)\r?\n(?:---|\.\.\.)(?:\r?\n|$)/.exec(source)
  let metadata = ''
  if (frontmatter) {
    const yaml = frontmatter[1] ?? ''
    const doc = parseDocument(yaml)
    try {
      // Invalid metadata remains readable, rather than becoming a Markdown heading.
      if (doc.errors.length > 0 || !isMap(doc.contents)) throw new Error('Invalid frontmatter')
      const entries = doc.toJS({ mapAsMap: true, maxAliasCount: 100 }) as Map<unknown, unknown>
      metadata = `<table aria-label="Frontmatter"><tbody>${[...entries]
        .map(
          ([key, value]) =>
            `<tr><th scope="row" class="align-top">${escapeHTML(String(key))}</th><td class="whitespace-pre-wrap">${escapeHTML(typeof value === 'object' && value !== null ? stringify(value).trimEnd() : String(value))}</td></tr>`,
        )
        .join('')}</tbody></table>`
    } catch {
      // Malformed YAML and excessive alias expansion are file content, not renderer failures.
      metadata = `<pre aria-label="Frontmatter"><code>${escapeHTML(yaml)}</code></pre>`
    }
    source = source.slice(frontmatter[0].length)
  }
  const template = document.createElement('template')
  template.innerHTML = DOMPurify.sanitize(metadata + marked.parse(source, { async: false }))
  // Preserve the document's explicit anchors and avoid collisions with generated IDs.
  const ids = new Set([...template.content.querySelectorAll('[id]')].map((element) => element.id))
  for (const heading of template.content.querySelectorAll('h1,h2,h3,h4,h5,h6')) {
    if (heading.hasAttribute('id')) continue
    const slug = (heading.textContent ?? '')
      .toLowerCase()
      .replace(/[^\p{L}\p{N}\p{M}_\-\s]/gu, '')
      .replace(/\s/g, '-')
    let id = slug
    let suffix = 0
    while (ids.has(id)) id = `${slug}-${++suffix}`
    ids.add(id)
    heading.id = id
  }
  return template.innerHTML
}

function escapeHTML(text: string): string {
  return text.replace(/[&<>"']/g, (character) => `&#${character.charCodeAt(0)};`)
}

export type MarkdownLink =
  | { kind: 'external' }
  | { kind: 'local'; path: string; fragment: string }
  | { kind: 'error'; message: string }

/** Resolve document links on the node's disk, never against the hub URL. */
export function markdownLink(href: string, path: string, root: string): MarkdownLink {
  if (/^(?:[a-z][a-z\d+.-]*:|\/\/)/i.test(href)) return { kind: 'external' }
  try {
    const base = `https://markdown.invalid${path.split('/').map(encodeURIComponent).join('/')}`
    const url = new URL(href, base)
    const target = decodeURIComponent(url.pathname)
    const boundary = root.replace(/\/$/, '')
    // The node confines reads to this root; report an out-of-root link without closing its tab.
    if (target !== boundary && !target.startsWith(`${boundary}/`)) {
      return { kind: 'error', message: 'The linked file is outside this file tab’s root.' }
    }
    return { kind: 'local', path: target, fragment: decodeURIComponent(url.hash.slice(1)) }
  } catch {
    return { kind: 'error', message: 'The document link has an invalid path or fragment.' }
  }
}
