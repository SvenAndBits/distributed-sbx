// @vitest-environment jsdom
import { act, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it } from 'vitest'
import { Anchored, Details, Modal } from './kit.tsx'
import { Select } from './select.tsx'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let cleanup: (() => void) | undefined
afterEach(() => {
  cleanup?.()
  cleanup = undefined
})

function mount(element: React.ReactNode) {
  const container = document.createElement('div')
  document.body.append(container)
  const root = createRoot(container)
  act(() => root.render(element))
  cleanup = () => {
    act(() => root.unmount())
    container.remove()
  }
}

/** A dialog that opens a second one from inside it, as New topic opens the OAuth client. */
function Outer() {
  const [inner, setInner] = useState(false)
  const [draft, setDraft] = useState('')
  return (
    <Modal title="Level 1" onCancel={() => {}} footer={null}>
      <input aria-label="Field 1" value={draft} onChange={(e) => setDraft(e.target.value)} />
      <button type="button" onClick={() => setInner(true)}>
        Open 2
      </button>
      {inner ? <Inner depth={2} onCancel={() => setInner(false)} /> : null}
    </Modal>
  )
}

function Inner({
  depth,
  sealed = false,
  onCancel,
}: {
  depth: number
  sealed?: boolean
  onCancel: () => void
}) {
  const [inner, setInner] = useState(false)
  return (
    <Modal title={`Level ${depth}`} sealed={sealed} onCancel={onCancel} footer={null}>
      <button type="button" onClick={() => setInner(true)}>
        Open {depth + 1}
      </button>
      {inner ? (
        <Modal title={`Level ${depth + 1}`} onCancel={() => setInner(false)} footer={null}>
          <p>deepest</p>
        </Modal>
      ) : null}
    </Modal>
  )
}

const dialogs = () => [...document.querySelectorAll('[role="dialog"], [role="alertdialog"]')]
const shown = (text: string) =>
  [...document.querySelectorAll('h2')].filter(
    (heading) => heading.textContent === text && heading.closest('.hidden') === null,
  )
const button = (name: string) => {
  const found = [...document.querySelectorAll('button')].find(
    (candidate) => candidate.textContent === name || candidate.getAttribute('aria-label') === name,
  )
  if (found === undefined) throw new Error(`no button ${name}`)
  return found
}

it('draws a dialog opened inside another as a page in its place', () => {
  mount(<Outer />)
  act(() => button('Open 2').click())

  expect(dialogs()).toHaveLength(1)
  expect(dialogs()[0]?.getAttribute('aria-label')).toBe('Level 2')
  expect(shown('Level 1')).toHaveLength(0)
  expect(shown('Level 2')).toHaveLength(1)
  expect(document.activeElement).toBe(button('Open 3'))
})

it('goes back to the dialog underneath with its state and focus kept', () => {
  mount(<Outer />)
  const field = document.querySelector<HTMLInputElement>('[aria-label="Field 1"]')
  if (field === null) throw new Error('no field')
  act(() => {
    const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')?.set
    set?.call(field, 'kept')
    field.dispatchEvent(new Event('input', { bubbles: true }))
  })
  const opener = button('Open 2')
  act(() => opener.focus())
  act(() => opener.click())
  act(() => button('Back to Level 1').click())

  expect(dialogs()[0]?.getAttribute('aria-label')).toBe('Level 1')
  expect(shown('Level 1')).toHaveLength(1)
  // Queried again: a remount would leave the old node holding the value.
  expect(document.querySelector<HTMLInputElement>('[aria-label="Field 1"]')).toBe(field)
  expect(field.value).toBe('kept')
  expect(document.activeElement).toBe(opener)
})

it('shows only the deepest page and steps back one level at a time', () => {
  mount(<Outer />)
  act(() => button('Open 2').click())
  act(() => button('Open 3').click())

  expect(dialogs()).toHaveLength(1)
  expect(shown('Level 3')).toHaveLength(1)
  expect(shown('Level 2')).toHaveLength(0)

  act(() => button('Back to Level 2').click())
  expect(shown('Level 2')).toHaveLength(1)
  expect(dialogs()[0]?.getAttribute('aria-label')).toBe('Level 2')
})

const pressEscape = () =>
  act(() => {
    document.activeElement?.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }),
    )
  })

it('gives Escape to the page on screen', () => {
  mount(<Outer />)
  act(() => button('Open 2').click())
  pressEscape()

  expect(dialogs()).toHaveLength(1)
  expect(shown('Level 1')).toHaveLength(1)
})

it('keeps a sealed page open against Escape and its Back button', () => {
  function Sealed() {
    const [open, setOpen] = useState(true)
    return (
      <Modal title="Level 1" onCancel={() => {}} footer={null}>
        {open ? <Inner depth={2} sealed onCancel={() => setOpen(false)} /> : null}
      </Modal>
    )
  }
  mount(<Sealed />)
  pressEscape()

  expect(shown('Level 2')).toHaveLength(1)
  expect(button('Back to Level 1').disabled).toBe(true)
})

it('focuses a tabbable control, not the hidden input beside a radio', () => {
  function Radios() {
    return (
      <Modal title="Level 1" onCancel={() => {}} footer={null}>
        <Modal title="Level 2" onCancel={() => {}} footer={null}>
          <input aria-hidden="true" tabIndex={-1} aria-label="Hidden" />
          <button type="button">First</button>
        </Modal>
      </Modal>
    )
  }
  mount(<Radios />)

  expect(document.activeElement).toBe(button('First'))
})

/** A dialog that says whether it is still open, with whatever is put inside it. */
function Closable({ children }: { children?: React.ReactNode }) {
  const [open, setOpen] = useState(true)
  return open ? (
    <Modal title="Outer" onCancel={() => setOpen(false)} footer={null}>
      <button type="button">Inside</button>
      {children}
    </Modal>
  ) : (
    <p>closed</p>
  )
}

it('still closes on Escape with a closed Details inside it', () => {
  mount(
    <Closable>
      <Details about="x" title="x">
        y
      </Details>
    </Closable>,
  )
  expect(dialogs()).toHaveLength(1)
  pressEscape()

  expect(dialogs()).toHaveLength(0)
})

it('gives Escape to an open Details popover, then to the dialog', () => {
  mount(
    <Closable>
      <Details about="x" title="Facts">
        y
      </Details>
    </Closable>,
  )
  act(() => button('Details on x').click())
  const outer = () => dialogs().filter((dialog) => dialog.getAttribute('aria-label') === 'Outer')
  expect(document.body.textContent).toContain('Facts')
  expect(outer()).toHaveLength(1)

  pressEscape()
  expect(document.body.textContent).not.toContain('Facts')
  expect(outer()).toHaveLength(1)

  pressEscape()
  expect(outer()).toHaveLength(0)
})

it('gives Escape to an open Anchored popover, then to the dialog', () => {
  function WithPopover() {
    const [open, setOpen] = useState(true)
    const anchor = useRef<HTMLButtonElement>(null)
    return (
      <Closable>
        <button type="button" ref={anchor}>
          Anchor
        </button>
        {open ? (
          <Anchored anchor={anchor} title="Pop" onCancel={() => setOpen(false)} footer={null} />
        ) : null}
      </Closable>
    )
  }
  mount(<WithPopover />)
  const outer = () => dialogs().filter((dialog) => dialog.getAttribute('aria-label') === 'Outer')
  expect(outer()).toHaveLength(1)

  pressEscape()
  expect(document.body.textContent).not.toContain('Pop')
  expect(outer()).toHaveLength(1)

  pressEscape()
  expect(outer()).toHaveLength(0)
})

it('still closes on Escape after a Select in it has had focus', async () => {
  mount(
    <Closable>
      <Select
        label="Choice"
        items={[
          { value: 'a', label: 'A' },
          { value: 'b', label: 'B' },
        ]}
        value="a"
        onChange={() => {}}
      />
    </Closable>,
  )
  expect(dialogs()).toHaveLength(1)
  // Focus is what makes Base UI keep the Select's popup mounted while closed.
  const trigger = document.querySelector<HTMLElement>('[aria-label="Choice"]')
  if (trigger === null) throw new Error('no Select trigger')
  act(() => trigger.focus())
  await act(() => new Promise((resolve) => setTimeout(resolve, 0)))
  expect(document.querySelector('[role="listbox"]')).not.toBeNull()

  pressEscape()
  expect(dialogs()).toHaveLength(0)
})
