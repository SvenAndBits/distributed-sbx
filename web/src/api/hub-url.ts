/**
 * Which hub this app is talking to.
 *
 * The app is served separately from the daemon, so the address cannot be
 * where the page came from. It is what the operator typed, kept in this
 * browser; until they have typed one the app asks, which is the whole of the
 * first screen.
 */

const HUB_KEY = 'distributed.hub'

/** Where the hub is, or nothing if nobody has said yet. */
export function hubUrl(): string {
  return stored() ?? ''
}

/**
 * Points the app at a hub, and returns the address as it will actually be used.
 *
 * Throws if that is not an address a browser could call, because the alternative
 * is an app that saves nonsense and then fails on every request with an error
 * about the request rather than about the address.
 */
export function setHubUrl(raw: string): string {
  const url = normalise(raw)
  try {
    localStorage.setItem(HUB_KEY, url)
  } catch {
    // A browser with storage switched off still gets to use the app; it just
    // has to be told where the hub is again next time.
  }

  return url
}

/** Forgets the operator's answer. */
export function forgetHubUrl(): void {
  try {
    localStorage.removeItem(HUB_KEY)
  } catch {
    // Nothing was stored, so nothing needs removing.
  }
}

/**
 * Turns what the operator typed into a base URL, or says why it is not one.
 *
 * A bare host is taken as https, which is what pasting an address out of a
 * browser's address bar tends to produce. A trailing slash is dropped so that
 * every path built on it has exactly one.
 */
export function normalise(raw: string): string {
  const text = raw.trim()
  if (text === '') throw new Error('Enter a hub address')

  const withScheme = /^[a-z][a-z0-9+.-]*:\/\//i.test(text) ? text : `https://${text}`

  let url: URL
  try {
    url = new URL(withScheme)
  } catch {
    throw new Error(`${raw} is not an address`)
  }

  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    throw new Error('Hub address must use HTTP or HTTPS')
  }
  if (url.hostname === '') throw new Error(`Hub address has no hostname: ${raw}`)

  // Only the part every request is built on: a query or a fragment on a base
  // URL is something the operator copied by accident.
  return (url.origin + url.pathname).replace(/\/+$/, '')
}

function stored(): string | undefined {
  try {
    return localStorage.getItem(HUB_KEY) ?? undefined
  } catch {
    return undefined
  }
}
