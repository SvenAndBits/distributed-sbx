import type { Cookie, CookiesSetDetails } from 'electron'
import { parse as parseSetCookie } from 'set-cookie-parser'

/**
 * The shell's cookie jar, keyed by profile rather than by hub hostname.
 * hubd's session cookie is host-only and Electron's jar ignores the port, so
 * two hubs on one hostname would overwrite each other's login. Every cookie a
 * hub sets is stored under its profile's synthetic URL instead, and every
 * shell request to that profile's hub carries the cookies stored under it. The
 * synthetic URL never leaves the machine: the `.invalid` top-level domain
 * cannot resolve, and nothing but the shell's own header ever reads it.
 */

export function profileJarDomain(host: string): string {
  return `${host}.profile.invalid`
}

export function profileJarUrl(host: string): string {
  return `https://${profileJarDomain(host)}/`
}

/**
 * Whether a request to `url` is a request to the profile's hub, whose origin
 * is `hub` (undefined for a page with no profile). A profile's cookies go to
 * its own hub and nowhere else, whatever URL the renderer names.
 */
export function isProfileHub(url: URL, hub: string | undefined): boolean {
  return hub !== undefined && url.origin === hub
}

/**
 * The Cookie header for a request to `url`, from the cookies stored under its
 * profile; none for a request to any origin but the profile's hub.
 */
export function cookieHeader(
  cookies: readonly Cookie[],
  url: URL,
  hub: string | undefined,
  now: number = Date.now(),
): string | undefined {
  if (!isProfileHub(url, hub)) return undefined
  const sent = cookies.filter((cookie) => cookieMatches(cookie, url, now))
  if (sent.length === 0) return undefined
  return sent.map((cookie) => `${cookie.name}=${cookie.value}`).join('; ')
}

function cookieMatches(cookie: Cookie, url: URL, now: number): boolean {
  // The domain is the profile's and the scheme of the synthetic URL is https,
  // so only the path and the lifetime are left to decide.
  if (cookie.expirationDate !== undefined && cookie.expirationDate * 1000 <= now) return false
  const cookiePath = cookie.path ?? '/'
  return (
    url.pathname === cookiePath ||
    (url.pathname.startsWith(cookiePath) &&
      (cookiePath.endsWith('/') || url.pathname.charAt(cookiePath.length) === '/'))
  )
}

/**
 * The jar entries for a response's Set-Cookie headers: stored under the
 * profile's synthetic URL with no domain, so they are host-only there, and
 * with the path the real request URL would have given them. A response from
 * any origin but the profile's hub stores nothing, so a third party cannot
 * plant a cookie that the shell would later send to the hub.
 */
export function storedCookies(
  setCookies: string[],
  url: URL,
  hub: string | undefined,
  host: string,
  now: number = Date.now(),
): CookiesSetDetails[] {
  if (!isProfileHub(url, hub)) return []
  return parseSetCookie(setCookies).map((cookie) => {
    const sameSitePolicy = sameSite(cookie.sameSite)
    return {
      url: profileJarUrl(host),
      name: cookie.name,
      value: cookie.value,
      path: cookie.path?.startsWith('/') ? cookie.path : defaultPath(url),
      ...(cookie.secure === undefined ? {} : { secure: cookie.secure }),
      ...(cookie.httpOnly === undefined ? {} : { httpOnly: cookie.httpOnly }),
      ...(sameSitePolicy === undefined ? {} : { sameSite: sameSitePolicy }),
      ...(cookie.maxAge === undefined
        ? cookie.expires === undefined
          ? {}
          : { expirationDate: cookie.expires.getTime() / 1000 }
        : { expirationDate: now / 1000 + cookie.maxAge }),
    }
  })
}

/** RFC 6265 §5.1.4: the directory of the request path. */
function defaultPath(url: URL): string {
  const last = url.pathname.lastIndexOf('/')
  return last <= 0 ? '/' : url.pathname.slice(0, last)
}

function sameSite(value: string | undefined): 'no_restriction' | 'lax' | 'strict' | undefined {
  switch (value?.toLowerCase()) {
    case undefined:
      return undefined
    case 'none':
      return 'no_restriction'
    case 'lax':
      return 'lax'
    case 'strict':
      return 'strict'
    default:
      throw new Error(`the hub set an unsupported SameSite value: ${value}`)
  }
}

/**
 * An install from before profiles stored the hub's cookies under the hub's
 * hostname, over http or https. Adoption copies each one to the adopted
 * profile's synthetic URL and removes the original. The jar's domain query
 * also answers subdomains, which were never sent to the hub and stay where
 * they are. `remove` takes a URL the original would be sent to, and https
 * reaches secure and plain cookies alike.
 */
export function adoptedCookies(
  cookies: readonly Cookie[],
  hubUrl: URL,
  host: string,
): { set: CookiesSetDetails; remove: { url: string; name: string } }[] {
  return cookies
    .filter((cookie) => cookie.domain?.replace(/^\./, '') === hubUrl.hostname)
    .map((cookie) => {
      const path = cookie.path ?? '/'
      return {
        set: {
          url: profileJarUrl(host),
          name: cookie.name,
          value: cookie.value,
          path,
          ...(cookie.secure === undefined ? {} : { secure: cookie.secure }),
          ...(cookie.httpOnly === undefined ? {} : { httpOnly: cookie.httpOnly }),
          ...(cookie.sameSite === 'unspecified' ? {} : { sameSite: cookie.sameSite }),
          ...(cookie.expirationDate === undefined ? {} : { expirationDate: cookie.expirationDate }),
        },
        remove: { url: `https://${hubUrl.hostname}${path}`, name: cookie.name },
      }
    })
}
