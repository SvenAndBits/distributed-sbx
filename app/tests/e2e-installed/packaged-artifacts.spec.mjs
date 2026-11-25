import { execFile } from 'node:child_process'
import { readFile } from 'node:fs/promises'
import { promisify } from 'node:util'
import { expect, test } from '@playwright/test'

const execute = promisify(execFile)

test('a packaged assertion failure retains browser artifacts and normal shutdown', async ({
  browserName: _browserName,
}, info) => {
  const child = await new Promise((resolve, reject) => {
    execFile(
      process.execPath,
      [
        'node_modules/@playwright/test/cli.js',
        'test',
        '--config=tests/fixtures/packaged-failure.config.mjs',
        `--output=${info.outputPath('failure-probe')}`,
      ],
      (error, stdout, stderr) => {
        // The child deliberately fails an assertion; launch failures and signals are not that outcome.
        if (error && error.code !== 1) reject(error)
        else resolve({ code: error?.code ?? 0, stdout, stderr })
      },
    )
  })
  await info.attach('failure-probe-stdout', { body: child.stdout, contentType: 'application/json' })
  await info.attach('failure-probe-stderr', { body: child.stderr, contentType: 'text/plain' })
  expect(child.code).toBe(1)
  const report = JSON.parse(child.stdout)
  expect(report.stats).toMatchObject({ expected: 0, unexpected: 1, skipped: 0, flaky: 0 })
  expect(report.errors).toEqual([])
  const [result] = report.suites[0].specs[0].tests[0].results
  expect(result.status).toBe('failed')
  expect(result.errors).toHaveLength(1)
  expect(result.errors[0].message).toContain('intentional packaged assertion failure')
  const screenshot = result.attachments.find((item) => item.name === 'packaged-screenshot')
  const trace = result.attachments.find((item) => item.name === 'packaged-trace')
  const stderr = result.attachments.find((item) => item.name === 'packaged-stderr')
  expect(screenshot).toBeDefined()
  expect(trace).toBeDefined()
  // This attachment is written only after the real child exits 0 and CDP disconnect is joined.
  expect(stderr).toBeDefined()
  expect((await readFile(screenshot.path)).subarray(0, 8).toString('hex')).toBe('89504e470d0a1a0a')
  const contents = await execute('unzip', ['-p', trace.path, 'trace.trace'])
  const events = contents.stdout.trim().split('\n').map(JSON.parse)
  expect(events.some((event) => event.type === 'frame-snapshot')).toBe(true)
  expect(events.some((event) => event.type === 'screencast-frame')).toBe(true)
  expect(contents.stdout).toContain('artifact failure marker')
})
