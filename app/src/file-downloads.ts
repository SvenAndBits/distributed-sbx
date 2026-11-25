import { mkdtemp, open, rename, rm } from 'node:fs/promises'
import { dirname, join } from 'node:path'

const replyLimit = 64 * 1024

// A hub media link: hubd's 32-byte bearer token in hex. The token carries the
// whole request, so the URL takes no query.
const mediaLinkPath = /^\/media\/[0-9a-f]{64}$/

export function fileDownloadURL(raw: string): string {
  const url = new URL(raw)
  // Defend the renderer boundary: a download cannot reach arbitrary API
  // verbs, follow redirects, or turn a local file URL into a network request.
  if (
    !['http:', 'https:'].includes(url.protocol) ||
    url.username ||
    url.password ||
    url.hash ||
    !mediaLinkPath.test(url.pathname) ||
    url.search !== ''
  )
    throw new Error('invalid file download URL')
  return url.href
}

export async function downloadReply(response: Response): Promise<string> {
  if (!response.body) throw new Error('download response has no body')
  const reader = response.body.getReader()
  const parts: Uint8Array[] = []
  let size = 0
  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      size += value.byteLength
      if (size > replyLimit) throw new Error('download response exceeds its limit')
      parts.push(value)
    }
    return new TextDecoder().decode(Buffer.concat(parts))
  } finally {
    await reader.cancel()
    reader.releaseLock()
  }
}

// A failed download never replaces an existing operator file. Bytes flow from
// the HTTP body to a private sibling file, never through renderer IPC.
export async function saveDownloadResponse(response: Response, destination: string): Promise<void> {
  if (!response.ok) throw new Error(await downloadReply(response))
  if (!response.body) throw new Error('file download has no body')
  const staging = await mkdtemp(join(dirname(destination), '.distributed-download-'))
  const reader = response.body.getReader()
  try {
    const temporary = join(staging, 'payload')
    const output = await open(temporary, 'wx', 0o600)
    try {
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        await output.writeFile(value)
      }
      await output.sync()
    } finally {
      await output.close()
    }
    await rename(temporary, destination)
  } finally {
    try {
      await reader.cancel()
    } finally {
      reader.releaseLock()
      await rm(staging, { recursive: true })
    }
  }
}
