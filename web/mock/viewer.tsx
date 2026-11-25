import { Tabs } from '@base-ui/react/tabs'
import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { Scrolled } from '../src/ui/scroll-area.tsx'
import { chooseTheme, type Theme, useTheme } from '../src/ui/theme.ts'
import type { Mock } from './catalog.tsx'
import {
  clearPreviewReady,
  currentPreviewDocument,
  markPreviewReady,
  previewReady,
} from './readiness.ts'

function showScenario(id: string) {
  const section = document.getElementById(`scenario-${id}`)
  // A contents control must point to a section rendered by this template.
  if (!section) throw new Error('Mock scenario section does not exist')
  section.scrollIntoView({ block: 'start', behavior: 'instant' })
}

function Preview({ id, name, theme }: { id: string; name: string; theme: Theme }) {
  const frame = useRef<HTMLIFrameElement>(null)
  const [initialTheme] = useState(theme)
  const [ready, setReady] = useState(false)

  useEffect(() => {
    let detachLifecycle = () => {}
    function loaded(event: MessageEvent<unknown>) {
      const preview = frame.current
      // Only this preview's same-origin document can announce that its scene is painted.
      if (!preview || event.origin !== location.origin || event.source !== preview.contentWindow)
        return
      const data = event.data
      if (!data || typeof data !== 'object' || !('type' in data) || data.type !== 'mock-ready')
        return
      const token = 'documentToken' in data ? data.documentToken : undefined
      const document = currentPreviewDocument(preview, token)
      if (!document || typeof token !== 'string') return
      // A preview reports readiness only for the scenario this frame shows.
      if (!('scenarioId' in data) || data.scenarioId !== id) return
      detachLifecycle()
      const invalidated = () => {
        // Revoke readiness synchronously at navigation start, before load or React's next render.
        clearPreviewReady(preview)
        delete document.documentElement.dataset.mockReadyToken
        setReady(false)
      }
      const child = document.defaultView
      // A detached preview cannot establish a live document binding.
      if (!child) return
      child.addEventListener('beforeunload', invalidated)
      child.addEventListener('pagehide', invalidated)
      detachLifecycle = () => {
        child.removeEventListener('beforeunload', invalidated)
        child.removeEventListener('pagehide', invalidated)
      }
      markPreviewReady(preview, document, token)
      setReady(true)
    }
    window.addEventListener('message', loaded)
    return () => {
      window.removeEventListener('message', loaded)
      detachLifecycle()
      if (frame.current) clearPreviewReady(frame.current)
    }
  }, [id])

  useEffect(() => {
    if (ready) frame.current?.contentWindow?.postMessage(theme, location.origin)
  }, [ready, theme])

  return (
    <section id={`scenario-${id}`} className="mock-scenario">
      <h2>{name}</h2>
      <iframe
        ref={frame}
        title={`${name} preview`}
        src={`./index.html?scenario=${encodeURIComponent(id)}&theme=${initialTheme}`}
        data-scenario={id}
        data-ready={ready}
        onLoad={() => {
          // Load can follow a valid readiness message; never revoke that current-document binding.
          if (frame.current && !previewReady(frame.current)) {
            clearPreviewReady(frame.current)
            setReady(false)
          }
        }}
        inert={!ready}
        className={ready ? '' : 'invisible'}
      />
    </section>
  )
}

/** The template owns navigation and preview lifetimes; mock files only supply named scenes. */
export function Viewer({ mocks }: { mocks: Mock[] }) {
  const [chosen, choose] = useState(mocks[0]?.id ?? '')
  const theme = useTheme()
  const viewer = useRef<HTMLDivElement>(null)
  const bar = useRef<HTMLElement>(null)

  useLayoutEffect(() => {
    const container = viewer.current
    const toolbar = bar.current
    // Both refs belong to this template and must exist before measuring its layout.
    if (!container || !toolbar) throw new Error('Mock viewer toolbar is not mounted')
    const measure = () => {
      container.style.setProperty(
        '--mock-bar-height',
        `${toolbar.getBoundingClientRect().height}px`,
      )
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(toolbar)
    return () => observer.disconnect()
  }, [])

  return (
    <Tabs.Root
      ref={viewer}
      value={chosen}
      onValueChange={choose}
      className="mock-viewer bg-paper text-ink"
    >
      <header
        ref={bar}
        className="mock-bar flex flex-wrap items-center gap-1 border-b border-line bg-surface px-3 py-1.5"
      >
        <Tabs.List className="flex flex-wrap gap-1" aria-label="Mock elements">
          {mocks.map((mock) => (
            <Tabs.Tab
              key={mock.id}
              value={mock.id}
              className={mock.id === chosen ? 'btn btn-primary' : 'btn'}
            >
              {mock.title}
            </Tabs.Tab>
          ))}
        </Tabs.List>
        <span className="grow" />
        <button
          type="button"
          className="btn"
          onClick={() => chooseTheme(theme === 'dark' ? 'light' : 'dark')}
        >
          {theme === 'dark' ? 'Light' : 'Dark'}
        </button>
      </header>
      {mocks.map((mock) => (
        <Tabs.Panel key={mock.id} value={mock.id} keepMounted className="mock-page">
          <aside>
            <nav className="mock-toc" aria-label={`${mock.title} scenarios`}>
              <h2>Scenarios</h2>
              <Scrolled className="min-h-0" content="p-1">
                <ul>
                  {mock.scenes.map((scene) => (
                    <li key={scene.id}>
                      <button type="button" onClick={() => showScenario(`${mock.id}/${scene.id}`)}>
                        {scene.name}
                      </button>
                    </li>
                  ))}
                </ul>
              </Scrolled>
            </nav>
          </aside>
          <main className="min-w-0">
            <h1>{mock.title}</h1>
            {mock.scenes.map((scene) => (
              <Preview
                key={scene.id}
                id={`${mock.id}/${scene.id}`}
                name={scene.name}
                theme={theme}
              />
            ))}
          </main>
        </Tabs.Panel>
      ))}
    </Tabs.Root>
  )
}
