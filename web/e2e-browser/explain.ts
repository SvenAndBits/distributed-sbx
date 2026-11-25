import { type Page, test } from '@playwright/test'

/**
 * Making a browser failure say why it happened.
 *
 * A locator that found nothing says only that it found nothing, and twenty
 * seconds later a run is red with no way to tell the two halves apart: whether
 * the app issued the request at all, or whether it issued it and the answer
 * never reached the screen. Two failures in this suite have been unexplainable
 * for exactly that reason — a project icon that never appeared is one.
 *
 * So the account is gathered at the moment the assertion gives up, and
 * appended to it. What is generic lives here: watching the wire, summarising
 * it, and the wrapper that catches the failure without taking it away. What
 * the page was showing does not — every screen is a different question — so
 * each suite writes that line itself and hands it in.
 */

/**
 * Every request this page made whose path `ours` recognises, one line each,
 * from the moment it was first watched.
 *
 * Idempotent and keyed by the page rather than by the test, so one listener is
 * installed whichever assertion asks for it first, and the array it returns is
 * the same array every later caller gets.
 */
const watched = new WeakMap<Page, string[]>()

export function watchRequests(page: Page, ours: (path: string) => boolean): string[] {
  const already = watched.get(page)
  if (already !== undefined) return already

  const log: string[] = []
  watched.set(page, log)

  const started = Date.now()
  const at = () => `${Date.now() - started}ms`
  const mine = (url: string) => ours(new URL(url).pathname)

  page.on('request', (asked) => {
    if (mine(asked.url())) log.push(`${at()} → ${asked.method()} ${asked.url()}`)
  })
  // The method is on the answer as well as on the ask, because these screens
  // poll: an answer to one of the reads would otherwise read as an answer to
  // the write the test is actually about.
  page.on('response', (answered) => {
    if (mine(answered.url()))
      log.push(`${at()} ← ${answered.status()} ${answered.request().method()} ${answered.url()}`)
  })
  page.on('requestfailed', (asked) => {
    if (mine(asked.url()))
      log.push(`${at()} ✗ ${asked.method()} ${asked.url()} — ${asked.failure()?.errorText ?? '?'}`)
  })

  return log
}

/**
 * One line saying whether the request under test was issued and answered.
 *
 * `methods` is which of them count as that request — the reads a screen makes
 * on its own are in the log too, and they are context rather than the subject.
 */
export function onTheWire(log: string[], methods: string[], what: string): string {
  const issued = log.filter((line) => methods.some((method) => line.includes(`→ ${method} `)))
  const answered = log.filter(
    (line) => line.includes('← ') && methods.some((method) => line.includes(` ${method} `)),
  )

  if (issued.length === 0)
    return `no ${methods.join('/')} ${what} was issued (${log.length} other ${what} lines)`

  return `${issued.length} ${methods.join('/')} ${what} issued, ${answered.length} answered — last: ${
    log[log.length - 1] ?? ''
  }`
}

/**
 * The page's own text, flattened, or why it could not be read.
 *
 * A test that ran out of time has had its page closed underneath this, and
 * losing the assertion's own message to that would be worse than the failure
 * this is here to explain.
 */
export async function whatThePageSaid(page: Page): Promise<string> {
  return page
    .locator('body')
    .innerText()
    .then((text) => text.replace(/\s+/g, ' ').trim())
    .catch((trouble: Error) => `the page could not be read: ${trouble.message}`)
}

/** A count that answers -1 rather than throwing, for the same reason. */
export async function countOf(what: { count(): Promise<number> }): Promise<number> {
  return what.count().catch(() => -1)
}

/** The log and the page text, on the test, for whoever wants the timings. */
export async function attachAccount(log: string[], said: string, what: string): Promise<void> {
  await test
    .info()
    .attach(`the ${what} requests this page made`, {
      body: log.join('\n'),
      contentType: 'text/plain',
    })
    .catch(() => undefined)
  await test
    .info()
    .attach('what the page said when the assertion failed', {
      body: said,
      contentType: 'text/plain',
    })
    .catch(() => undefined)
}

/**
 * An assertion with an account of the failure appended when it fails.
 *
 * The account has to be gathered after the failure rather than passed to
 * `expect` as a message, because the interesting part — what the page settled
 * on, and what the hub answered — is only known once the assertion has given
 * up waiting for it.
 */
export async function explained<T>(
  assert: () => Promise<T>,
  account: () => Promise<string>,
): Promise<T> {
  try {
    return await assert()
  } catch (failure) {
    if (!(failure instanceof Error)) throw failure

    // The failure the assertion raised, with the account appended — rather
    // than a new error carrying its text. It is what Playwright's reporters
    // read: the matcher's own result, and a stack that points at the test
    // rather than at this helper. And gathering the account cannot take the
    // failure away, which is the one thing this must not do.
    const said = await account().catch(
      (trouble: Error) => `nothing could be gathered about the failure: ${trouble.message}`,
    )
    failure.message = `${failure.message}\n\n${said}`

    throw failure
  }
}
