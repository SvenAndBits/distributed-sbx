/**
 * Saving a file the hub is holding, with the operator's own credential.
 *
 * Browser downloads use the same-site operator cookie and stream to the
 * browser's download manager. Desktop downloads go through the main process's
 * private jar, which the renderer cannot read.
 */
export async function downloadThrough(url: string, filename?: string): Promise<void> {
  if (globalThis.distributedDesktop) {
    await globalThis.distributedDesktop.download(url, filename)

    return
  }
  const link = document.createElement('a')
  link.href = url
  link.download = ''
  document.body.append(link)
  link.click()
  link.remove()
}

/**
 * Saves bytes the page already holds as a file, through an anchor on an object
 * URL: content that came through a request with the credential, which a bare
 * href could not carry.
 */
export function saveBlob(blob: Blob, name: string): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  anchor.click()
  // Off the click rather than synchronous: Firefox starts the download after
  // this handler returns, and a URL revoked before that is a download of
  // nothing.
  setTimeout(() => URL.revokeObjectURL(url), 0)
}
