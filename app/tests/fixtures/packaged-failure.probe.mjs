import { expect, test } from '@playwright/test'
import { launchPackaged } from '../e2e/packaged-app.mjs'

test('packaged assertion failure', async ({ browserName: _browserName }, info) => {
  const app = await launchPackaged(
    process.env.DISTRIBUTED_APP_EXECUTABLE,
    info.outputPath('user-data'),
  )
  try {
    const window = await app.firstWindow()
    await window.waitForURL('app://distributed/')
    await window.getByLabel('Hub address').fill('artifact failure marker')
    expect(await window.title()).toBe('intentional packaged assertion failure')
  } catch (error) {
    await app.captureFailure(error)
  } finally {
    await app.close()
  }
})
