import type { PDFDocumentLoadingTask, TextLayer } from 'pdfjs-dist'
import workerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'
import type { MediaLinkResponse } from '../api/types.ts'

/**
 * The most bytes one request asks for. pdf.js merges adjacent missing chunks
 * into one larger span, and hubd answers a sandbox file whose node reports no
 * strong ETag with at most one 512 KiB node read (`mediaNodeChunkSize`), so
 * the transport splits every span into requests of this size.
 */
export const PDF_RANGE_CHUNK = 256 * 1024

/** How hubd answers a media link that has expired or no longer names a file. */
const LINK_UNAVAILABLE = 404

/**
 * Opens a PDF through short-lived media links (ADR 0042), reading only the
 * byte ranges pdf.js asks for (ADR 0041). Every request carries `Range`: hubd
 * refuses a whole read of a sandbox file whose node reports no strong ETag,
 * and pdf.js's own URL loader always starts with a whole `GET`.
 *
 * `onFailure` receives a range read that failed after the document opened;
 * pdf.js has no error path for a range transport, so the caller destroys the
 * document. `TextLayer` comes from the same lazily loaded module.
 */
export async function openPdf({
  mediaLink,
  size,
  onFailure,
}: {
  mediaLink: () => Promise<MediaLinkResponse>
  size: number
  onFailure: (error: Error) => void
}): Promise<{ loading: PDFDocumentLoadingTask; TextLayer: typeof TextLayer }> {
  const pdfjs = await import('pdfjs-dist')
  pdfjs.GlobalWorkerOptions.workerSrc = workerUrl

  class MediaRanges extends pdfjs.PDFDataRangeTransport {
    #link: Promise<MediaLinkResponse>
    /** The ETag, or Last-Modified without one, of the first read. */
    #version: string | undefined
    #abort = new AbortController()

    constructor(first: MediaLinkResponse) {
      super(size, null)
      this.#link = Promise.resolve(first)
    }

    override requestDataRange(begin: number, end: number) {
      // After pdf.js destroys the document it calls `abort`; a read finishing
      // later has no stream to deliver to, and its failure is not the document's.
      void this.#read(begin, end).then(
        (bytes) => {
          if (!this.#abort.signal.aborted) this.onDataRange(begin, bytes)
        },
        (error: Error) => {
          if (!this.#abort.signal.aborted) onFailure(error)
        },
      )
    }

    override abort() {
      this.#abort.abort()
    }

    /** Reads `[begin, end)` in requests of at most `PDF_RANGE_CHUNK` bytes, in order. */
    async #read(begin: number, end: number): Promise<Uint8Array> {
      const bytes = new Uint8Array(end - begin)
      for (let at = begin; at < end; at += PDF_RANGE_CHUNK) {
        bytes.set(await this.#readPiece(at, Math.min(end, at + PDF_RANGE_CHUNK)), at - begin)
      }
      return bytes
    }

    async #readPiece(begin: number, end: number): Promise<Uint8Array> {
      const used = this.#link
      let response = await this.#get((await used).url, begin, end)
      // Link expiry (5 minutes): renew once, shared by reads that failed together.
      if (response.status === LINK_UNAVAILABLE) {
        if (this.#link === used) {
          this.#link = mediaLink()
          // Reads that await the renewal report its failure; this keeps it handled.
          this.#link.catch(() => undefined)
        }
        response = await this.#get((await this.#link).url, begin, end)
      }
      if (response.status !== 206) throw new Error(await problem(response))
      // Version integrity: the file can change between any two reads, through the
      // same link or a renewed one. hubd sends a strong ETag when it has one and
      // otherwise the node's Last-Modified; the file's total length must hold too.
      const total = /\/(\d+)$/.exec(response.headers.get('Content-Range') ?? '')?.[1]
      const version = response.headers.get('ETag') ?? response.headers.get('Last-Modified') ?? ''
      this.#version ??= version
      if (Number(total) !== size || version !== this.#version)
        throw new Error('The file changed while it was being read')
      const bytes = new Uint8Array(await response.arrayBuffer())
      // Protocol integrity: pdf.js places the bytes at `begin` without checking their length.
      if (bytes.length !== end - begin) throw new Error('The media server returned a short range')
      return bytes
    }

    #get(url: string, begin: number, end: number): Promise<Response> {
      return fetch(url, {
        headers: { Range: `bytes=${begin}-${end - 1}` },
        signal: this.#abort.signal,
      })
    }
  }

  const transport = new MediaRanges(await mediaLink())
  const assets = new URL('pdfjs/', document.baseURI).href
  const loading = pdfjs.getDocument({
    // The transport carries the length; this build has no `length` option.
    range: transport,
    rangeChunkSize: PDF_RANGE_CHUNK,
    disableStream: true,
    disableAutoFetch: true,
    cMapUrl: `${assets}cmaps/`,
    standardFontDataUrl: `${assets}standard_fonts/`,
    wasmUrl: `${assets}wasm/`,
    iccUrl: `${assets}iccs/`,
  })
  return { loading, TextLayer: pdfjs.TextLayer }
}

async function problem(response: Response): Promise<string> {
  try {
    const body = (await response.json()) as { error?: unknown }
    if (typeof body.error === 'string') return body.error
  } catch {
    // A body that is not hubd's problem JSON leaves the status as the only fact.
  }
  return `The media server answered ${response.status}`
}
