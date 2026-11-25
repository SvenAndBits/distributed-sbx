import assert from 'node:assert/strict'
import { mkdir, readFile, writeFile } from 'node:fs/promises'

// make app-test / app-window-test build web first. Embed that exact stylesheet,
// not another palette or Tailwind build. The callback needs only Public Sans;
// terminal/code fonts are deliberately removed before any font bytes are read.
const webRoot = new URL('../../web/dist/', import.meta.url)
const index = await readFile(new URL('index.html', webRoot), 'utf8')
const stylesheets = [...index.matchAll(/<link\b[^>]*rel="stylesheet"[^>]*href="([^"]+)"[^>]*>/g)]
assert.equal(stylesheets.length, 1, 'Build the web app before building its callback asset')
const cssURL = new URL(stylesheets[0][1], webRoot)
const css = await readFile(cssURL, 'utf8')
const publicSans = [...css.matchAll(/@font-face\s*\{[^}]*\}/g)].filter(([rule]) =>
  /font-family:\s*["']?Public Sans["']?\s*;/.test(rule),
)
assert.equal(publicSans.length, 1, 'The shared stylesheet must declare one Public Sans face')
const fontRule = publicSans[0][0]
const fontURL = fontRule.match(/url\(["']?([^\s"')]+)["']?\)/)
assert.ok(fontURL, 'Public Sans must reference its packaged font')
const font = await readFile(new URL(fontURL[1], cssURL))
const embeddedFont = fontRule.replace(
  fontURL[0],
  `url(data:font/woff2;base64,${font.toString('base64')})`,
)
const embeddedCSS = css.replace(/@font-face\s*\{[^}]*\}/g, (rule) =>
  rule === fontRule ? embeddedFont : '',
)
assert.ok(!embeddedCSS.includes('</style'), 'Shared CSS must be safe inside an HTML style element')
for (const [, url] of embeddedCSS.matchAll(/url\(([^)]*)\)/g)) {
  assert.ok(url.startsWith('data:'), 'The callback stylesheet must not request external assets')
}
const template = await readFile(new URL('../assets/google-callback.html', import.meta.url), 'utf8')
// Defends the build input: missing utilities must fail rather than render a partial design.
for (const [, classes] of template.matchAll(/class="([^"]+)"/g)) {
  for (const name of classes.split(' ')) {
    assert.ok(
      css.includes(`.${name}{`) || css.includes(`.${name}:`),
      `Shared CSS is missing .${name}`,
    )
  }
}
assert.equal(template.split('<!-- callback-styles -->').length, 2)
const html = template.replace('<!-- callback-styles -->', () => `<style>${embeddedCSS}</style>`)
await mkdir(new URL('../build/', import.meta.url), { recursive: true })
await writeFile(new URL('../build/google-callback.html', import.meta.url), html)
// Both outcomes share the exact stylesheet/script and therefore the same CSP.
// Only these static presentation strings differ; provider input never enters HTML.
assert.equal(html.split('Authorization received').length, 3)
const receivedDot = '<span class="dot" data-choice="running"'
assert.equal(html.split(receivedDot).length, 2)
const declinedHTML = html
  .replaceAll('Authorization received', 'Authorization unsuccessful')
  .replace(receivedDot, '<span class="dot" data-choice="bad"')
await writeFile(new URL('../build/google-callback-declined.html', import.meta.url), declinedHTML)
