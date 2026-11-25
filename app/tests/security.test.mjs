import assert from 'node:assert/strict'
import path from 'node:path'
import test from 'node:test'

import { assertAppSender, assetPath, externalUrl, isAppUrl } from '../build/security.js'

const hosts = new Set(['distributed', 'hub-0a1b2c3d'])

test('recognises only the origins of known profiles', () => {
  assert.equal(isAppUrl('app://distributed', hosts), true)
  assert.equal(isAppUrl('app://distributed/settings', hosts), true)
  assert.equal(isAppUrl('app://hub-0a1b2c3d/', hosts), true)
  assert.equal(isAppUrl('app://hub-ffffffff/', hosts), false)
  assert.equal(isAppUrl('app://other', hosts), false)
  assert.equal(isAppUrl('https://distributed', hosts), false)
  assert.equal(isAppUrl('', hosts), false)
  assert.equal(isAppUrl('not a URL', hosts), false)
  assert.equal(assertAppSender('app://hub-0a1b2c3d/#/topics', hosts), 'hub-0a1b2c3d')
  assert.throws(() => assertAppSender('', hosts), /did not come from the app/)
  assert.throws(() => assertAppSender('app://other', hosts), /did not come from the app/)
})

test('opens only web addresses outside the app', () => {
  assert.equal(externalUrl('https://example.test/a b'), 'https://example.test/a%20b')
  assert.equal(externalUrl('http://127.0.0.1:3000'), 'http://127.0.0.1:3000/')
  assert.throws(() => externalUrl('file:///etc/passwd'), /only http and https/)
})

test('serves only files under the bundled app root, for every known profile', () => {
  const root = path.resolve('/tmp/distributed-web')
  assert.equal(assetPath(root, 'app://distributed', hosts), path.join(root, 'index.html'))
  assert.equal(assetPath(root, 'app://hub-0a1b2c3d/', hosts), path.join(root, 'index.html'))
  assert.equal(
    assetPath(root, 'app://hub-0a1b2c3d/assets/app.js', hosts),
    path.join(root, 'assets/app.js'),
  )
  assert.throws(() => assetPath(root, 'app://other/index.html', hosts), /no such origin/)
  assert.throws(() => assetPath(root, 'app://distributed/..%2fsecret', hosts), /no such asset/)
})
