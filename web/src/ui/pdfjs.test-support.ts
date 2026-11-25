import { vi } from 'vitest'

/**
 * A stand-in for `pdfjs-dist` in jsdom, which has no canvas or workers, for
 * pane tests: `vi.mock('pdfjs-dist', () => import('../ui/pdfjs.test-support.ts'))`.
 * A test answers `getDocument` with `openWith`.
 */
export class PDFDataRangeTransport {
  length: number
  constructor(length: number) {
    this.length = length
  }
  onDataRange() {}
  requestDataRange(_begin: number, _end: number) {}
  abort() {}
}

export class TextLayer {
  render() {
    return Promise.resolve()
  }
  cancel() {}
}

export const GlobalWorkerOptions = { workerSrc: '' }

export const getDocument = vi.fn()

function page() {
  return {
    getViewport: ({ scale }: { scale: number }) => ({
      width: 600 * scale,
      height: 800 * scale,
      scale,
    }),
    render: () => ({ promise: Promise.resolve(), cancel: () => undefined }),
    streamTextContent: () => ({}),
    cleanup: () => undefined,
  }
}

/** The next `getDocument` opens a document of `numPages` pages, or fails with `failure`. */
export function openWith(result: { numPages: number } | { failure: Error }) {
  const promise =
    'failure' in result
      ? Promise.reject(result.failure)
      : Promise.resolve({ numPages: result.numPages, getPage: async () => page() })
  // The component handles the rejection; this keeps an unread one from being reported.
  promise.catch(() => undefined)
  getDocument.mockImplementationOnce(() => ({ promise, destroy: async () => undefined }))
}

/** The observers the pages use, inert: jsdom has neither. */
export function stubObservers() {
  const inert = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal('IntersectionObserver', inert)
  vi.stubGlobal('ResizeObserver', inert)
  // Base UI's scroll area asks for animations once a ResizeObserver exists; jsdom has none.
  Element.prototype.getAnimations = () => []
}
