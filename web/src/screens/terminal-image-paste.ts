import type { HubClient } from '../api/client.ts'
import type { BrowsedTopic } from '../api/types.ts'

/** The shell terminal an image is pasted into: its node, its id and its topic. */
export interface ImagePasteTarget {
  nodeId: string
  terminalId: string
  topic: BrowsedTopic
}

const imageFormats = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp'])

/** Called only by an operator paste, never by a terminal clipboard-read sequence. */
async function imageClipboard(): Promise<Blob[]> {
  if (globalThis.distributedDesktop) {
    const bytes = await globalThis.distributedDesktop.readClipboardImage()
    return bytes ? [new Blob([bytes], { type: 'image/png' })] : []
  }
  // Chromium's textarea paste event omits images, so read them during the paste gesture.
  if (!navigator.clipboard) throw new Error('Image paste requires a secure browser connection')
  const images: Blob[] = []
  for (const item of await navigator.clipboard.read()) {
    const type = item.types.find((type) => type.startsWith('image/'))
    if (type) images.push(await item.getType(type))
  }
  return images
}

/** Capture image pastes before xterm consumes their empty text/plain representation. */
export function terminalImagePastes(
  host: HTMLElement,
  api: HubClient,
  options: {
    target(): ImagePasteTarget | undefined
    socket(): object | undefined
    paste(text: string): void
    report(message: string | undefined): void
  },
): { dispose(): void; settled(): Promise<void> } {
  let disposed = false
  let pending = Promise.resolve()
  const onPaste = (event: ClipboardEvent) => {
    const items = [...(event.clipboardData?.items ?? [])]
    const images = items
      .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
      .map((item) => item.getAsFile())
      .filter((file): file is File => file !== null)
    // Text and other copied files retain the terminal's normal paste behavior.
    if (images.length === 0 && items.length > 0) return
    event.preventDefault()
    event.stopImmediatePropagation()
    const target = options.target()
    const socket = options.socket()
    // Read during this gesture, before another queued upload or clipboard change.
    // Retain a read failure until its turn so it cannot reject unattended in the queue.
    const captured =
      images.length > 0
        ? Promise.resolve({ images })
        : imageClipboard().then(
            (images) => ({ images }),
            (error: unknown) => ({ error }),
          )
    const current = () => {
      const now = options.target()
      // A queued gesture belongs to the terminal it was made in.
      return (
        !disposed &&
        now?.nodeId === target?.nodeId &&
        now?.terminalId === target?.terminalId &&
        now?.topic.id === target?.topic.id
      )
    }
    const sameSocket = () => {
      const live = options.socket()
      // keepAttached may have reconnected while the clipboard read or upload was pending.
      if (live && live !== socket) return false
      if (!live) throw new Error('The terminal is not connected')
      return true
    }
    pending = pending.then(async () => {
      if (!current()) return
      try {
        // Only a connected shell terminal receives a clipboard path.
        if (!target) throw new Error('Image paste requires a shell terminal')
        if (!socket) throw new Error('The terminal is not connected')
        if (!sameSocket()) return
        options.report(undefined)
        const contents = await captured
        if (!current()) return
        if ('error' in contents) throw contents.error
        for (const image of contents.images) {
          if (!sameSocket()) return
          // Only image formats supported by the agent harnesses are uploaded.
          if (!imageFormats.has(image.type))
            throw new Error(`Image paste does not support ${image.type}`)
          const path = await api.writeClipboardImage(target.nodeId, target.topic, image)
          if (!current() || !sameSocket()) return
          options.paste(`${JSON.stringify(path)} `)
        }
      } catch (error) {
        // Do not report an old upload failure on a replacement socket.
        if (current() && (!options.socket() || options.socket() === socket))
          options.report(
            `Could not paste image: ${error instanceof Error ? error.message : String(error)}`,
          )
      }
    })
  }
  host.addEventListener('paste', onPaste, true)
  return {
    settled: () => pending,
    dispose: () => {
      disposed = true
      host.removeEventListener('paste', onPaste, true)
    },
  }
}
