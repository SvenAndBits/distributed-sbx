/**
 * The service worker, which is what makes this a installable app rather than a
 * page that happens to have a manifest.
 *
 * It caches at runtime rather than precaching a list built at build time. That
 * costs a first visit online — which every visit needs anyway, since the hub is
 * elsewhere — and buys a worker with no generated manifest to keep in step and
 * no build plugin to own. What it protects is the app shell: the operator opens
 * the hub on a train, the bundle is already here, and the only thing waiting on
 * the network is the hub itself.
 *
 * Nothing the hub answers is ever cached. Its responses are about machines that
 * are changing while you look at them, and a stale one would be a lie about
 * which agent is waiting for you.
 */

/** Bumped when this file changes, which is what evicts the last one's cache. */
const CACHE = 'distributed-shell-v5'
const GOOGLE_CALLBACK_CAPABILITY = 'distributed-google-callback-no-store-v1'

function isGoogleCallback(url) {
  return url.searchParams.get('distributed_oauth') === 'google'
}

self.addEventListener('install', (event) => {
  // The new worker takes over as soon as it is ready. There is no long-lived
  // state in a tab that an update would corrupt, and a hub running last week's
  // bundle against this week's daemon is the failure worth avoiding.
  event.waitUntil(self.skipWaiting())
})

self.addEventListener('activate', (event) => {
  event.waitUntil(
    (async () => {
      // A previous worker may have enabled preload, which would fetch a callback
      // outside our no-store handler before its fetch event even arrives.
      await self.registration.navigationPreload.disable()
      for (const name of await caches.keys()) {
        if (name !== CACHE) await caches.delete(name)
        else {
          const cache = await caches.open(name)
          for (const request of await cache.keys()) {
            // Callback URLs may contain authorization codes from an older worker.
            if (isGoogleCallback(new URL(request.url))) await cache.delete(request)
          }
        }
      }
      await self.clients.claim()
    })(),
  )
})

self.addEventListener('message', (event) => {
  // Only attest after activation has disabled preload and installed this handler.
  if (event.data === GOOGLE_CALLBACK_CAPABILITY)
    event.ports[0]?.postMessage(GOOGLE_CALLBACK_CAPABILITY)
})

self.addEventListener('fetch', (event) => {
  const request = event.request
  if (request.method !== 'GET') return

  const url = new URL(request.url)
  // Only this app's own files. Anything else is the hub, or somewhere else
  // entirely, and neither is this worker's business.
  if (url.origin !== self.location.origin) return
  // The network owns OAuth callbacks, including their code and state. Never
  // look them up or store them, even before the page strips its query string.
  if (isGoogleCallback(url)) {
    event.respondWith(
      (async () => {
        const response = await fetch(request, { cache: 'no-store' })
        const headers = new Headers(response.headers)
        // The returned navigation response must also be uncacheable, even when
        // the static host marks its HTML public and gives it a long lifetime.
        headers.set('Cache-Control', 'no-store')
        return new Response(response.body, {
          status: response.status,
          statusText: response.statusText,
          headers,
        })
      })(),
    )
    return
  }

  // A navigation is answered from the cache when the network will not answer,
  // which is the whole point: the app opens.
  event.respondWith(
    (async () => {
      const cached = await caches.match(request)

      const live = fetch(request)
        .then(async (response) => {
          if (response.ok) {
            const cache = await caches.open(CACHE)
            await cache.put(request, response.clone())
          }

          return response
        })
        .catch((error) => {
          if (cached) return cached
          throw error
        })

      // What is already here, immediately, with the fresh copy stored for next
      // time. A hashed asset never changes under its name, and index.html
      // changing one load late is a reload, not a fault.
      return cached ?? live
    })(),
  )
})
