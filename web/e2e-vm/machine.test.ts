import { expect, test } from 'vitest'
import { machine, runCommand } from './machine.ts'

test('failed commands report stdout and stderr with their exit status', async () => {
  await expect(
    machine().sh("printf 'package configuration failed\\n'; printf 'dpkg exited\\n' >&2; exit 17"),
  ).rejects.toThrow('exited 17: package configuration failed\n\ndpkg exited')
})

test('successful commands return stdout after the output streams close', async () => {
  expect(await machine().sh("printf 'installed\\n'; printf 'warning\\n' >&2")).toBe('installed\n')
})

test('exec failures retain both streams in the rendered error and the exit status in its cause', async () => {
  const error = await runCommand('bash', [
    '-c',
    "printf 'handover stage failed\\n'; printf 'manager diagnostic\\n' >&2; exit 17",
  ]).catch((error: unknown) => error)
  expect(error).toBeInstanceOf(Error)
  expect((error as Error).message).toContain('exit status: 17')
  expect((error as Error).message).toContain('stdout:\nhandover stage failed\n')
  expect((error as Error).message).toContain('stderr:\nmanager diagnostic\n')
  expect((error as Error).cause).toMatchObject({ code: 17 })
})

test('exec success returns separate stdout and stderr', async () => {
  const result = await runCommand('bash', ['-c', "printf 'active'; printf 'warning' >&2"])
  expect(result.stdout).toBe('active')
  expect(result.stderr).toBe('warning')
})
