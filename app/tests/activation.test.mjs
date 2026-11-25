import assert from 'node:assert/strict'
import test from 'node:test'

import { activationLaunch, isActivationURL } from '../build/activation.js'

test('OS activation accepts the exact capability only', () => {
  assert.equal(isActivationURL('distributed://activate'), true)
  assert.equal(
    activationLaunch(['--user-data-dir=/tmp/profile', 'distributed://activate']),
    'activate',
  )
  for (const input of [
    '',
    'distributed://activate/',
    'distributed://activate/path',
    'distributed://activate?code=secret',
    'distributed://activate?',
    'distributed://activate#state',
    'distributed://activate#',
    'distributed://user@activate',
    'distributed://user:secret@activate',
    'distributed://activate:80',
    'distributed://other',
    'distributed:activate',
    'DISTRIBUTED://activate',
    'distributed://ACTIVATE',
    'distributed://%61ctivate',
    ' distributed://activate',
    'distributed://activate\n',
    'https://activate',
    'app://distributed/',
    'file:///tmp/activate',
    '--url=distributed://activate?code=secret',
  ]) {
    assert.equal(isActivationURL(input), false, input)
    assert.equal(activationLaunch([input]), 'invalid', input)
    assert.equal(activationLaunch(['distributed://activate', input]), 'invalid', input)
  }
  assert.equal(isActivationURL(null), false)
  assert.equal(activationLaunch(['distributed://activate', 'distributed://activate']), 'invalid')
})

test('ordinary launches retain focus without a protocol argument', () => {
  assert.equal(activationLaunch([]), 'normal')
  assert.equal(activationLaunch(['--user-data-dir=/tmp/profile', '--no-sandbox']), 'normal')
  assert.equal(activationLaunch(['--user-data-dir=/tmp/profile:isolated']), 'normal')
})
