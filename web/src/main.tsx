import { CSPProvider } from '@base-ui/react/csp-provider'
import { Tooltip } from '@base-ui/react/tooltip'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'

import { inDesktopShell } from './api/desktop.ts'
import { returnGoogleAuthorization } from './api/google.ts'
import { registerAppWorker } from './api/google-worker.ts'
import './globals.css'
import { App } from './app.tsx'
import { acceptLeadingFontWhitespace } from './ui/canvas-font.ts'
import { apply as applyTheme } from './ui/theme.ts'

/**
 * Where the app starts.
 *
 * The service worker is registered here rather than anywhere in the app,
 * because it is about this bundle rather than about anything the app does. What
 * it buys is an app that opens instantly and survives a connection that comes
 * and goes — not a hub that works offline, which is not a thing that can exist:
 * the topics and the terminals are all on other machines.
 */

// Before anything is drawn, so an operator who chose a theme last time is not
// shown the other one first. Nobody who has not chosen needs this: the
// stylesheet follows the system on its own.
applyTheme()

// Before xterm loads: its WebGL renderer sets canvas fonts this engine may reject.
acceptLeadingFontWhitespace(
  CanvasRenderingContext2D.prototype,
  document.createElement('canvas').getContext('2d'),
)

const googleCallback = !inDesktopShell() && returnGoogleAuthorization()

const host = document.getElementById('app')
if (!host) throw new Error('Missing #app mount element')

// `disableStyleElements`: a scroll area would otherwise write a `<style>` into
// the page to hide its viewport's native bar, and nothing of the library's
// writes stylesheets here — the security-policy test holds that line. The rule
// is in `globals.css`.
createRoot(host).render(
  <StrictMode>
    <CSPProvider disableStyleElements>
      <Tooltip.Provider delay={0}>
        {googleCallback ? (
          <main className="p-6">
            <h1 className="text-lg font-medium">Google authorization returned</h1>
            <button type="button" className="btn mt-4" onClick={() => window.close()}>
              Close
            </button>
          </main>
        ) : (
          <App />
        )}
      </Tooltip.Provider>
    </CSPProvider>
  </StrictMode>,
)

// Not in the desktop shell. There the bundle is already on the disk it is
// served from, so there is nothing for a cache to save — and a webview serving
// a custom scheme refuses to register a worker at all, which would be a
// rejected promise on every start and an error in the console of an app that
// is working perfectly.
if ('serviceWorker' in navigator && import.meta.env.PROD && !inDesktopShell()) {
  window.addEventListener('load', () => {
    // Most of the app works without a worker. Browser Google login separately
    // requires an active worker's no-store handshake before starting OAuth.
    registerAppWorker().catch((error: unknown) =>
      console.error('service worker registration failed', error),
    )
  })
}
