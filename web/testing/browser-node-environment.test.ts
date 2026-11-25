import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

import { expect, test, vi } from 'vitest'

import { nodeEnvironment } from '../e2e/node-environment.ts'

test('browser nodes cannot write inherited host HOME or XDG stores', () => {
  const root = mkdtempSync(join(tmpdir(), 'browser-node-environment-'))
  const names = [
    'HOME',
    'CLAUDE_CONFIG_DIR',
    'XDG_CONFIG_HOME',
    'XDG_DATA_HOME',
    'XDG_STATE_HOME',
    'XDG_CACHE_HOME',
    'DISTRIBUTED_SHARE_DIR',
    'OPENCODE_CONFIG_DIR',
  ]
  try {
    for (const name of names) {
      const dir = join(root, 'host', name)
      mkdirSync(dir, { recursive: true })
      writeFileSync(join(dir, 'sentinel'), 'host')
      vi.stubEnv(name, dir)
    }
    for (const name of ['OPENCODE_CONFIG', 'OPENCODE_CONFIG_CONTENT', 'OPENCODE_DB']) {
      vi.stubEnv(name, join(root, 'host', name))
    }
    vi.stubEnv('DISTRIBUTED_PROOF_CREDENTIAL', 'fixture-credential')
    const home = join(root, 'node')
    const path = join(root, 'fixture-bin')
    const env: NodeJS.ProcessEnv = { ...nodeEnvironment(home), PATH: path }
    for (const name of [
      'OPENCODE_CONFIG_DIR',
      'OPENCODE_CONFIG',
      'OPENCODE_CONFIG_CONTENT',
      'OPENCODE_DB',
    ]) {
      expect(env[name]).toBeUndefined()
    }
    expect(env).toMatchObject({
      HOME: home,
      PATH: path,
      CLAUDE_CONFIG_DIR: join(home, '.claude'),
      XDG_CONFIG_HOME: join(home, '.config'),
      XDG_DATA_HOME: join(home, 'data'),
      XDG_STATE_HOME: join(home, 'state'),
      XDG_CACHE_HOME: join(home, 'cache'),
      DISTRIBUTED_SHARE_DIR: resolve(import.meta.dirname, '../../bin/share/distributed'),
      DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR: join(home, '.config', 'opencode'),
      DISTRIBUTED_PROOF_CREDENTIAL: 'fixture-credential',
    })
    execFileSync(
      process.execPath,
      [
        '-e',
        `const fs = require('node:fs');
         const path = require('node:path');
         for (const name of ${JSON.stringify(names.filter((name) => name !== 'DISTRIBUTED_SHARE_DIR'))}) {
           if (!process.env[name]) continue;
           fs.mkdirSync(process.env[name], {recursive: true});
           fs.writeFileSync(path.join(process.env[name], 'sentinel'), 'child');
         }`,
      ],
      { env },
    )
    for (const name of names) {
      expect(readFileSync(join(root, 'host', name, 'sentinel'), 'utf8')).toBe('host')
      if (name !== 'DISTRIBUTED_SHARE_DIR' && env[name]) {
        expect(readFileSync(join(env[name] as string, 'sentinel'), 'utf8')).toBe('child')
      }
    }
  } finally {
    vi.unstubAllEnvs()
    rmSync(root, { recursive: true, force: true })
  }
})
