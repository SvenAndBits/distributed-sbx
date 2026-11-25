import assert from 'node:assert/strict'
import test from 'node:test'

import {
  adoptedCookies,
  cookieHeader,
  profileJarDomain,
  profileJarUrl,
  storedCookies,
} from '../build/jar.js'

const now = Date.UTC(2026, 9, 5)

test('a profile stores its cookies under its own synthetic https URL', () => {
  assert.equal(profileJarDomain('hub-0a1b2c3d'), 'hub-0a1b2c3d.profile.invalid')
  assert.equal(profileJarUrl('distributed'), 'https://distributed.profile.invalid/')
})

test('a Set-Cookie from the hub is stored under the profile, never its hostname', () => {
  const stored = storedCookies(
    [
      '__Host-distributed_session=kept; Secure; HttpOnly; SameSite=Lax; Path=/; Max-Age=3600',
      'plain=1; Domain=hub.example; Expires=Wed, 07 Oct 2026 00:00:00 GMT',
      'scoped=2',
      'gone=; Max-Age=-1; Path=/',
    ],
    new URL('http://127.0.0.1:8080/api/auth/login'),
    'http://127.0.0.1:8080',
    'hub-0a1b2c3d',
    now,
  )
  assert.deepEqual(stored, [
    {
      url: 'https://hub-0a1b2c3d.profile.invalid/',
      name: '__Host-distributed_session',
      value: 'kept',
      path: '/',
      secure: true,
      httpOnly: true,
      sameSite: 'lax',
      expirationDate: now / 1000 + 3600,
    },
    {
      url: 'https://hub-0a1b2c3d.profile.invalid/',
      name: 'plain',
      value: '1',
      path: '/api/auth',
      expirationDate: Date.UTC(2026, 9, 7) / 1000,
    },
    {
      url: 'https://hub-0a1b2c3d.profile.invalid/',
      name: 'scoped',
      value: '2',
      path: '/api/auth',
    },
    {
      url: 'https://hub-0a1b2c3d.profile.invalid/',
      name: 'gone',
      value: '',
      path: '/',
      expirationDate: now / 1000 - 1,
    },
  ])
  assert.throws(
    () =>
      storedCookies(
        ['x=1; SameSite=Sideways'],
        new URL('https://hub.example/'),
        'https://hub.example',
        'h',
        now,
      ),
    /unsupported SameSite value: Sideways/,
  )
})

test('a Set-Cookie from any origin but the profile hub is not stored', () => {
  const planted = ['__Host-distributed_session=planted; Secure; Path=/']
  const hub = 'http://127.0.0.1:8080'
  for (const url of [
    'http://127.0.0.1:9090/api/auth/password',
    'https://127.0.0.1:8080/api/auth/password',
    'http://localhost:8080/api/auth/password',
  ]) {
    assert.deepEqual(storedCookies(planted, new URL(url), hub, 'hub-0a1b2c3d', now), [], url)
  }
  assert.deepEqual(storedCookies(planted, new URL(`${hub}/`), undefined, 'distributed', now), [])
})

test('a request carries the profile cookies its path and their lifetime allow', () => {
  const cookies = [
    { name: 'session', value: 'a', path: '/' },
    { name: 'api', value: 'b', path: '/api', expirationDate: now / 1000 + 60 },
    { name: 'expired', value: 'c', path: '/', expirationDate: now / 1000 - 1 },
    { name: 'apiv', value: 'd', path: '/apiv' },
  ]
  const hub = 'https://hub.example'
  assert.equal(
    cookieHeader(cookies, new URL('https://hub.example/api/topics'), hub, now),
    'session=a; api=b',
  )
  assert.equal(
    cookieHeader(cookies, new URL('https://hub.example/api'), hub, now),
    'session=a; api=b',
  )
  assert.equal(cookieHeader(cookies, new URL('https://hub.example/'), hub, now), 'session=a')
  assert.equal(cookieHeader([], new URL('https://hub.example/'), hub, now), undefined)
})

test('a profile cookies go to its own hub origin and nowhere else', () => {
  const cookies = [{ name: 'session', value: 'a', path: '/' }]
  const hub = 'http://127.0.0.1:8080'
  assert.equal(cookieHeader(cookies, new URL(`${hub}/api/auth/state`), hub, now), 'session=a')
  for (const url of [
    'http://127.0.0.1:9090/api/auth/state',
    'https://127.0.0.1:8080/api/auth/state',
    'http://localhost:8080/api/auth/state',
    'https://attacker.example/',
  ]) {
    assert.equal(cookieHeader(cookies, new URL(url), hub, now), undefined, url)
  }
  assert.equal(cookieHeader(cookies, new URL(`${hub}/`), undefined, now), undefined)
})

test('adoption moves the hub hostname cookies to the adopted profile', () => {
  const moves = adoptedCookies(
    [
      {
        name: '__Host-distributed_session',
        value: 'kept',
        domain: 'reparium.eu',
        hostOnly: true,
        path: '/',
        secure: true,
        httpOnly: true,
        session: false,
        expirationDate: 1_800_000_000,
        sameSite: 'lax',
      },
      {
        name: 'plain',
        value: '1',
        domain: '.reparium.eu',
        path: '/api',
        secure: false,
        httpOnly: false,
        session: true,
        sameSite: 'unspecified',
      },
      { name: 'other', value: '2', domain: 'sub.reparium.eu', path: '/', sameSite: 'lax' },
    ],
    new URL('https://reparium.eu:8443/'),
    'distributed',
  )
  assert.deepEqual(moves, [
    {
      set: {
        url: 'https://distributed.profile.invalid/',
        name: '__Host-distributed_session',
        value: 'kept',
        path: '/',
        secure: true,
        httpOnly: true,
        sameSite: 'lax',
        expirationDate: 1_800_000_000,
      },
      remove: { url: 'https://reparium.eu/', name: '__Host-distributed_session' },
    },
    {
      set: {
        url: 'https://distributed.profile.invalid/',
        name: 'plain',
        value: '1',
        path: '/api',
        secure: false,
        httpOnly: false,
      },
      remove: { url: 'https://reparium.eu/api', name: 'plain' },
    },
  ])
})
