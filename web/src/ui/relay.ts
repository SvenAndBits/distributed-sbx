import type { HubClient } from '../api/client.ts'
import { inDesktopShell, openThroughShell } from '../api/desktop.ts'
import type { RelayLeaseRequest } from '../api/types.ts'

export function loopbackTarget(href: string): (RelayLeaseRequest & { path: string }) | undefined {
  const url = new URL(href)
  const host = url.hostname.toLowerCase().replace(/\.$/, '')
  // The caller's local namespace includes IPv4-mapped loopback and .localhost names.
  if (
    host !== 'localhost' &&
    !host.endsWith('.localhost') &&
    host !== '[::1]' &&
    !/^\[::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}\]$/.test(host) &&
    !/^127\.\d+\.\d+\.\d+$/.test(host)
  )
    return undefined
  // Terminal output is an untrusted caller: credentials must not enter bootstrap URLs.
  if (url.username || url.password) throw new Error('Relay links cannot contain credentials')
  if (url.protocol !== 'http:' && url.protocol !== 'https:') {
    throw new Error('Relay links require http or https')
  }
  return {
    port: Number(url.port || (url.protocol === 'https:' ? 443 : 80)),
    scheme: url.protocol === 'https:' ? 'https' : 'http',
    path: url.pathname + url.search + url.hash,
  }
}

/** Called in the gesture, before the API await, so popup blocking stays observable. */
export async function openRelay(
  api: Pick<HubClient, 'openRelayLease'>,
  topicId: string,
  request: RelayLeaseRequest,
  path = '/',
): Promise<void> {
  await openOrigin('Opening topic port', async () => {
    const result = await api.openRelayLease(topicId, request)
    const bootstrap = new URL(result.bootstrapUrl)
    // A lease is an origin onto a whole listener, so the caller says which
    // address behind it the tab is for.
    bootstrap.searchParams.set('to', path)

    return bootstrap.href
  })
}

/**
 * Reserves the tab inside the click, asks the hub where to go, and sends the
 * reserved tab to the bootstrap that came back.
 */
async function openOrigin(saying: string, open: () => Promise<string>): Promise<void> {
  const desktop = inDesktopShell()
  const tab = desktop ? undefined : window.open('about:blank', '_blank')
  // The browser caller can refuse a popup; never mint a ticket with nowhere to send it.
  if (tab === null) throw new Error('The browser blocked the new tab')
  if (tab) {
    tab.opener = null
    tab.document.title = saying
    tab.document.body.textContent = `${saying} through relay...`
  }
  try {
    const bootstrap = await open()
    if (desktop) await openThroughShell(bootstrap)
    else if (tab) {
      // The operator can close the reserved tab while the hub is answering.
      if (tab.closed) throw new Error('The new tab was closed before the page opened')
      tab.location.replace(bootstrap)
    }
  } catch (error) {
    tab?.close()
    throw error
  }
}
