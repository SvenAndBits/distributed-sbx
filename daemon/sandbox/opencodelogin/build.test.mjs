import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdtemp, readdir, readFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'

// The guest installs this bundle and nothing else, so it must carry the
// brokered Anthropic login alone: the bundle calls no node API, reads no
// mounts and registers no tools or RPC methods.
test('login plugin bundle holds only the guest login', async (t) => {
  const root = await mkdtemp(join(tmpdir(), 'distributed-login-plugin-build-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const output = join(root, 'bundle')
  const result = spawnSync(process.execPath, ['build.mjs', output], {
    cwd: import.meta.dirname,
    env: { PATH: root, HOME: root },
    encoding: 'utf8',
  })
  assert.ifError(result.error)
  assert.equal(result.status, 0, result.stderr)
  assert.deepEqual((await readdir(output)).sort(), [
    'THIRD_PARTY_NOTICES.txt',
    'index.js',
    'package.json',
  ])
  const manifest = JSON.parse(await readFile(join(output, 'package.json'), 'utf8'))
  assert.equal(manifest.name, '@distributed/opencode-login')
  assert.deepEqual(manifest.exports, { '.': './index.js' })

  // The notices name what esbuild inlined, with each package's licence text,
  // and not the OpenCode runtime the guest supplies.
  const notices = await readFile(join(output, 'THIRD_PARTY_NOTICES.txt'), 'utf8')
  for (const name of ['@ex-machina/opencode-anthropic-auth', 'zod']) {
    assert.match(notices, new RegExp(`^${name}@\\S+\\nLicense: MIT\\n\\n--- LICENSE ---\\n`, 'm'))
  }
  assert.doesNotMatch(notices, /^@opencode\/plugin@/m)

  const bundle = await readFile(join(output, 'index.js'), 'utf8')
  assert.match(bundle, /id: "distributed-login"/)
  assert.match(bundle, /Claude Pro\/Max \(Distributed sandbox\)/)
  for (const entry of [
    // Node API calls, their credential and shell event reporting.
    /\/session\//,
    /DISTRIBUTED_TOKEN/,
    /shell\.exited/,
    // Mount access.
    /external_directory/,
    /withinMounts/,
    // Tool and RPC registrations.
    /set_session_label/,
    /distributed\.binding/,
  ]) {
    assert.doesNotMatch(bundle, entry)
  }
})
