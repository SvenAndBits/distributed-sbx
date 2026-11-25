import { Tabs } from '@base-ui/react/tabs'
import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'

import { TAB } from './tab.ts'

/**
 * The class string is variants over what Base UI puts on a tab, so this is a
 * test of that: a tab is focusable while disabled, which makes `useButton`
 * write `aria-disabled` and leave the native attribute off. Keying the dimming
 * on `disabled:` is what shipped an inert tab that rendered as a live one.
 */
it('wears the attributes Base UI writes on a tab', () => {
  const markup = renderToStaticMarkup(
    <Tabs.Root value="one">
      <Tabs.List>
        <Tabs.Tab className={TAB} value="one">
          One
        </Tabs.Tab>
        <Tabs.Tab className={TAB} disabled value="two">
          Two
        </Tabs.Tab>
      </Tabs.List>
    </Tabs.Root>,
  )

  expect(markup).toContain('aria-selected="true"')
  expect(markup).toContain('data-disabled=""')
  expect(markup).toContain('aria-disabled="true"')
  expect(markup).not.toContain('<button disabled')
  expect(TAB).toContain('aria-selected:')
  expect(TAB).toContain('data-disabled:')
})
