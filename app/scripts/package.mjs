import { spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, readdirSync, readFileSync, rmdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { FuseState, getCurrentFuseWire } from '@electron/fuses'
import manifest from '../package.json' with { type: 'json' }
import { fuseConfig } from './fuses.mjs'
import { verifyLinuxProtocol, verifyMacProtocol } from './protocol-metadata.mjs'

const version = process.env.VERSION
if (version === undefined || version === '') throw new Error('VERSION is set by the Makefile')
if (process.platform !== 'darwin' && process.platform !== 'linux') {
  throw new Error(`the desktop app is not packaged for ${process.platform}`)
}

const platform = process.platform === 'darwin' ? ['--mac', 'dmg'] : ['--linux', 'deb']
const result = spawnSync(
  'electron-builder',
  [...platform, `--config.extraMetadata.version=${version}`, '--publish=never'],
  { stdio: 'inherit' },
)
if (result.error !== undefined) throw result.error
if (result.status !== 0) process.exit(result.status ?? 1)

// The signature of a bundle that nobody signed on purpose. Electron's prebuilt
// binaries are ad-hoc signed, the fuse flip in `fuses.mjs` rewrites bytes inside
// them, and macOS kills a process whose pages no longer match its signature —
// with a crash that says CODESIGNING, Invalid Page. `--deep --strict` is what
// tells the two apart, and launching the app is not: 6.3.0 launched here and was
// killed on the machines it was installed on.
function verifySignature(app) {
  const verify = spawnSync('codesign', ['--verify', '--deep', '--strict', '--verbose=2', app], {
    stdio: 'inherit',
  })
  if (verify.error !== undefined) throw verify.error
  if (verify.status !== 0) throw new Error(`${app} is not validly signed`)
}

// The licence material the app has to carry: Electron's and Chromium's own,
// which electron-builder copies from Electron's release, and the hub bundle's
// third-party notices with the font and icon licences in them, and the notices
// of the npm packages in app.asar, and the app's own licence, LICENSE. `top`
// holds Electron's files, `resources` the app's resources.
function verifyLicences(top, resources) {
  const licence = path.join(resources, 'LICENSE')
  if (
    !existsSync(licence) ||
    !readFileSync(licence, 'utf8').includes('GNU AFFERO GENERAL PUBLIC LICENSE')
  )
    throw new Error('the packaged app has no LICENSE with the AGPL-3.0 text')
  for (const file of ['LICENSE.electron.txt', 'LICENSES.chromium.html']) {
    if (!existsSync(path.join(top, file))) throw new Error(`the packaged app has no ${file}`)
  }
  const notices = path.join(resources, 'dist', 'THIRD_PARTY_NOTICES.txt')
  if (!existsSync(notices)) throw new Error('the packaged app has no dist/THIRD_PARTY_NOTICES.txt')
  const text = readFileSync(notices, 'utf8')
  for (const name of ['Public Sans', 'Nerd Fonts glyph sets', 'Lucide', 'Material Icon Theme']) {
    if (!text.includes(`\n${name}`)) throw new Error(`the packaged app's notices omit ${name}`)
  }
  const appNotices = path.join(resources, 'THIRD_PARTY_NOTICES.txt')
  if (!existsSync(appNotices)) throw new Error('the packaged app has no THIRD_PARTY_NOTICES.txt')
  const appText = readFileSync(appNotices, 'utf8')
  for (const name of Object.keys(manifest.dependencies)) {
    if (!appText.includes(`\n${name}@`))
      throw new Error(`the packaged app's THIRD_PARTY_NOTICES.txt omits ${name}`)
  }
}

// The .dmg is what the cask installs, and this is the only place it is opened
// before a release. The app inside it is a copy of the one checked above, so
// this covers the packaging step rather than a second, different bundle.
function verifyDiskImage(dmg) {
  const mount = mkdtempSync(path.join(tmpdir(), 'distributed-dmg-'))
  const attach = spawnSync(
    'hdiutil',
    ['attach', dmg, '-nobrowse', '-readonly', '-mountpoint', mount],
    { stdio: 'inherit' },
  )
  if (attach.error !== undefined) throw attach.error
  if (attach.status !== 0) throw new Error(`${dmg} did not mount`)
  try {
    verifySignature(path.join(mount, 'Distributed.app'))
    verifyMacProtocol(path.join(mount, 'Distributed.app'))
    const resources = path.join(mount, 'Distributed.app', 'Contents', 'Resources')
    verifyLicences(resources, resources)
  } finally {
    const detach = spawnSync('hdiutil', ['detach', mount], { stdio: 'inherit' })
    if (detach.status === 0) rmdirSync(mount)
  }
}

let executable
if (process.platform === 'darwin') {
  const bundle = `out/${process.arch === 'arm64' ? 'mac-arm64' : 'mac'}/Distributed.app`
  verifySignature(bundle)
  verifyMacProtocol(bundle)
  verifyLicences(`${bundle}/Contents/Resources`, `${bundle}/Contents/Resources`)

  const images = readdirSync('out').filter((entry) => entry.endsWith('.dmg'))
  if (images.length !== 1) {
    throw new Error(
      `expected one .dmg under out, found ${images.length} — remove app/out and build again`,
    )
  }
  verifyDiskImage(path.join('out', images[0]))

  executable = `${bundle}/Contents/MacOS/Distributed`
} else {
  const debArch = process.arch === 'arm64' ? 'arm64' : 'amd64'
  const extract = spawnSync(
    'dpkg-deb',
    ['--extract', `out/distributed-app_${version}_${debArch}.deb`, 'out/deb-test'],
    { stdio: 'inherit' },
  )
  if (extract.error !== undefined) throw extract.error
  if (extract.status !== 0) process.exit(extract.status ?? 1)
  executable = 'out/deb-test/opt/Distributed/distributed-app'
  verifyLinuxProtocol('out/deb-test')
  verifyLicences('out/deb-test/opt/Distributed', 'out/deb-test/opt/Distributed/resources')
}

const fuseWire = await getCurrentFuseWire(executable)
for (const [fuse, enabled] of Object.entries(fuseConfig)) {
  if (fuse === 'version') continue
  const expected = enabled ? FuseState.ENABLE : FuseState.DISABLE
  if (fuseWire[fuse] !== expected) throw new Error(`the packaged app has the wrong fuse ${fuse}`)
}

// The packaged app is driven on Linux, where a display costs an `xvfb-run`.
//
// Not on macOS. The Mac that packages it is a CI runner with no window server
// — there is no xvfb for macOS, only a logged-in session — and the shell's
// behaviour is not what a second platform proves: the same spec runs on Linux
// on every pull request, packaged and unpackaged. What is genuinely
// macOS-specific is checked above and needs no display: the bundle's signature,
// URL types, the copy inside the .dmg, and the fuse wire. Launch Services' actual
// cold/warm dispatch still needs an operator's prerelease on a logged-in Mac.
if (process.platform === 'darwin') {
  process.stdout.write(`${executable} is signed, mounted and fused; not launched\n`)
} else {
  const test = spawnSync(
    'xvfb-run',
    // The Nix xvfb-run wrapper cannot resolve pnpm's local CLI from PATH.
    [
      '--auto-servernum',
      process.execPath,
      fileURLToPath(import.meta.resolve('@playwright/test/cli')),
      'test',
      '--config=playwright.packaged.config.mjs',
    ],
    {
      stdio: 'inherit',
      env: {
        ...process.env,
        DISTRIBUTED_APP_EXECUTABLE: executable,
        // Select the extracted package's real software Vulkan driver for Xvfb,
        // rather than the system's Chromium-blocklisted Mesa llvmpipe driver.
        VK_DRIVER_FILES: path.resolve(path.dirname(executable), 'vk_swiftshader_icd.json'),
      },
    },
  )
  if (test.error !== undefined) throw test.error
  process.exitCode = test.status ?? 1
}
