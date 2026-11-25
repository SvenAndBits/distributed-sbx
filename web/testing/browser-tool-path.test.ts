import { execFileSync, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, rmSync, symlinkSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

import { expect, test, vi } from 'vitest'

import { dirOf } from '../e2e-browser/setup.ts'

test('browser fixture tool lookup waits for stdout after shell exit', async () => {
  // A real shell can exit while its output is still unread. Hold the reader
  // until exit to demonstrate the ordering without depending on scheduling.
  const child = spawn('sh', ['-c', 'command -v node'], {
    stdio: ['ignore', 'pipe', 'ignore'],
  })
  const closed = once(child, 'close')
  let output = ''
  let outputAtExit: string | undefined
  child.stdout.on('data', (chunk: Buffer) => {
    output += chunk.toString()
  })
  child.stdout.pause()
  child.on('exit', () => {
    outputAtExit = output
  })
  expect(await once(child, 'exit')).toEqual([0, null])
  expect(outputAtExit).toBe('')
  child.stdout.resume()
  await closed
  expect(output.trim()).not.toBe('')
  expect(dirname('')).toBe('.')

  const tools = mkdtempSync(join(tmpdir(), 'browser-tools-'))
  try {
    for (const program of ['git', 'node']) {
      symlinkSync(
        execFileSync('sh', ['-c', `command -v ${program}`], { encoding: 'utf8' }).trim(),
        join(tools, program),
      )
    }
    vi.stubEnv('PATH', `${tools}:${process.env.PATH}`)
    // Queue real lookups together so shells can exit before the event loop
    // drains their pipes. These are independent assertions, not retry attempts.
    const lookupCount = 128
    const directories = await Promise.all(
      Array.from({ length: lookupCount }, (_, index) => dirOf(index % 2 === 0 ? 'git' : 'node')),
    )
    expect(directories).toEqual(Array.from({ length: lookupCount }, () => tools))
    const path = [...new Set(directories)].join(':')
    expect(
      execFileSync('node', ['-p', '40 + 2'], {
        env: { ...process.env, PATH: path },
        encoding: 'utf8',
      }),
    ).toBe('42\n')
  } finally {
    vi.unstubAllEnvs()
    rmSync(tools, { recursive: true, force: true })
  }
})
