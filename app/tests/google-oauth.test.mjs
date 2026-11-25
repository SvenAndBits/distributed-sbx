import assert from 'node:assert/strict'
import { createHash, randomBytes } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

import { receiveGoogleAuthorization, validateGoogleAuthorization } from '../build/google-oauth.js'

function authorization(redirectURI, state) {
  const url = new URL('https://accounts.google.com/o/oauth2/v2/auth')
  url.search = new URLSearchParams({
    redirect_uri: redirectURI,
    state,
    response_type: 'code',
    code_challenge_method: 'S256',
    code_challenge: 'fixture-challenge',
  }).toString()
  return { url: url.href, state }
}

test('Google callback accepts only the pending state and closes its listener', async () => {
  const state = randomBytes(32).toString('base64url')
  const controller = new AbortController()
  const opened = Promise.withResolvers()
  const pending = receiveGoogleAuthorization(
    (redirectURI) => authorization(redirectURI, state),
    async (raw) => opened.resolve(raw),
    controller.signal,
    0,
  )
  const driving = (async () => {
    const requested = new URL(await opened.promise)
    const callback = requested.searchParams.get('redirect_uri')
    const wrong = new URL(callback)
    wrong.search = new URLSearchParams({ state: 'wrong', code: 'untrusted-code' }).toString()
    assert.equal((await fetch(wrong)).status, 400)
    const correct = new URL(callback)
    correct.search = new URLSearchParams({ state, code: 'code-fixture' }).toString()
    const response = await fetch(correct)
    assert.equal(response.status, 200)
    assert.equal(response.headers.get('cache-control'), 'no-store')
    assert.equal(response.headers.get('content-type'), 'text/html; charset=utf-8')
    assert.equal(response.headers.get('referrer-policy'), 'no-referrer')
    assert.equal(response.headers.get('x-content-type-options'), 'nosniff')
    const html = await response.text()
    assert.match(html, /<h1 class="text-lg font-medium">Authorization received<\/h1>/)
    assert.match(html, /href="distributed:\/\/activate">Return to Distributed<\/a>/)
    assert.match(html, /history\.replaceState\(null, '', location\.pathname\)/)
    assert.match(html, /window\.close\(\)/)
    assert.ok(!html.includes(state))
    assert.ok(!html.includes('code-fixture'))
    const csp = response.headers.get('content-security-policy')
    assert.match(csp, /default-src 'none'/)
    assert.match(csp, /frame-ancestors 'none'/)
    assert.match(csp, /font-src data:/)
    const fonts = [...html.matchAll(/@font-face\s*\{[^}]*\}/g)]
    assert.equal(fonts.length, 1)
    const embeddedFont = fonts[0][0].match(/url\(data:font\/woff2;base64,([^)]+)\)/)
    assert.ok(embeddedFont)
    assert.deepEqual(
      Buffer.from(embeddedFont[1], 'base64'),
      await readFile(new URL('../../web/src/fonts/public-sans-variable.woff2', import.meta.url)),
    )
    const maximumCallbackBytes = 256 * 1024
    assert.ok(
      Buffer.byteLength(html) < maximumCallbackBytes,
      'Callback must not embed terminal fonts',
    )
    for (const tag of ['script', 'style']) {
      const content = html.match(new RegExp(`<${tag}>([\\s\\S]*?)</${tag}>`))[1]
      const hash = createHash('sha256').update(content).digest('base64')
      assert.ok(csp.includes(`${tag}-src 'sha256-${hash}'`))
    }
    return callback
  })()
  const [result, callback] = await Promise.all([pending, driving])
  assert.deepEqual(result, { state, code: 'code-fixture', receivedCallback: true })
  await assert.rejects(fetch(callback))
})

test('a denied callback reflects no provider input and releases the listener', async () => {
  const state = randomBytes(32).toString('base64url')
  const opened = Promise.withResolvers()
  const pending = receiveGoogleAuthorization(
    (redirectURI) => authorization(redirectURI, state),
    async (raw) => opened.resolve(raw),
    new AbortController().signal,
    0,
  )
  const callback = new URL(new URL(await opened.promise).searchParams.get('redirect_uri'))
  callback.search = new URLSearchParams({
    state,
    error: '<script>provider-input</script>',
  }).toString()
  const response = await fetch(callback)
  assert.equal(response.status, 200)
  const html = await response.text()
  assert.ok(!html.includes('provider-input'))
  assert.ok(!html.includes(state))
  assert.ok(!html.includes('Authorization received'))
  assert.ok(!html.includes('data-choice="running"'))
  assert.match(html, /<h1 class="text-lg font-medium">Authorization unsuccessful<\/h1>/)
  assert.match(html, /<span class="dot" data-choice="bad"/)
  assert.match(html, /href="distributed:\/\/activate"/)
  assert.equal(response.headers.get('cache-control'), 'no-store')
  assert.equal(response.headers.get('content-type'), 'text/html; charset=utf-8')
  const csp = response.headers.get('content-security-policy')
  assert.match(csp, /default-src 'none'/)
  assert.match(csp, /font-src data:/)
  for (const tag of ['script', 'style']) {
    const content = html.match(new RegExp(`<${tag}>([\\s\\S]*?)</${tag}>`))[1]
    const hash = createHash('sha256').update(content).digest('base64')
    assert.ok(csp.includes(`${tag}-src 'sha256-${hash}'`))
  }
  assert.deepEqual(await pending, {
    state,
    error: 'Google authorization was declined',
    receivedCallback: true,
  })
  await assert.rejects(fetch(callback))
})

test('cancelling Google login releases the real callback listener', async () => {
  const state = randomBytes(32).toString('base64url')
  const opened = Promise.withResolvers()
  const controller = new AbortController()
  let callback
  const pending = receiveGoogleAuthorization(
    (redirectURI) => {
      callback = redirectURI
      return authorization(redirectURI, state)
    },
    async () => opened.resolve(),
    controller.signal,
    0,
  )
  await opened.promise
  controller.abort()
  assert.deepEqual(await pending, {
    state,
    error: 'Google authorization cancelled',
    receivedCallback: false,
  })
  await assert.rejects(fetch(callback))
})

test('the desktop never opens a substituted issuer or callback', () => {
  const callback = 'http://127.0.0.1:43917/oauth/google/callback'
  const state = randomBytes(32).toString('base64url')
  const valid = authorization(callback, state)
  assert.equal(validateGoogleAuthorization(valid, callback).origin, 'https://accounts.google.com')
  assert.throws(() =>
    validateGoogleAuthorization(
      { ...valid, url: valid.url.replace('accounts.google.com', 'attacker.example') },
      callback,
    ),
  )
  assert.throws(() => validateGoogleAuthorization({ ...valid, state: 'x'.repeat(43) }, callback))
  assert.throws(() => validateGoogleAuthorization(valid, 'http://127.0.0.1:1/wrong'))
})

test('a launcher error with the denial message is not a received callback', async () => {
  const state = randomBytes(32).toString('base64url')
  const result = await receiveGoogleAuthorization(
    (redirectURI) => authorization(redirectURI, state),
    async () => {
      throw new Error('Google authorization was declined')
    },
    new AbortController().signal,
    0,
  )
  assert.deepEqual(result, {
    state,
    error: 'Google authorization was declined',
    receivedCallback: false,
  })
})

test('a timeout closes the listener without marking a callback received', async (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const state = randomBytes(32).toString('base64url')
  const opened = Promise.withResolvers()
  const pending = receiveGoogleAuthorization(
    (redirectURI) => authorization(redirectURI, state),
    async (raw) => opened.resolve(raw),
    new AbortController().signal,
    0,
  )
  const callback = new URL(await opened.promise).searchParams.get('redirect_uri')
  const loginLifetime = 5 * 60 * 1000
  t.mock.timers.tick(loginLifetime)
  assert.deepEqual(await pending, {
    state,
    error: 'Google authorization timed out',
    receivedCallback: false,
  })
  t.mock.timers.reset()
  await assert.rejects(fetch(callback))
})

test('cancellation releases the port while the system browser launcher is pending', async () => {
  const state = randomBytes(32).toString('base64url')
  const opened = Promise.withResolvers()
  const launcher = Promise.withResolvers()
  const controller = new AbortController()
  let callback
  const pending = receiveGoogleAuthorization(
    (redirectURI) => {
      callback = redirectURI
      return authorization(redirectURI, state)
    },
    () => {
      opened.resolve()
      return launcher.promise
    },
    controller.signal,
    0,
  )
  await opened.promise
  controller.abort()
  assert.deepEqual(await pending, {
    state,
    error: 'Google authorization cancelled',
    receivedCallback: false,
  })
  const nextState = randomBytes(32).toString('base64url')
  const nextOpened = Promise.withResolvers()
  const next = receiveGoogleAuthorization(
    (redirectURI) => authorization(redirectURI, nextState),
    async () => nextOpened.resolve(),
    new AbortController().signal,
    Number(new URL(callback).port),
  )
  const driving = (async () => {
    await nextOpened.promise
    const url = new URL(callback)
    url.search = new URLSearchParams({ state, code: 'stale-code' }).toString()
    assert.equal((await fetch(url)).status, 400)
    url.searchParams.set('state', nextState)
    url.searchParams.set('code', 'fresh-code')
    assert.equal((await fetch(url)).status, 200)
  })()
  launcher.reject(new Error('late launcher failure'))
  const [result] = await Promise.all([next, driving])
  assert.deepEqual(result, { state: nextState, code: 'fresh-code', receivedCallback: true })
})
