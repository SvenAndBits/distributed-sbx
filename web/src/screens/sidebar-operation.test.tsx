import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { coarseOf, stepsFor } from './operation-progress.tsx'
import { OperationBar } from './sidebar.tsx'

/**
 * The row's own report of an operation: which step, drawn from the same two
 * functions the inline view draws its list from — so a row and the screen
 * beside it can never be on different steps.
 */
function bar(kind: 'prepare' | 'restart', phase: string, failed = false) {
  const steps = stepsFor(kind)
  const coarse = coarseOf(phase, kind)

  return {
    coarse,
    markup: renderToStaticMarkup(
      <OperationBar
        steps={steps}
        at={steps.indexOf(coarse)}
        failed={failed}
        label={failed ? `${coarse} failed` : coarse}
      />,
    ),
  }
}

/** The segment states, in order, as the row draws them. */
function segments(markup: string): string[] {
  return [...markup.matchAll(/data-step-state="([a-z]+)"/g)].map((match) => match[1] ?? '')
}

describe('the bar under a row whose environment is being made', () => {
  it('draws the whole step list, so the count never changes mid-run', () => {
    expect(segments(bar('prepare', 'building the image').markup)).toEqual([
      'running',
      'pending',
      'pending',
      'pending',
    ])
    expect(segments(bar('prepare', 'cloning').markup)).toEqual([
      'done',
      'done',
      'running',
      'pending',
    ])
    expect(segments(bar('restart', 'booting from the snapshot').markup)).toEqual([
      'done',
      'done',
      'running',
    ])
  })

  it('marks the step a failure stopped on, and nothing after it', () => {
    const failed = bar('prepare', 'running setup', true)
    expect(segments(failed.markup)).toEqual(['done', 'done', 'done', 'failed'])
    expect(failed.markup).toContain('aria-label="running setup failed"')
  })

  it('is a progressbar over the steps, with no percentage', () => {
    const first = bar('prepare', '')
    expect(first.coarse).toBe('preparing the image')
    expect(first.markup).toContain('role="progressbar"')
    expect(first.markup).toContain('aria-valuemax="4"')
    // No percentage and no count: the node reports which step, and no more.
    expect(first.markup).not.toContain('%')
  })
})
