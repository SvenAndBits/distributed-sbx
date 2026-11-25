import { spawnSync } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import electronPath from 'electron'

if (process.platform !== 'darwin' && process.platform !== 'linux') {
  throw new Error(`the desktop app is not tested on ${process.platform}`)
}

// Resolve both executables before xvfb-run's Nix wrapper changes PATH.
const playwright = [
  fileURLToPath(import.meta.resolve('@playwright/test/cli')),
  'test',
  ...process.argv.slice(2),
]
const command = process.platform === 'darwin' ? process.execPath : 'xvfb-run'
const args =
  process.platform === 'darwin' ? playwright : ['--auto-servernum', process.execPath, ...playwright]
// Xvfb has no hardware Vulkan device. Use Electron's bundled software ICD;
// Chromium blocklists Mesa llvmpipe. This changes tests, not production drivers.
const env =
  process.platform === 'linux'
    ? {
        ...process.env,
        VK_DRIVER_FILES: path.join(path.dirname(electronPath), 'vk_swiftshader_icd.json'),
      }
    : process.env
const result = spawnSync(command, args, { stdio: 'inherit', env })
if (result.error !== undefined) throw result.error
process.exitCode = result.status ?? 1
