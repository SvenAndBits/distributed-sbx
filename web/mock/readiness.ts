const readyDocuments = new WeakMap<HTMLIFrameElement, { document: Document; token: string }>()

/** A WindowProxy survives navigation; its current Document and readiness token do not. */
export function currentPreviewDocument(frame: HTMLIFrameElement, token: unknown): Document | null {
  const document = frame.contentDocument
  // Ignore queued messages from a replaced document, including same-origin error/loading pages.
  if (
    typeof token !== 'string' ||
    !token ||
    document?.documentElement?.dataset.mockReadyToken !== token
  )
    return null
  return document
}

export function markPreviewReady(frame: HTMLIFrameElement, document: Document, token: string) {
  readyDocuments.set(frame, { document, token })
}

export function clearPreviewReady(frame: HTMLIFrameElement) {
  readyDocuments.delete(frame)
}

export function previewReady(frame: HTMLIFrameElement): boolean {
  const ready = readyDocuments.get(frame)
  return !!ready && ready.document === currentPreviewDocument(frame, ready.token)
}
