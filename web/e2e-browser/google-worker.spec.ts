import { execFileSync } from 'node:child_process'
import { readFile } from 'node:fs/promises'
import { createServer, type IncomingHttpHeaders, type ServerResponse } from 'node:http'
import type { AddressInfo } from 'node:net'
import { expect, browserTest as test } from './test.ts'

// Loopback HTTP is a trustworthy worker origin without the browser suite's
// self-signed HTTPS certificate. Serve the actual worker, not a worker mock.
test.use({
  serviceWorkers: 'allow',
  ignoreHTTPSErrors: false,
  // Playwright's network snapshotter re-fetches an uncaptured worker response
  // through Network.loadNetworkResource with caching enabled. That observer
  // would itself fetch and cache the OAuth URL this test proves we never cache.
  trace: { mode: 'retain-on-failure', snapshots: false },
})

test('the worker purges old Google callbacks and never caches a new code', async ({
  page,
  context,
}) => {
  const worker = await readFile(new URL('../public/sw.js', import.meta.url), 'utf8')
  const callbacks: { url: string; headers: IncomingHttpHeaders }[] = []
  const server = createServer((request, response) => {
    if (request.url === '/sw.js') {
      response.setHeader('Content-Type', 'application/javascript')
      response.end(worker)
    } else {
      if (new URL(request.url ?? '/', 'http://localhost').searchParams.has('distributed_oauth'))
        callbacks.push({ url: request.url ?? '/', headers: request.headers })
      response.setHeader('Content-Type', 'text/html')
      // A static host may cache every page. The worker must override that for
      // callbacks rather than relying on a deployment's response headers.
      response.setHeader('Cache-Control', 'public, max-age=3600')
      response.end(
        '<!doctype html><link rel="icon" href="data:,"><title>Worker callback probe</title>',
      )
    }
  })
  await new Promise<void>((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', resolve)
  })
  const origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`
  try {
    await page.goto(origin)
    await page.evaluate(async () => {
      for (const name of [
        'distributed-shell-v1',
        'distributed-shell-v2',
        'distributed-shell-v3',
        'distributed-shell-v5',
      ]) {
        const cache = await caches.open(name)
        await cache.put(
          '/?distributed_oauth=google&state=old-state&code=old-code',
          new Response('old code'),
        )
      }
      await navigator.serviceWorker.register('/sw.js')
      await navigator.serviceWorker.ready
      if (!navigator.serviceWorker.controller) {
        await new Promise<void>((resolve) =>
          navigator.serviceWorker.addEventListener('controllerchange', () => resolve(), {
            once: true,
          }),
        )
      }
    })
    const keys = () =>
      page.evaluate(async () => {
        const entries = await Promise.all(
          (await caches.keys()).map(async (name) =>
            (await (await caches.open(name)).keys()).map((request) => request.url),
          ),
        )
        return entries.flat()
      })
    expect(await page.evaluate(() => caches.keys())).toEqual(['distributed-shell-v5'])
    expect(await keys()).toEqual([])
    expect(
      await page.evaluate(async () =>
        (await navigator.serviceWorker.ready).navigationPreload.getState(),
      ),
    ).toMatchObject({ enabled: false })
    // A positive control: ordinary app files still enter CacheStorage.
    await page.evaluate(() => fetch('/asset.js').then((response) => response.text()))
    expect(await keys()).toEqual([`${origin}/asset.js`])
    const callback = `${origin}/?distributed_oauth=google&state=new-state&code=new-code`
    const returned = await page.goto(callback)
    expect(returned?.headers()['cache-control']).toBe('no-store')
    await page.reload()
    expect(callbacks).toHaveLength(2)
    expect(page.url()).toBe(callback)
    expect(await keys()).toEqual([`${origin}/asset.js`])

    // Probe the HTTP cache directly, with the worker bypassed so neither its
    // no-store path nor CacheStorage can hide a cached authorization URL.
    const cdp = await context.newCDPSession(page)
    await cdp.send('Network.enable')
    await cdp.send('Network.setBypassServiceWorker', { bypass: true })
    await page.evaluate(() => fetch('/http-cache-probe').then((response) => response.text()))
    expect(await keys()).toEqual([`${origin}/asset.js`])
    const httpCache = await page.evaluate(async (callback) => {
      const cached = (url: string) =>
        fetch(url, { mode: 'same-origin', cache: 'only-if-cached' }).then(
          (response) => ({ status: response.status }),
          (error: Error) => ({ error: error.name }),
        )
      return { control: await cached('/http-cache-probe'), callback: await cached(callback) }
    }, callback)
    expect(callbacks).toHaveLength(2)
    expect(httpCache).toEqual({ control: { status: 200 }, callback: { error: 'TypeError' } })
    await cdp.detach()
  } finally {
    await page.close()
    await new Promise<void>((resolve, reject) =>
      server.close((error) => (error ? reject(error) : resolve())),
    )
  }
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

// A real prior worker with no callback capability and preload enabled. It must
// never be accepted merely because navigator.serviceWorker.ready resolves.
const oldWorker = `
  self.addEventListener('install', e => e.waitUntil(self.skipWaiting()));
  self.addEventListener('activate', e => e.waitUntil((async () => {
    await self.registration.navigationPreload.enable();
    await self.clients.claim();
  })()));
  self.addEventListener('fetch', e => e.respondWith(fetch(e.request)));
`

async function loginProbe() {
  const worker = await readFile(new URL('../public/sw.js', import.meta.url), 'utf8')
  // Compile the actual flow and HTTP client with the repo's pinned bundler.
  const probe = execFileSync('esbuild', ['--bundle', '--format=esm', '--platform=browser'], {
    cwd: new URL('../', import.meta.url),
    input: `
      import { createClient } from './src/api/client.ts';
      import { connectGoogle, browserGoogleRedirectURI, returnGoogleAuthorization } from './src/api/google.ts';
      if (!returnGoogleAuthorization()) {
        let controller;
        document.querySelector('#cancel').onclick = () => controller.abort();
        document.querySelector('#connect').onclick = () => {
          controller = new AbortController();
          document.querySelector('#result').textContent = 'pending';
          connectGoogle(createClient(location.origin), browserGoogleRedirectURI(location.href), controller.signal)
            .then(() => document.querySelector('#result').textContent = 'connected',
              error => document.querySelector('#result').textContent = error.message);
        };
      }
    `,
  })
  let mode: 'held' | 'current' | 'old' | 'failed' = 'held'
  const workerRequested = deferred<ServerResponse>()
  const authorize = deferred<() => void>()
  const authorizations: string[] = []
  const callbacks: string[] = []
  const server = createServer((request, response) => {
    if (request.url === '/sw.js') {
      response.setHeader('Content-Type', 'application/javascript')
      response.setHeader('Cache-Control', 'no-store')
      if (mode === 'held') workerRequested.resolve(response)
      else if (mode === 'failed') response.writeHead(503).end('worker unavailable')
      else response.end(mode === 'old' ? oldWorker : worker)
    } else if (request.url === '/probe.js') {
      response.setHeader('Content-Type', 'application/javascript')
      response.end(probe)
    } else if (request.url === '/api/google/authorize') {
      authorizations.push(request.url)
      const chunks: Buffer[] = []
      request.on('data', (chunk: Buffer) => chunks.push(chunk))
      request.on('end', () => {
        const { redirectUri } = JSON.parse(Buffer.concat(chunks).toString()) as {
          redirectUri: string
        }
        const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
        url.search = new URLSearchParams({
          response_type: 'code',
          state: 'browser-state',
          redirect_uri: redirectUri,
          code_challenge_method: 'S256',
          code_challenge: 'challenge',
        }).toString()
        authorize.resolve(() =>
          response
            .writeHead(200, { 'Content-Type': 'application/json' })
            .end(JSON.stringify({ url: url.href, state: 'browser-state' })),
        )
      })
    } else if (request.url === '/api/google/complete') {
      response.writeHead(200, { 'Content-Type': 'application/json' }).end('{"connected":true}')
    } else {
      if (new URL(request.url ?? '/', 'http://localhost').searchParams.has('distributed_oauth'))
        callbacks.push(request.url ?? '/')
      response.setHeader('Content-Type', 'text/html')
      response.setHeader('Cache-Control', 'public, max-age=3600')
      response.end(`<!doctype html><link rel="icon" href="data:,">
        <button id="connect">Connect</button><button id="cancel">Cancel</button><output id="result"></output>
        <script type="module" src="/probe.js"></script>`)
    }
  })
  await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve))
  return {
    origin: `http://127.0.0.1:${(server.address() as AddressInfo).port}`,
    authorizations,
    callbacks,
    authorize: async () => (await authorize.promise)(),
    workerRequested: workerRequested.promise,
    mode: (next: typeof mode) => {
      mode = next
    },
    release: async () => {
      mode = 'current'
      const response = await workerRequested.promise
      response.end(worker)
    },
    close: async () => {
      server.closeAllConnections()
      await new Promise<void>((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}

for (const placement of ['first visit', 'old worker upgrade', 'controlled worker'] as const) {
  test(`browser OAuth waits for verified callback protection: ${placement}`, async ({ page }) => {
    const probe = await loginProbe()
    try {
      await page.goto(probe.origin)
      if (placement !== 'first visit') {
        probe.mode(placement === 'old worker upgrade' ? 'old' : 'current')
        await page.evaluate(async () => {
          await navigator.serviceWorker.register('/sw.js')
          await navigator.serviceWorker.ready
          if (!navigator.serviceWorker.controller)
            await new Promise<void>((resolve) =>
              navigator.serviceWorker.addEventListener('controllerchange', () => resolve(), {
                once: true,
              }),
            )
        })
        await page.evaluate(async () => {
          const controller = navigator.serviceWorker.controller
          // Defend the caller's precondition: registration must have claimed this page.
          if (!controller) throw new Error('Expected a controlling service worker')
          await new Promise<void>((resolve) => {
            const activated = () => {
              // clients.claim() can notify the caller before activation finishes.
              if (controller.state !== 'activated') return
              controller.removeEventListener('statechange', activated)
              resolve()
            }
            controller.addEventListener('statechange', activated)
            activated()
          })
        })
        expect(await page.evaluate(() => navigator.serviceWorker.controller?.state)).toBe(
          'activated',
        )
        expect(
          await page.evaluate(async () =>
            (await navigator.serviceWorker.ready).navigationPreload.getState(),
          ),
        ).toEqual({ enabled: placement === 'old worker upgrade', headerValue: 'true' })
        if (placement === 'old worker upgrade') probe.mode('held')
      } else expect(await page.evaluate(() => navigator.serviceWorker.controller)).toBeNull()
      const popupOpened = page.waitForEvent('popup')
      await page.getByRole('button', { name: 'Connect', exact: true }).click()
      const popup = await popupOpened
      // Only the external issuer is substituted. Hold the authorization answer
      // until routing is installed, so even the controlled-worker case cannot race it.
      await popup.route('https://accounts.google.com/**', async (route) => {
        const authorization = new URL(route.request().url())
        const callback = new URL(authorization.searchParams.get('redirect_uri') ?? '')
        callback.searchParams.set('state', authorization.searchParams.get('state') ?? '')
        callback.searchParams.set('code', 'browser-code')
        await route.fulfill({ status: 302, headers: { location: callback.href } })
      })
      if (placement !== 'controlled worker') {
        await probe.workerRequested
        expect(probe.authorizations).toEqual([])
        expect(probe.callbacks).toEqual([])
        expect(popup.url()).toBe('about:blank')
        await probe.release()
      }
      await probe.authorize()
      await expect(page.locator('#result')).toHaveText('connected')
      expect(probe.authorizations).toHaveLength(1)
      expect(probe.callbacks).toHaveLength(1)
      expect(
        await page.evaluate(async () =>
          (await navigator.serviceWorker.ready).navigationPreload.getState(),
        ),
      ).toMatchObject({ enabled: false })
      expect(
        await page.evaluate(async () => {
          const entries = await Promise.all(
            (await caches.keys()).map(async (name) =>
              (await (await caches.open(name)).keys()).map((r) => r.url),
            ),
          )
          return entries.flat().filter((url) => url.includes('distributed_oauth'))
        }),
      ).toEqual([])
    } finally {
      await page.close()
      await probe.close()
    }
  })
}

for (const failure of [
  'absent',
  'failed registration',
  'old worker without upgrade',
  'cancelled registration',
] as const) {
  test(`browser OAuth never starts with ${failure}`, async ({ page }) => {
    const probe = await loginProbe()
    try {
      if (failure === 'absent')
        await page.addInitScript(() =>
          Object.defineProperty(navigator, 'serviceWorker', { value: undefined }),
        )
      if (failure === 'failed registration') probe.mode('failed')
      if (failure === 'old worker without upgrade') probe.mode('old')
      await page.goto(probe.origin)
      if (failure === 'old worker without upgrade') {
        await page.evaluate(async () => {
          await navigator.serviceWorker.register('/sw.js')
          await navigator.serviceWorker.ready
          if (!navigator.serviceWorker.controller)
            await new Promise<void>((resolve) =>
              navigator.serviceWorker.addEventListener('controllerchange', () => resolve(), {
                once: true,
              }),
            )
        })
      }
      await page.getByRole('button', { name: 'Connect', exact: true }).click()
      if (failure === 'cancelled registration') {
        await probe.workerRequested
        await page.getByRole('button', { name: 'Cancel', exact: true }).click()
      }
      const expected = {
        absent: 'Google login requires service worker support',
        'failed registration': 'Failed to register a ServiceWorker',
        'old worker without upgrade': 'Google callback protection is not ready',
        'cancelled registration': 'Google login cancelled',
      }[failure]
      await expect(page.locator('#result')).toContainText(expected)
      if (failure === 'cancelled registration') {
        await probe.release()
        await page.evaluate(async () => {
          await navigator.serviceWorker.ready
        })
      }
      expect(probe.authorizations).toEqual([])
      expect(probe.callbacks).toEqual([])
    } finally {
      await page.close()
      await probe.close()
    }
  })
}
