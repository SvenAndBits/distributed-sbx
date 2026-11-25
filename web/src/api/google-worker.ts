const callbackCapability = 'distributed-google-callback-no-store-v1'
const readinessTimeout = 10_000

export function registerAppWorker(): Promise<ServiceWorkerRegistration> {
  return navigator.serviceWorker.register(new URL('sw.js', document.baseURI), {
    updateViaCache: 'none',
  })
}

/** A static host cannot promise no-store; the active navigation worker must. */
export function requireGoogleCallbackWorker(
  redirectURI: string,
  signal: AbortSignal,
): Promise<void> {
  signal.throwIfAborted()
  // Defend the browser callback from hosts where no worker can protect its URL.
  if (!navigator.serviceWorker)
    return Promise.reject(new Error('Google login requires service worker support'))

  return new Promise<void>((resolve, reject) => {
    const container = navigator.serviceWorker
    const workers = new Set<ServiceWorker>()
    const ports = new Set<MessagePort>()
    const asked = new Set<ServiceWorker>()
    let registration: ServiceWorkerRegistration | undefined
    let settled = false
    const finish = (error?: unknown) => {
      // Defend the caller from late registration and handshake answers after cancellation.
      if (settled) return
      settled = true
      clearTimeout(timeout)
      signal.removeEventListener('abort', abort)
      container.removeEventListener('controllerchange', inspect)
      registration?.removeEventListener('updatefound', inspect)
      for (const worker of workers) worker.removeEventListener('statechange', inspect)
      for (const port of ports) port.close()
      if (error) reject(error)
      else resolve()
    }
    const abort = () => finish(new DOMException('Google login cancelled', 'AbortError'))
    const timeout = setTimeout(
      () => finish(new Error('Google callback protection is not ready; reload and try again')),
      readinessTimeout,
    )
    const inspect = () => {
      if (settled || !registration) return
      for (const worker of [registration.installing, registration.waiting, registration.active]) {
        if (worker && !workers.has(worker)) {
          workers.add(worker)
          worker.addEventListener('statechange', inspect)
        }
      }
      // An upgrade owns the next navigation. Close unanswered predecessor channels
      // so they cannot keep the old worker alive while the replacement activates.
      if (registration.installing || registration.waiting) {
        for (const port of ports) port.close()
        ports.clear()
        return
      }
      const worker = registration.active
      // Defend against the old controller while an updated worker is still activating.
      if (worker?.state !== 'activated' || container.controller !== worker) return
      if (asked.has(worker)) return
      asked.add(worker)
      const channel = new MessageChannel()
      ports.add(channel.port1)
      channel.port1.onmessage = (event: MessageEvent<unknown>) => {
        // Only the worker still owning this registration may attest to callback handling.
        if (
          event.data === callbackCapability &&
          registration?.active === worker &&
          !registration.installing &&
          !registration.waiting &&
          container.controller === worker &&
          worker.state === 'activated'
        )
          finish()
      }
      worker.postMessage(callbackCapability, [channel.port2])
    }
    signal.addEventListener('abort', abort, { once: true })
    container.addEventListener('controllerchange', inspect)
    void (async () => {
      const registered = await registerAppWorker()
      const callbackRegistration = await container.getRegistration(redirectURI)
      // Defend the callback from a different (for example, more-specific) worker scope.
      if (callbackRegistration?.scope !== registered.scope)
        throw new Error('Google callback is outside the app service worker scope')
      if (settled) return
      registration = registered
      registration.addEventListener('updatefound', inspect)
      inspect()
    })().catch(finish)
  })
}
