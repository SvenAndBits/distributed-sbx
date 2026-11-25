import assert from 'node:assert/strict'
import test from 'node:test'

import {
  browserAddress,
  browserBootstrap,
  browserBounds,
  browserChildDestination,
  browserDestination,
  browserError,
  browserNavigation,
  browserPublicNavigation,
  browserPublicURL,
  browserRedact,
} from '../build/browser-security.js'

const ticket = 'private-ticket'
const bootstrap = `https://relay.test/__distributed/bootstrap?t=${ticket}&to=%2Fpage%3Fq%3D1%23hash`
const input = { id: 'tab-1', title: 'Preview', url: bootstrap }

test('application HTTP errors never suggest refreshing a relay link', () => {
  for (const status of [401, 404, 500, 503]) {
    assert.equal(browserError(status, false, undefined), `The server returned HTTP ${status}.`)
    assert.equal(browserError(status, false, ''), `The server returned HTTP ${status}.`)
  }
})

test('only relay authentication refusals suggest refreshing the relay link', () => {
  assert.equal(
    browserError(401, false, 'relay grant ended'),
    'relay grant ended. Reopen the tab for a fresh relay link.',
  )
  assert.equal(
    browserError(401, false, 'relay grant ended.'),
    'relay grant ended. Reopen the tab for a fresh relay link.',
  )
  for (const status of [400, 404, 429, 500, 501, 502, 503]) {
    assert.equal(
      browserError(status, false, 'relay target unavailable'),
      'relay target unavailable',
    )
  }
})

test('public tabs ignore refusal headers and failed loads without refusals suggest reloading', () => {
  for (const status of [401, 404, 503]) {
    assert.equal(
      browserError(status, true, 'relay grant ended'),
      `The server returned HTTP ${status}.`,
    )
  }
  for (const publicPage of [false, true]) {
    assert.equal(
      browserError(undefined, publicPage, undefined),
      'The page could not load. Reload the tab to try again.',
    )
  }
})

test('website child destinations inherit relay restrictions without bootstrap replay', () => {
  assert.equal(
    browserChildDestination('https://relay.test/next?q=1#top', 'https://relay.test', false).href,
    'https://relay.test/next?q=1#top',
  )
  assert.equal(
    browserChildDestination('https://other.test/next', 'https://relay.test', true).href,
    'https://other.test/next',
  )
  for (const url of [
    bootstrap,
    'https://other.test/',
    'app://distributed/',
    'about:blank',
    'https://user@relay.test/',
    `https://relay.test/?secret=${ticket}`,
  ]) {
    assert.throws(
      () => browserChildDestination(url, 'https://relay.test', false, ticket),
      /child destination is invalid/,
    )
  }
  assert.throws(
    () => browserChildDestination('http://localhost:8000/', 'https://public.test', true),
    /child destination is invalid/,
  )
})

test('public destinations allow cross-origin HTTP(S), not the normalized local namespace', () => {
  for (const url of ['https://public.example/a?q=1#top', 'http://other.example/']) {
    const destination = browserDestination({ ...input, kind: 'public', url })
    assert.equal(destination.target, url)
    assert.equal(destination.ticket, '')
    assert.equal(browserPublicNavigation(url), true)
    assert.equal(browserAddress(url, url, ''), url)
    assert.equal(browserRedact('Public title', ''), 'Public title')
  }
  for (const host of [
    'localhost',
    'LOCALHOST.',
    'a.localhost',
    '127.1',
    '2130706433',
    '0x7f000001',
    '[::1]',
    '[::ffff:127.0.0.1]',
    '[::ffff:7f01:2]',
  ]) {
    const url = `http://${host}:8080/a`
    assert.throws(() => browserPublicURL(url), /Localhost redirects are not supported/)
    assert.equal(browserPublicNavigation(url), false)
  }
  for (const url of [
    '/relative',
    'file:///tmp/a',
    'app://distributed/',
    'https://user:secret@public.example/',
  ]) {
    assert.throws(() => browserPublicURL(url), /absolute HTTP\(S\)/)
    assert.equal(browserPublicNavigation(url), false)
  }
  assert.throws(() => browserDestination({ ...input, kind: 'unknown' }), /mode is invalid/)
  assert.equal(
    browserAddress(
      'https://public.example/__distributed/bootstrap?t=ordinary',
      'https://public.example/',
      '',
    ),
    'https://public.example/__distributed/bootstrap?t=ordinary',
  )
})

test('accepts the relay bootstrap and displays only its target, including load failure', () => {
  const parsed = browserBootstrap(input)
  assert.equal(parsed.target, 'https://relay.test/page?q=1#hash')
  assert.equal(parsed.ticket, ticket)
  assert.equal(browserAddress(bootstrap, parsed.target, ticket), parsed.target)
  assert.equal(browserAddress('', parsed.target, ticket), parsed.target)
  assert.equal(
    browserAddress(`https://relay.test/${ticket}`, parsed.target, ticket),
    'https://relay.test/[redacted]',
  )
  assert.equal(browserRedact(`title ${ticket}`, ticket), 'title [redacted]')
})

test('rejects malformed bootstrap credentials, protocols, ambiguous tickets, and escaping targets without secrets', () => {
  for (const url of [
    ticket,
    `app://distributed/__distributed/bootstrap?t=${ticket}&to=/`,
    `file:///__distributed/bootstrap?t=${ticket}&to=/`,
    `https://user:${ticket}@relay.test/__distributed/bootstrap?t=x&to=/`,
    'https://relay.test/',
    'https://relay.test/__distributed/bootstrap?t=x',
    `${bootstrap}&t=another`,
    `${bootstrap}&other=1`,
    `${bootstrap}#secret`,
    ...[
      '//evil.test',
      '/\\evil.test',
      '/%2f%2fevil.test',
      '/%0aevil',
      'https://evil.test',
      '/__distributed/bootstrap?t=x&to=/',
    ].map(
      (target) =>
        `https://relay.test/__distributed/bootstrap?t=${ticket}&to=${encodeURIComponent(target)}`,
    ),
  ]) {
    assert.throws(
      () => browserBootstrap({ ...input, url }),
      (error) => {
        assert.match(error.message, /needs an HTTP\(S\) relay bootstrap URL/)
        assert.equal(error.message.includes(ticket), false)
        return true
      },
    )
  }
  for (const invalid of [null, {}, { ...input, id: '' }, { ...input, title: 1 }]) {
    assert.throws(() => browserBootstrap(invalid), /needs an HTTP/)
  }
})

test('navigation confines all frames to the exact HTTP origin', () => {
  assert.equal(browserNavigation('https://relay.test/next', 'https://relay.test'), true)
  for (const url of [
    'http://relay.test/',
    'https://relay.test:444/',
    'https://user@relay.test/',
    'https://evil.test/',
    'app://distributed/',
    'javascript:alert(1)',
    'data:text/html,x',
    'about:blank',
  ]) {
    assert.equal(browserNavigation(url, 'https://relay.test'), false)
  }
})

test('native bounds round inward and intersect the content area', () => {
  assert.deepEqual(browserBounds({ x: 20.2, y: 40, width: 100, height: 80 }, 300, 200, 1.5), {
    x: 31,
    y: 60,
    width: 149,
    height: 120,
  })
  assert.deepEqual(browserBounds({ x: -10.5, y: 52.2, width: 400, height: 300.8 }, 300, 200), {
    x: 0,
    y: 53,
    width: 300,
    height: 147,
  })
  assert.deepEqual(browserBounds({ x: 400, y: 300, width: 1, height: 1 }, 300, 200), {
    x: 300,
    y: 200,
    width: 0,
    height: 0,
  })
  for (const bounds of [
    null,
    {},
    { x: 0, y: 0, width: -1, height: 10 },
    { x: Infinity, y: 0, width: 1, height: 1 },
  ]) {
    assert.throws(() => browserBounds(bounds, 300, 200), /rectangle is invalid/)
  }
})
