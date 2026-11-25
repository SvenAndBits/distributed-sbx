import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { Notice } from './notice.tsx'

it('keeps an empty named polite region mounted without a dismissal control', () => {
  const markup = renderToStaticMarkup(<Notice label="Hub notice" onDismiss={() => {}} />)
  expect(markup).toContain('role="status"')
  expect(markup).toContain('aria-label="Hub notice"')
  expect(markup).not.toContain('<button')
})

it('announces safe wrapping error text and keeps the keyboard control outside the announcement', () => {
  const markup = renderToStaticMarkup(
    <Notice severity="error" dismissLabel="Dismiss failure" onDismiss={() => {}}>
      {'<script>untrusted</script>'}
    </Notice>,
  )
  expect(markup).toContain('role="alert"')
  expect(markup).toContain('[overflow-wrap:anywhere]')
  expect(markup).toContain('&lt;script&gt;untrusted&lt;/script&gt;</div><button')
  expect(markup).toContain('type="button" aria-label="Dismiss failure"')
  expect(markup).not.toContain('<script>')
})

it('does not offer dismissal for condition-bound errors', () => {
  expect(renderToStaticMarkup(<Notice severity="error">Load failed</Notice>)).not.toContain(
    '<button',
  )
})
