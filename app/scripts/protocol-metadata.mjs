import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import path from 'node:path'

export function verifyLinuxProtocol(root) {
  const desktop = readFileSync(
    path.join(root, 'usr/share/applications/distributed-app.desktop'),
    'utf8',
  )
  assert.match(desktop, /^MimeType=.*x-scheme-handler\/distributed;/m)
  assert.match(desktop, /^Exec=.*\/distributed-app .*%U$/m)
  return desktop
}

export function verifyMacProtocol(bundle) {
  const result = spawnSync(
    'plutil',
    ['-extract', 'CFBundleURLTypes', 'json', '-o', '-', path.join(bundle, 'Contents/Info.plist')],
    { encoding: 'utf8' },
  )
  if (result.error) throw result.error
  assert.equal(result.status, 0, result.stderr)
  const types = JSON.parse(result.stdout)
  assert.deepEqual(
    types.flatMap((entry) => entry.CFBundleURLSchemes),
    ['distributed'],
  )
}
