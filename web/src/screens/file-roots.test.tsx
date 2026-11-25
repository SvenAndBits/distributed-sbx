// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import { useFileRoots } from './file-roots.ts'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('remembers changing working directories per topic, and follows file origins', async () => {
  const container = document.createElement('div')
  const root = createRoot(container)
  let latest: ReturnType<typeof useFileRoots> | undefined
  const current = () => {
    // The test must mount its probe before asking for the hook's result.
    if (latest === undefined) throw new Error('the root history has not rendered')
    return latest
  }
  function Probe({
    identity,
    cwd,
    file,
  }: {
    identity: string
    cwd: string
    file?: { path: string; root: string }
  }) {
    latest = useFileRoots(identity, cwd, file, [])
    return null
  }
  const render = async (identity: string, cwd: string, file?: { path: string; root: string }) => {
    await act(async () => root.render(<Probe identity={identity} cwd={cwd} file={file} />))
  }
  try {
    await render('host/topic-a', '/first')
    await render('host/topic-a', '/second')
    expect(current().history).toEqual(['/first', '/second'])
    expect(current().root).toBe('/second')
    await act(async () => current().select('/first'))
    await render('host/topic-a', '/second')
    expect(current().root).toBe('/first')
    await render('host/topic-b', '/other')
    expect(current().history).toEqual(['/other'])
    await render('sandbox/topic-a', '/first')
    expect(current().history).toEqual(['/first'])
    await render('host/topic-a', '/second')
    expect(current().root).toBe('/first')
    const file = { root: '/second', path: '/second/nested/file.txt' }
    await render('host/topic-a', '/second', file)
    expect(current().root).toBe('/second')
    await render('host/topic-a', '/third', file)
    expect(current().root).toBe('/third')
    await render('host/topic-a', '/third')
    await render('host/topic-a', '/third', file)
    expect(current().root).toBe('/second')
    expect(current().history).toEqual(['/first', '/second', '/third'])
  } finally {
    await act(async () => root.unmount())
  }
})
