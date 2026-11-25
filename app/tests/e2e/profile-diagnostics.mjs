import { writeFile } from 'node:fs/promises'

export const DIAGNOSTIC_DEADLINE_MS = 2_000

export function createProfileTimeline() {
  const started = performance.now()
  return (entry) => ({ atMs: performance.now() - started, ...entry })
}

/** Allow only shell-minted identities; never retain arbitrary addresses or query strings. */
export function profileIdentifier(raw) {
  if (!URL.canParse(raw)) return undefined
  const url = new URL(raw)
  return url.protocol === 'app:' && /^(distributed|hub-[0-9a-f]{8})$/.test(url.host)
    ? url.host
    : undefined
}

/**
 * Records the page's lifecycle, its uncaught errors and its console errors.
 * URLs are reduced to the profile; error text is kept and redacted against the
 * hubs' secrets when it is written (`redacted`).
 */
export function watchProfilePage(page, events, timeline) {
  const record = (event) =>
    events.push(timeline({ profile: profileIdentifier(page.url()), ...event }))
  page.on('pageerror', (error) =>
    record({ event: 'pageerror', message: error.message, stack: error.stack }),
  )
  page.on('console', (message) => {
    if (message.type() === 'error') record({ event: 'console', text: message.text() })
  })
  page.on('crash', () => record({ event: 'crash' }))
  page.on('requestfailed', (request) =>
    record({ event: 'requestfailed', resourceType: request.resourceType() }),
  )
  page.on('framenavigated', (frame) => {
    if (frame === page.mainFrame()) record({ event: 'navigation' })
  })
}

/** Only a profile origin is useful here; arbitrary page addresses can contain secrets. */
function profileUrl(page) {
  const profile = profileIdentifier(page.url())
  return profile === undefined ? undefined : `app://${profile}/`
}

async function rendererProbe(page) {
  let timer
  try {
    return await Promise.race([
      page.evaluate(() => {
        const visible = (element) => element?.checkVisibility({ visibilityProperty: true }) === true
        return {
          readyState: document.readyState,
          visibilityState: document.visibilityState,
          status: {
            present: document.querySelector('[role="status"]') !== null,
            visible: visible(document.querySelector('[role="status"]')),
          },
          screens: {
            present: document.querySelector('nav[aria-label="Screens"]') !== null,
            visible: visible(document.querySelector('nav[aria-label="Screens"]')),
          },
          login: {
            present: document.querySelector('input[type="password"]') !== null,
            visible: visible(document.querySelector('input[type="password"]')),
          },
        }
      }),
      new Promise((_, reject) => {
        timer = setTimeout(() => {
          reject(new Error(`Renderer diagnostic probe exceeded ${DIAGNOSTIC_DEADLINE_MS} ms`))
        }, DIAGNOSTIC_DEADLINE_MS)
      }),
    ])
  } finally {
    clearTimeout(timer)
  }
}

/** Replaces every hub secret in the events' text; a hub lists its own in `secrets`. */
function redacted(events, hubs) {
  const secrets = hubs.flatMap((hub) => hub.secrets ?? [])
  const redact = (text) =>
    typeof text === 'string'
      ? secrets.reduce((kept, secret) => kept.replaceAll(secret, '[redacted]'), text)
      : text
  return events.map((entry) =>
    Object.fromEntries(Object.entries(entry).map(([key, value]) => [key, redact(value)])),
  )
}

/** The renderer's errors as text, for the failure output that CI's log shows. */
export function rendererErrors(events, hubs) {
  return redacted(events, hubs)
    .filter((entry) => entry.event === 'pageerror' || entry.event === 'console')
    .map((entry) =>
      entry.event === 'pageerror'
        ? `pageerror at ${Math.round(entry.atMs)} ms on ${entry.profile}: ${entry.stack ?? entry.message}`
        : `console error at ${Math.round(entry.atMs)} ms on ${entry.profile}: ${entry.text}`,
    )
}

function nativeSnapshot(page, hubs, events) {
  return {
    renderer: { url: profileUrl(page), unavailable: true },
    events: redacted(events, hubs),
    auth: hubs.map((hub) => [...hub.authLifecycle]),
  }
}

export async function profileSnapshot(page, hubs, events) {
  const renderer = await rendererProbe(page)
  return { ...nativeSnapshot(page, hubs, events), renderer: { url: profileUrl(page), ...renderer } }
}

/** Attempt both artifacts before cleanup, and report collection failures to the caller. */
export async function saveProfileDiagnostics(info, page, hubs, events) {
  const jsonPath = info.outputPath('profile-switch-diagnostics.json')
  const screenshotPath = info.outputPath('profile-switch.png')
  // Native events and auth metadata reach disk without waiting for renderer execution.
  const written = writeFile(
    jsonPath,
    `${JSON.stringify(nativeSnapshot(page, hubs, events), null, 2)}\n`,
  )
  const snapshot = Promise.allSettled([profileSnapshot(page, hubs, events)])
  const artifacts = await Promise.allSettled([
    (async () => {
      await written
      const [result] = await snapshot
      if (result.status === 'fulfilled') {
        await writeFile(jsonPath, `${JSON.stringify(result.value, null, 2)}\n`)
      }
      await info.attach('profile-switch-diagnostics.json', {
        path: jsonPath,
        contentType: 'application/json',
      })
    })(),
    (async () => {
      await page.screenshot({
        path: screenshotPath,
        timeout: DIAGNOSTIC_DEADLINE_MS,
        mask: [page.locator('input, textarea, [role="alert"]')],
      })
      await info.attach('profile-switch.png', { path: screenshotPath, contentType: 'image/png' })
    })(),
  ])
  const failures = [...(await snapshot), ...artifacts].flatMap((entry) =>
    entry.status === 'rejected' ? [entry.reason] : [],
  )
  if (failures.length > 0) throw new AggregateError(failures, 'Profile diagnostics failed')
}

/**
 * Collection failure supplements, rather than replaces, the original test
 * failure. The renderer's errors go to stderr, which the reporter prints with
 * the failure.
 */
export async function captureProfileFailure(info, page, hubs, events, original) {
  const errors = rendererErrors(events, hubs)
  console.error(
    errors.length === 0
      ? 'The renderer reported no page or console errors'
      : `The renderer reported:\n${errors.join('\n')}`,
  )
  try {
    await saveProfileDiagnostics(info, page, hubs, events)
  } catch (diagnostics) {
    throw new AggregateError(
      [original, diagnostics],
      'Profile test and diagnostic collection failed',
    )
  }
  throw original
}
