import type {
  PDFDocumentLoadingTask,
  PDFDocumentProxy,
  PDFPageProxy,
  RenderTask,
  TextLayer,
} from 'pdfjs-dist'
import { useEffect, useRef, useState } from 'react'
import type { MediaLinkResponse } from '../api/types.ts'
import { Notice } from './notice.tsx'
import { openPdf } from './pdf.ts'
import { Skeleton } from './skeleton.tsx'

/** A page is drawn within this distance of the scrolled area and released beyond it. */
const DRAW_MARGIN = '200% 0px'

type Opened =
  | { status: 'loading' }
  | {
      status: 'ready'
      document: PDFDocumentProxy
      TextLayer: typeof TextLayer
      aspect: number
      fail: (error: Error) => void
    }
  | { status: 'error'; error: string }
  | { status: 'password' }

function failed(error: unknown): Opened {
  // pdf.js asks for a password through this exception when no `onPassword` is set.
  if (error instanceof Error && error.name === 'PasswordException') return { status: 'password' }
  return {
    status: 'error',
    error: `Could not read PDF: ${error instanceof Error ? error.message : String(error)}`,
  }
}

/**
 * A PDF's pages, stacked and fit to the column's width, each drawn when it
 * nears `root`'s visible area. `onPages` receives the page count once the
 * document opens and `undefined` while it does not show; keep it stable.
 * `onRetry` is the pane's: it reloads the file's details, so a reopened
 * document reads the file at its current size.
 */
export function PdfPages({
  mediaLink,
  size,
  root,
  onPages,
  onRetry,
}: {
  mediaLink: () => Promise<MediaLinkResponse>
  size: number
  /** The scrolling element the pages lie in. */
  root: HTMLElement | null
  onPages?: (pages: number | undefined) => void
  onRetry: () => void
}) {
  const [opened, setOpened] = useState<Opened>({ status: 'loading' })

  useEffect(() => {
    let live = true
    let loading: PDFDocumentLoadingTask | undefined
    setOpened({ status: 'loading' })
    const fail = (error: Error) => {
      if (!live) return
      live = false
      setOpened(failed(error))
      void loading?.destroy()
    }
    const open = async () => {
      const pdf = await openPdf({ mediaLink, size, onFailure: fail })
      loading = pdf.loading
      if (!live) return void loading.destroy()
      const document = await loading.promise
      const first = await document.getPage(1)
      const { width, height } = first.getViewport({ scale: 1 })
      if (live)
        setOpened({
          status: 'ready',
          document,
          TextLayer: pdf.TextLayer,
          aspect: width / height,
          fail,
        })
    }
    void open().catch(fail)

    return () => {
      live = false
      void loading?.destroy()
    }
  }, [mediaLink, size])

  const pages = opened.status === 'ready' ? opened.document.numPages : undefined
  useEffect(() => {
    onPages?.(pages)
    return () => onPages?.(undefined)
  }, [pages, onPages])

  if (opened.status === 'loading')
    return (
      <div role="status" aria-label="Loading PDF" className="grid w-full gap-3">
        <Skeleton className="aspect-[210/297] w-full" />
      </div>
    )
  if (opened.status === 'password')
    return (
      <div className="flex h-80 w-full items-center justify-center rounded border border-line bg-surface p-4 text-center">
        <p role="status" className="text-sm text-dim">
          PDF is password-protected
        </p>
      </div>
    )
  if (opened.status === 'error')
    return (
      <div className="flex h-80 w-full flex-col items-center justify-center gap-3 rounded border border-line bg-surface p-4 text-center">
        <h3 className="text-sm font-medium">Could not preview file</h3>
        <Notice severity="error">{opened.error}</Notice>
        <button type="button" className="btn" onClick={onRetry}>
          Retry
        </button>
      </div>
    )
  return (
    <div className="grid w-full gap-3">
      {Array.from({ length: opened.document.numPages }, (_, index) => (
        <Page
          // biome-ignore lint/suspicious/noArrayIndexKey: Page numbers are the pages' identities.
          key={index}
          number={index + 1}
          opened={opened}
          root={root}
        />
      ))}
    </div>
  )
}

/**
 * One page: pdf.js paints the canvas in the document's own colours, so the
 * page stays white in the dark theme. The selectable text layer lies over it.
 */
function Page({
  number,
  opened: { document, TextLayer, aspect, fail },
  root,
}: {
  number: number
  opened: Extract<Opened, { status: 'ready' }>
  root: HTMLElement | null
}) {
  const element = useRef<HTMLElement>(null)
  const canvas = useRef<HTMLCanvasElement>(null)
  const text = useRef<HTMLDivElement>(null)
  const [near, setNear] = useState(false)
  const [width, setWidth] = useState(0)
  const [shape, setShape] = useState(aspect)
  const [drawn, setDrawn] = useState(false)

  useEffect(() => {
    const target = element.current
    if (!target || !root) return
    const observer = new IntersectionObserver(
      (entries) => {
        const entry = entries.at(-1)
        if (entry) setNear(entry.isIntersecting)
      },
      { root, rootMargin: DRAW_MARGIN },
    )
    observer.observe(target)
    return () => observer.disconnect()
  }, [root])

  useEffect(() => {
    const target = element.current
    if (!target) return
    const observer = new ResizeObserver((entries) => {
      const entry = entries.at(-1)
      if (entry) setWidth(Math.floor(entry.contentRect.width))
    })
    observer.observe(target)
    return () => observer.disconnect()
  }, [])

  useEffect(() => {
    const surface = canvas.current
    const layer = text.current
    // A page is drawn only near the visible area and once its ResizeObserver has
    // measured the column, since the width sets the scale.
    if (!near || width === 0 || !surface || !layer) return
    let live = true
    let rendering: RenderTask | undefined
    let selectable: TextLayer | undefined
    let drawing: PDFPageProxy | undefined
    const draw = async () => {
      const page = await document.getPage(number)
      drawing = page
      if (!live) return
      const natural = page.getViewport({ scale: 1 })
      const viewport = page.getViewport({ scale: width / natural.width })
      setShape(natural.width / natural.height)
      const ratio = window.devicePixelRatio || 1
      surface.width = Math.floor(viewport.width * ratio)
      surface.height = Math.floor(viewport.height * ratio)
      rendering = page.render({
        canvas: surface,
        viewport,
        transform: ratio === 1 ? undefined : [ratio, 0, 0, ratio, 0, 0],
      })
      layer.style.setProperty('--total-scale-factor', String(viewport.scale))
      selectable = new TextLayer({
        textContentSource: page.streamTextContent(),
        container: layer,
        viewport,
      })
      await Promise.all([rendering.promise, selectable.render()])
      if (live) setDrawn(true)
    }
    void draw().catch((error: Error) => {
      // Scrolling away or resizing cancels a draw in progress; that is not a failure.
      if (live && error.name !== 'RenderingCancelledException') fail(error)
    })

    return () => {
      live = false
      rendering?.cancel()
      selectable?.cancel()
      // Frees the page's parsed operators and fonts; pdf.js defers this until a cancelled render ends.
      drawing?.cleanup()
      layer.replaceChildren()
      surface.width = 0
      surface.height = 0
      setDrawn(false)
    }
  }, [document, TextLayer, number, near, width, fail])

  return (
    <section
      ref={element}
      aria-label={`Page ${number}`}
      className="relative w-full overflow-hidden rounded-sm border border-line shadow-sm"
      style={{ aspectRatio: shape }}
    >
      {drawn ? null : <Skeleton className="absolute inset-0 rounded-none" />}
      <canvas ref={canvas} className="absolute inset-0 size-full" />
      <div ref={text} className="textLayer" />
    </section>
  )
}

/** The header's word for a PDF's page count. */
export function pageCount(pages: number | undefined): string | undefined {
  if (pages === undefined) return undefined
  return `${pages} ${pages === 1 ? 'page' : 'pages'}`
}
