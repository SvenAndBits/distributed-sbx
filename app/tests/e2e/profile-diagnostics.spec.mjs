import { readFile } from 'node:fs/promises'

import { expect, test } from '@playwright/test'

import {
  captureProfileFailure,
  createProfileTimeline,
  DIAGNOSTIC_DEADLINE_MS,
} from './profile-diagnostics.mjs'

for (const mode of ['rejected', 'stalled']) {
  test(`profile diagnostics preserve the original failure when evaluation is ${mode}`, async () => {
    const original = new Error('original assertion')
    const evaluationError = new Error('private renderer error')
    const screenshotError = new Error('private screenshot error')
    const attempted = Promise.withResolvers()
    const timeline = createProfileTimeline()
    const events = [timeline({ event: 'navigation', profile: 'hub-1234abcd' })]
    const hubs = [
      {
        authLifecycle: [
          timeline({
            id: 0,
            event: 'arrival',
            profile: 'hub-1234abcd',
            authenticated: true,
          }),
        ],
      },
    ]
    expect(hubs[0].authLifecycle[0].atMs).toBeGreaterThanOrEqual(events[0].atMs)
    // Only the inaccessible renderer boundary is replaced; output and attachments use Playwright.
    const page = {
      url: () => 'app://hub-1234abcd/?token=private-query#private-fragment',
      evaluate: async () => {
        if (mode === 'rejected') throw evaluationError
        return new Promise(() => {})
      },
      locator: () => ({}),
      screenshot: async (options) => {
        attempted.resolve(options)
        throw screenshotError
      },
    }
    const collection = captureProfileFailure(test.info(), page, hubs, events, original)
    const failure = collection.then(
      () => {
        throw new Error('Collection must preserve the original failure')
      },
      (error) => error,
    )
    const options = await attempted.promise
    expect(options.timeout).toBe(DIAGNOSTIC_DEADLINE_MS)
    const error = await failure
    expect(error).toBeInstanceOf(AggregateError)
    expect(error.errors[0]).toBe(original)
    const collectionErrors = error.errors[1].errors
    expect(collectionErrors).toContain(screenshotError)
    if (mode === 'rejected') {
      expect(collectionErrors).toContain(evaluationError)
    } else {
      expect(collectionErrors.map((entry) => entry.message)).toContain(
        `Renderer diagnostic probe exceeded ${DIAGNOSTIC_DEADLINE_MS} ms`,
      )
    }
    const json = await readFile(test.info().outputPath('profile-switch-diagnostics.json'), 'utf8')
    expect(JSON.parse(json)).toEqual({
      renderer: { url: 'app://hub-1234abcd/', unavailable: true },
      events,
      auth: [hubs[0].authLifecycle],
    })
    expect(test.info().attachments.map((attachment) => attachment.name)).toContain(
      'profile-switch-diagnostics.json',
    )
    for (const secret of [
      'private-query',
      'private-fragment',
      evaluationError.message,
      screenshotError.message,
    ]) {
      expect(json).not.toContain(secret)
    }
  })
}
