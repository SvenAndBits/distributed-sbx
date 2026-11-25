import path from 'node:path'

/**
 * Whether `raw` is one of the app's own origins: `app://<host>` for a host in
 * `hosts`, the profiles the store knows and the bootstrap origin. Any other
 * `app://` host is refused, so a page cannot open an origin no profile owns.
 */
export function isAppUrl(raw: string, hosts: ReadonlySet<string>): boolean {
  // Electron's main frame has no URL before its first navigation completes.
  if (!URL.canParse(raw)) return false
  const url = new URL(raw)
  return url.protocol === 'app:' && hosts.has(url.host)
}

/** The profile host of a hub sender, refusing anything that is not a known app origin. */
export function assertAppSender(raw: string, hosts: ReadonlySet<string>): string {
  if (!isAppUrl(raw, hosts)) throw new Error('the desktop request did not come from the app')
  return new URL(raw).host
}

export function externalUrl(raw: string): string {
  const url = new URL(raw)
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    throw new Error('only http and https links may leave the desktop app')
  }
  return url.href
}

export function assetPath(root: string, raw: string, hosts: ReadonlySet<string>): string {
  const url = new URL(raw)
  if (!isAppUrl(url.href, hosts)) throw new Error('the desktop app has no such origin')

  const pathname = url.pathname === '' || url.pathname === '/' ? '/index.html' : url.pathname
  const relative = decodeURIComponent(pathname).slice(1)
  const resolvedRoot = path.resolve(root)
  const resolved = path.resolve(resolvedRoot, relative)
  if (resolved !== resolvedRoot && !resolved.startsWith(`${resolvedRoot}${path.sep}`)) {
    throw new Error('the desktop app has no such asset')
  }
  return resolved
}
