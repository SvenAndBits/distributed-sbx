import { describe, expect, it } from 'vitest'

import { acceptLeadingFontWhitespace, acceptsLeadingWhitespace } from './canvas-font.ts'

/** A context whose `font` setter behaves like Chromium 156 when `strict`. */
function contextType(strict: boolean): new () => { font: string } {
  return class {
    #font = '10px sans-serif'

    get font(): string {
      return this.#font
    }

    set font(value: string) {
      if (strict && value !== value.trimStart()) return
      this.#font = value.trim()
    }
  }
}

describe('canvas font values with leading whitespace', () => {
  it('reports an engine that rejects them', () => {
    expect(acceptsLeadingWhitespace(new (contextType(true))())).toBe(false)
    expect(acceptsLeadingWhitespace(new (contextType(false))())).toBe(true)
  })

  it('reach a rejecting engine without the whitespace', () => {
    const Context = contextType(true)
    acceptLeadingFontWhitespace(Context.prototype, new Context())

    const context = new Context()
    context.font = ' bold 13px "CaskaydiaMono NF", monospace'

    expect(context.font).toBe('bold 13px "CaskaydiaMono NF", monospace')
  })

  it('leave an accepting engine with its own setter', () => {
    const Context = contextType(false)
    const before = Object.getOwnPropertyDescriptor(Context.prototype, 'font')
    acceptLeadingFontWhitespace(Context.prototype, new Context())

    expect(Object.getOwnPropertyDescriptor(Context.prototype, 'font')).toEqual(before)
  })

  it('refuses a prototype that does not declare the font setter', () => {
    const Context = contextType(true)

    expect(() => acceptLeadingFontWhitespace({}, new Context())).toThrow(
      'The canvas context prototype has no font setter',
    )
  })

  it('does nothing without a 2D context', () => {
    const Context = contextType(true)
    const before = Object.getOwnPropertyDescriptor(Context.prototype, 'font')
    acceptLeadingFontWhitespace(Context.prototype, null)

    expect(Object.getOwnPropertyDescriptor(Context.prototype, 'font')).toEqual(before)
  })
})
