import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import test from 'node:test'

import { ProfileStore } from '../build/profile-store.js'
import {
  activateProfile,
  addProfile,
  adoptProfile,
  emptyProfiles,
  parseProfiles,
  removeProfile,
  reserveProfile,
  serializeProfiles,
  updateProfile,
  validateProfiles,
} from '../build/profiles.js'

const home = { host: 'hub-3fa9c2d1', url: 'https://reparium.eu', alias: 'Home', color: 'rose' }
const work = { host: 'hub-00ff00aa', url: 'http://10.0.0.5:8443', alias: 'Work', color: 'blue' }
const stored = { active: home.host, profiles: [home, work] }

const bytes =
  (...values) =>
  () =>
    Uint8Array.from(values)

function withProfile(change) {
  return { active: null, profiles: [{ ...home, ...change }] }
}

test('a profile document survives a round trip', () => {
  const text = serializeProfiles(stored)
  assert.deepEqual(parseProfiles(text), stored)
  assert.equal(text.endsWith('\n'), true)
  assert.deepEqual(parseProfiles('{"active":null,"profiles":[]}'), emptyProfiles)
})

test('refuses a document that does not hold valid profiles', () => {
  const refusals = [
    [() => parseProfiles('{'), /not valid JSON/],
    [() => validateProfiles([]), /must be an object/],
    [() => validateProfiles({ active: null }), /must be a list/],
    [() => validateProfiles({ active: 3, profiles: [] }), /host or null/],
    [() => validateProfiles(withProfile({ host: 'hub-XYZ' })), /hub-<8 hex digits>/],
    [() => validateProfiles(withProfile({ host: 'hub-0A1B2C3D' })), /hub-<8 hex digits>/],
    [() => validateProfiles(withProfile({ host: 'other' })), /hub-<8 hex digits>/],
    [() => validateProfiles(withProfile({ color: 'green' })), /colour must be one of/],
    [() => validateProfiles(withProfile({ alias: '   ' })), /alias is required/],
    [() => validateProfiles(withProfile({ alias: 'x'.repeat(41) })), /at most 40 characters/],
    [() => validateProfiles(withProfile({ alias: 'Ho\u0007me' })), /control characters/],
    [() => validateProfiles(withProfile({ url: 'ftp://reparium.eu' })), /http or https/],
    [() => validateProfiles(withProfile({ url: 'reparium.eu' })), /not a URL/],
    [
      () => validateProfiles({ active: null, profiles: [home, { ...work, host: home.host }] }),
      /used twice/,
    ],
    [
      () =>
        validateProfiles({
          active: null,
          profiles: [home, { ...work, url: 'https://reparium.eu/other/path' }],
        }),
      /https:\/\/reparium.eu already exists/,
    ],
    [
      () => validateProfiles({ active: null, profiles: [home, { ...work, alias: home.alias }] }),
      /named Home already exists/,
    ],
    [() => validateProfiles({ active: 'hub-12345678', profiles: [home] }), /not in the list/],
  ]
  for (const [refused, message] of refusals) assert.throws(refused, message)
})

test('accepts a 40-character alias, trimmed, and one hostname on two ports', () => {
  const alias = 'é'.repeat(40)
  const state = validateProfiles({
    active: null,
    profiles: [
      { ...home, alias: `  ${alias} ` },
      { ...work, url: 'https://reparium.eu:8443' },
    ],
  })
  assert.equal(state.profiles[0].alias, alias)
  assert.equal(state.profiles[1].url, 'https://reparium.eu:8443')
})

test('a reservation mints a host and is checked but not stored', () => {
  const input = { url: 'https://other.example', alias: 'Other', color: 'sand' }
  const reserved = reserveProfile(stored, [], input, bytes(0x0a, 0x1b, 0x2c, 0x3d))
  assert.deepEqual(reserved, { host: 'hub-0a1b2c3d', ...input })
  assert.deepEqual(stored.profiles, [home, work])

  assert.throws(
    () => reserveProfile(stored, [], { ...input, url: 'https://reparium.eu/' }, bytes(1, 2, 3, 4)),
    /already exists/,
  )
  assert.throws(
    () => reserveProfile(stored, [reserved], { ...input, alias: 'Else' }, bytes(1, 2, 3, 4)),
    /already exists/,
  )
  assert.throws(
    () => reserveProfile(stored, [], input, bytes(0x3f, 0xa9, 0xc2, 0xd1)),
    /used twice/,
  )

  const committed = addProfile(stored, reserved)
  assert.equal(committed.active, home.host)
  assert.deepEqual(committed.profiles, [home, work, reserved])
  assert.equal(activateProfile(committed, reserved.host).active, reserved.host)
  assert.throws(() => activateProfile(committed, 'hub-12345678'), /not in the list/)
})

test('adopts the existing hub only into an empty store, at the bootstrap host', () => {
  const input = { url: 'https://reparium.eu', alias: 'reparium.eu', color: 'blue' }
  assert.deepEqual(adoptProfile(emptyProfiles, input), {
    active: 'distributed',
    profiles: [{ host: 'distributed', ...input }],
  })
  assert.throws(() => adoptProfile(stored, input), /only while no profile exists/)
  assert.throws(() => adoptProfile(emptyProfiles, { ...input, url: 'not a url' }), /not a URL/)
})

test('updates alias and colour, with the same validation', () => {
  const renamed = updateProfile(stored, { host: work.host, alias: ' Office ' })
  assert.deepEqual(renamed.profiles[1], { ...work, alias: 'Office' })
  const recoloured = updateProfile(stored, { host: work.host, color: 'violet' })
  assert.deepEqual(recoloured.profiles[1], { ...work, color: 'violet' })
  assert.throws(() => updateProfile(stored, { host: work.host, alias: '' }), /alias is required/)
  assert.throws(() => updateProfile(stored, { host: work.host, color: 'pink' }), /colour/)
  assert.throws(() => updateProfile(stored, { host: 'hub-12345678', alias: 'x' }), /no profile/)
})

test('removes the active profile only when it is the sole one', () => {
  assert.throws(() => removeProfile(stored, home.host), /switch to another hub/)
  assert.deepEqual(removeProfile(stored, work.host), { active: home.host, profiles: [home] })
  assert.deepEqual(removeProfile({ active: home.host, profiles: [home] }, home.host), emptyProfiles)
  assert.throws(() => removeProfile(stored, 'hub-12345678'), /no profile/)
})

test('a failed commit rolls back to the store it started from', () => {
  // The commit's rollback: the written record is removed while `active` still
  // names the profile the window showed before, or nothing.
  const reserved = reserveProfile(
    stored,
    [],
    { url: 'https://third.example', alias: 'Third', color: 'sand' },
    bytes(1, 2, 3, 4),
  )
  assert.deepEqual(removeProfile(addProfile(stored, reserved), reserved.host), stored)
  assert.deepEqual(removeProfile(addProfile(emptyProfiles, reserved), reserved.host), emptyProfiles)
})

test('the store reads a missing file as empty and writes atomically in order', async (t) => {
  const directory = await mkdtemp(path.join(tmpdir(), 'distributed-profiles-'))
  t.after(() => rm(directory, { recursive: true, force: true }))
  const file = path.join(directory, 'profiles.json')

  const store = await ProfileStore.load(file)
  assert.deepEqual(store.state, emptyProfiles)
  const heard = []
  const stop = store.onChange((state) => heard.push(state))

  const first = store.write({ active: null, profiles: [home] })
  const second = store.write(updateProfile(store.state, { host: home.host, color: 'sand' }))
  assert.equal(store.state.profiles[0].color, 'sand')
  await Promise.all([first, second])
  assert.deepEqual(parseProfiles(await readFile(file, 'utf8')), {
    active: null,
    profiles: [{ ...home, color: 'sand' }],
  })
  assert.equal((await stat(file)).mode & 0o777, 0o600)
  await assert.rejects(stat(`${file}.tmp`), { code: 'ENOENT' })
  assert.equal(heard.length, 2)

  assert.throws(() => store.write({ active: 'hub-12345678', profiles: [] }), /not in the list/)
  assert.equal(store.state.profiles.length, 1)
  stop()

  assert.deepEqual((await ProfileStore.load(file)).state, store.state)
})

test('the store refuses a file that does not parse, rather than starting empty', async (t) => {
  const directory = await mkdtemp(path.join(tmpdir(), 'distributed-profiles-'))
  t.after(() => rm(directory, { recursive: true, force: true }))
  const file = path.join(directory, 'profiles.json')
  await writeFile(file, '{"active":null,"profiles":[{"host":"other"}]}')
  await assert.rejects(ProfileStore.load(file), /hub-<8 hex digits>/)
  await writeFile(file, 'not json')
  await assert.rejects(ProfileStore.load(file), /not valid JSON/)
})
