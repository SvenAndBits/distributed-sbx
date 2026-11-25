import assert from 'node:assert/strict'
import { test } from 'node:test'
import { tracePolicy } from './e2e/packaged-app.mjs'

test('packaged trace retention follows the configured Playwright modes', () => {
  for (const option of [undefined, 'off', { mode: 'off' }]) {
    assert.deepEqual(tracePolicy(option, 0, true), { recording: false, retain: false })
  }
  for (const failed of [false, true]) {
    assert.deepEqual(tracePolicy('on', 0, failed), { recording: true, retain: true })
    assert.deepEqual(tracePolicy({ mode: 'retain-on-failure' }, 1, failed), {
      recording: true,
      retain: failed,
    })
    assert.deepEqual(tracePolicy('retain-on-first-failure', 0, failed), {
      recording: true,
      retain: failed,
    })
    assert.deepEqual(tracePolicy('retain-on-first-failure', 1, failed), {
      recording: false,
      retain: false,
    })
    assert.deepEqual(tracePolicy('retain-on-failure-and-retries', 0, failed), {
      recording: true,
      retain: failed,
    })
    assert.deepEqual(tracePolicy('retain-on-failure-and-retries', 1, failed), {
      recording: true,
      retain: true,
    })
    for (const retry of [0, 1, 2]) {
      assert.deepEqual(tracePolicy('on-first-retry', retry, failed), {
        recording: retry === 1,
        retain: retry === 1,
      })
      assert.deepEqual(tracePolicy('on-all-retries', retry, failed), {
        recording: retry > 0,
        retain: retry > 0,
      })
    }
  }
})
