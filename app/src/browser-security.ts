import type { DesktopBrowserCreate, DesktopBrowserView } from './browser-types.js'

const bootstrapPath = '/__distributed/bootstrap'

export const localhostNavigationError = 'Localhost redirects are not supported'

export function browserError(
  status: number | undefined,
  publicPage: boolean,
  refusal: string | undefined,
): string {
  // Public sites cannot claim to be relay refusals through their own response headers.
  if (!publicPage && refusal) {
    const message = refusal.endsWith('.') ? refusal : `${refusal}.`
    return status === 401 ? `${message} Reopen the tab for a fresh relay link.` : refusal
  }
  return status === undefined
    ? 'The page could not load. Reload the tab to try again.'
    : `The server returned HTTP ${status}.`
}

export function browserPublicURL(raw: string): URL {
  let url: URL
  try {
    url = new URL(raw)
    // Defend the public-page boundary against privileged schemes and embedded credentials.
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
      throw new Error('invalid public URL')
    }
  } catch {
    throw new Error('the browser tab needs an absolute HTTP(S) URL without credentials')
  }
  const host = url.hostname.toLowerCase().replace(/\.$/, '')
  // Defend the operator's local namespace, matching the web relay parser's normalized hosts.
  if (
    host === 'localhost' ||
    host.endsWith('.localhost') ||
    host === '[::1]' ||
    /^\[::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}\]$/.test(host) ||
    /^127\.\d+\.\d+\.\d+$/.test(host)
  ) {
    throw new Error(localhostNavigationError)
  }
  return url
}

export function browserPublicNavigation(raw: string): boolean {
  try {
    browserPublicURL(raw)
    return true
  } catch {
    return false
  }
}

export function browserDestination(input: DesktopBrowserCreate) {
  // Defend the IPC caller's explicit mode; unknown modes cannot acquire relay authority.
  if (input?.kind === undefined || input?.kind === 'relay') return browserBootstrap(input)
  if (input.kind !== 'public') throw new Error('the browser tab mode is invalid')
  browserID(input.id)
  if (typeof input.title !== 'string' || input.title.length > 1024) {
    throw new Error('the public browser tab metadata is invalid')
  }
  const url = browserPublicURL(input.url)
  return { url, target: url.href, ticket: '' }
}

export function browserID(id: unknown): asserts id is string {
  // Defend the IPC boundary, including map keys and state event size.
  if (typeof id !== 'string' || id.length === 0 || id.length > 256) {
    throw new Error('the browser tab needs a valid id')
  }
}

/** Website children use direct destinations, never single-use bootstrap links. */
export function browserChildDestination(
  raw: string,
  origin: string,
  publicPage: boolean,
  ticket = '',
): URL {
  const allowed = publicPage ? browserPublicNavigation(raw) : browserNavigation(raw, origin)
  // Defend inherited origin authority and prevent a website from replaying a relay ticket.
  if (
    !allowed ||
    new URL(raw).pathname === bootstrapPath ||
    (ticket && (raw.includes(ticket) || raw.includes(encodeURIComponent(ticket))))
  ) {
    throw new Error('the browser child destination is invalid')
  }
  return new URL(raw)
}

export function browserBootstrap(input: DesktopBrowserCreate): {
  url: URL
  target: string
  ticket: string
} {
  // URL constructor errors include their input; never return a bootstrap secret in an IPC error.
  try {
    browserID(input.id)
    const url = new URL(input.url)
    const ticket = url.searchParams.get('t')
    const to = url.searchParams.get('to')
    if (
      typeof input.title !== 'string' ||
      input.title.length > 1024 ||
      !['http:', 'https:'].includes(url.protocol) ||
      url.username ||
      url.password ||
      url.hash ||
      url.pathname !== bootstrapPath ||
      !ticket ||
      !/^[a-zA-Z0-9_-]+$/.test(ticket) ||
      input.id.includes(ticket) ||
      !to ||
      url.searchParams.getAll('t').length !== 1 ||
      url.searchParams.getAll('to').length !== 1 ||
      [...url.searchParams.keys()].some((key) => key !== 't' && key !== 'to')
    ) {
      throw new Error('invalid bootstrap')
    }
    const decoded = decodeURIComponent(to)
    const target = new URL(to, url.origin)
    if (
      !to.startsWith('/') ||
      decoded.startsWith('//') ||
      decoded.includes('\\') ||
      [...decoded].some(
        (character) => character.charCodeAt(0) < 32 || character.charCodeAt(0) === 127,
      ) ||
      target.origin !== url.origin ||
      target.pathname === bootstrapPath
    ) {
      throw new Error('invalid target')
    }
    return { url, target: target.href, ticket }
  } catch {
    throw new Error(
      'the browser tab needs an HTTP(S) relay bootstrap URL with a ticket and safe target',
    )
  }
}

export function browserNavigation(raw: string, origin: string): boolean {
  try {
    const url = new URL(raw)
    // Defend the tab origin even for privileged protocols and credential-bearing URLs.
    return (
      ['http:', 'https:'].includes(url.protocol) &&
      url.origin === origin &&
      !url.username &&
      !url.password
    )
  } catch {
    return false
  }
}

export function browserRedact(text: string, ticket: string): string {
  // Public pages carry no bootstrap secret to redact.
  if (!ticket) return text
  return text.split(ticket).join('[redacted]').split(encodeURIComponent(ticket)).join('[redacted]')
}

export function browserAddress(raw: string, target: string, ticket: string): string {
  try {
    const url = new URL(raw)
    // Bootstrap URLs are never display addresses, including an unsuccessful bootstrap load.
    if (ticket && url.pathname === bootstrapPath) return browserRedact(target, ticket)
    url.username = ''
    url.password = ''
    return browserRedact(url.href, ticket)
  } catch {
    return browserRedact(target, ticket)
  }
}

export function browserBounds(
  bounds: DesktopBrowserView['bounds'],
  width: number,
  height: number,
  zoom = 1,
): DesktopBrowserView['bounds'] {
  // Defend native view geometry from malformed IPC and never cover pixels outside the supplied rect.
  if (
    !bounds ||
    ![bounds.x, bounds.y, bounds.width, bounds.height].every(Number.isFinite) ||
    bounds.width < 0 ||
    bounds.height < 0
  ) {
    throw new Error('the browser tab rectangle is invalid')
  }
  const x = Math.ceil(Math.max(0, Math.min(width, bounds.x * zoom)))
  const y = Math.ceil(Math.max(0, Math.min(height, bounds.y * zoom)))
  const right = Math.floor(Math.max(x, Math.min(width, (bounds.x + bounds.width) * zoom)))
  const bottom = Math.floor(Math.max(y, Math.min(height, (bounds.y + bounds.height) * zoom)))
  return { x, y, width: right - x, height: bottom - y }
}
