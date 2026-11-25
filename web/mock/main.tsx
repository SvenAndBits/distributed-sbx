import { CSPProvider } from '@base-ui/react/csp-provider'
import { Tooltip } from '@base-ui/react/tooltip'
import { StrictMode, useEffect } from 'react'
import { createRoot } from 'react-dom/client'

import './mock.css'
import { apply as applyTheme, chooseTheme } from '../src/ui/theme.ts'
import { mocks, type Scene } from './catalog.tsx'
import { Viewer } from './viewer.tsx'

export type { Mock, Scene } from './catalog.tsx'

/**
 * The page `make mock` builds.
 *
 * Every `*.mock.tsx` beside this file is one mock: it exports `scenes`, and
 * each scene renders the changed part of a screen with the app's own
 * components in one of its states. The viewer groups those states under one
 * tab per mock. Each scene gets a document so portals and focus traps stay
 * inside its preview. The mock files are gitignored.
 */

function PreviewDocument({ scene, scenarioId }: { scene: Scene; scenarioId: string }) {
  useEffect(() => {
    function themeChanged(event: MessageEvent<unknown>) {
      // A scene accepts theme choices only from its same-origin viewer.
      if (event.origin !== location.origin || event.source !== parent) return
      if (event.data === 'dark' || event.data === 'light') chooseTheme(event.data)
    }
    window.addEventListener('message', themeChanged)
    let painted = 0
    function invalidated() {
      // Navigation clears this document's readiness marker before queued messages are handled.
      cancelAnimationFrame(painted)
      delete document.documentElement.dataset.mockReadyToken
    }
    function paint() {
      // Let dialog mount effects finish while the document is inert. Their
      // autofocus must not scroll the outer page to each preview as it starts.
      painted = requestAnimationFrame(() => {
        // The first paint can mount a portal's focus manager. Keep it inert
        // through that paint and its effects before exposing the preview.
        painted = requestAnimationFrame(() => {
          document.body.inert = false
          const documentToken = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
            byte.toString(16).padStart(2, '0'),
          ).join('')
          document.documentElement.dataset.mockReadyToken = documentToken
          parent.postMessage({ type: 'mock-ready', scenarioId, documentToken }, location.origin)
        })
      })
    }
    function shown(event: PageTransitionEvent) {
      if (event.persisted) paint()
    }
    window.addEventListener('beforeunload', invalidated)
    window.addEventListener('pagehide', invalidated)
    window.addEventListener('pageshow', shown)
    paint()
    return () => {
      invalidated()
      window.removeEventListener('beforeunload', invalidated)
      window.removeEventListener('pagehide', invalidated)
      window.removeEventListener('pageshow', shown)
      window.removeEventListener('message', themeChanged)
    }
  }, [scenarioId])
  return <main className="min-h-dvh bg-paper p-6 text-ink">{scene.render()}</main>
}

applyTheme()
const params = new URLSearchParams(location.search)
let page = <Viewer mocks={mocks} />
if (params.has('scenario')) {
  const scenarioId = params.get('scenario') ?? ''
  const [elementId, sceneId] = scenarioId.split('/')
  // Preview requests must name exactly one combined stable identity.
  if (scenarioId !== `${elementId}/${sceneId}`)
    throw new Error('Mock scenario ID must contain one element and scene')
  const selected = mocks
    .find((mock) => mock.id === elementId)
    ?.scenes.find((scene) => scene.id === sceneId)
  // Reject invalid preview URLs rather than drawing a different scenario.
  if (!selected) throw new Error('Mock scene does not exist')
  document.body.inert = true
  const theme = params.get('theme')
  if (theme === 'light' || theme === 'dark') chooseTheme(theme)
  page = <PreviewDocument scene={selected} scenarioId={scenarioId} />
}

const host = document.getElementById('app')
if (!host) throw new Error('the page has no #app to draw in')

createRoot(host).render(
  <StrictMode>
    <CSPProvider disableStyleElements>
      <Tooltip.Provider>{page}</Tooltip.Provider>
    </CSPProvider>
  </StrictMode>,
)
