// The page `src/ui/pdf-preview.browser.test.ts` loads: one PDF preview under
// the shared file header, reading `/fixture.pdf` through a media link.
import '../src/globals.css'
import { useState } from 'react'
import { createRoot } from 'react-dom/client'
import { FileHeader } from '../src/ui/file-header.tsx'
import type { FilePreviewState } from '../src/ui/file-preview.tsx'
import { FilePreview } from '../src/ui/file-preview.tsx'
import { pageCount } from '../src/ui/pdf-preview.tsx'

declare global {
  var pdfFixture: { violations: string[] }
}

globalThis.pdfFixture = { violations: [] }
document.addEventListener('securitypolicyviolation', (event) =>
  pdfFixture.violations.push(`${event.effectiveDirective} ${event.blockedURI}`),
)

const state: FilePreviewState = {
  status: 'ready',
  details: { kind: 'document', status: 'ready', format: 'pdf', document: { version: '1.4' } },
  size: Number(new URLSearchParams(location.search).get('size')),
  capBytes: 64 << 20,
}

const mediaLink = async () => ({
  url: new URL('/fixture.pdf', location.href).href,
  expiresAt: new Date(Date.now() + 300_000).toISOString(),
})

const readImage = () => Promise.reject(new Error('A PDF preview reads no whole image'))

function Fixture() {
  const [pages, setPages] = useState<number>()
  return (
    <div className="flex h-screen flex-col bg-card">
      <FileHeader path="/work/text.pdf" state={pageCount(pages)} onDownload={() => undefined} />
      <div className="relative min-h-0 flex-1">
        <FilePreview
          name="text.pdf"
          state={state}
          readImage={readImage}
          mediaLink={mediaLink}
          onPages={setPages}
          onRetry={() => undefined}
        />
      </div>
    </div>
  )
}

const root = document.querySelector('#root')
if (!root) throw new Error('The fixture page has no #root')
createRoot(root).render(<Fixture />)
