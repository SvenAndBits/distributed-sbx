import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { type Choice, foldedChoices, IconButton } from './kit.tsx'

describe('IconButton', () => {
  it('keeps its accessible name without a tooltip when explicitly opted out', () => {
    const markup = renderToStaticMarkup(
      <IconButton label="More actions" tooltip={null}>
        ⋯
      </IconButton>,
    )

    expect(markup).toContain('<button')
    expect(markup).toContain('aria-label="More actions"')
    expect(markup).not.toContain('data-base-ui-tooltip-trigger')
  })

  it('renders a tooltip trigger by default', () => {
    const markup = renderToStaticMarkup(<IconButton label="Refresh">↻</IconButton>)

    expect(markup).toContain('<button')
    expect(markup).toContain('aria-label="Refresh"')
    expect(markup).toContain('data-base-ui-tooltip-trigger')
  })
})

describe('foldedChoices', () => {
  const choices: Choice[] = [
    ...['one', 'two', 'three', 'four', 'five', 'six'].map((value) => ({ value, label: value })),
    { value: 'adhoc', label: 'ad-hoc', pinned: true },
  ]

  it('shows the first choices and the pinned escape hatch', () => {
    expect(foldedChoices(choices, 'one', 5).map((choice) => choice.value)).toEqual([
      'one',
      'two',
      'three',
      'four',
      'five',
      'adhoc',
    ])
  })

  it('keeps a selected search result visible without exceeding the project cap', () => {
    expect(foldedChoices(choices, 'six', 5).map((choice) => choice.value)).toEqual([
      'one',
      'two',
      'three',
      'four',
      'six',
      'adhoc',
    ])
  })
})
