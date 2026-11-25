import path from 'node:path'

import { FuseV1Options, FuseVersion, flipFuses } from '@electron/fuses'

export const fuseConfig = {
  version: FuseVersion.V1,
  [FuseV1Options.RunAsNode]: false,
  // Electron's macOS cookie encryption needs a stable signed identity, and the
  // ad-hoc signature this package carries is not one — it is reissued on every
  // build, so anything sealed to it is unreadable after the next one.
  [FuseV1Options.EnableCookieEncryption]: process.platform !== 'darwin',
  [FuseV1Options.EnableNodeOptionsEnvironmentVariable]: false,
  [FuseV1Options.EnableNodeCliInspectArguments]: false,
  [FuseV1Options.EnableEmbeddedAsarIntegrityValidation]: true,
  [FuseV1Options.OnlyLoadAppFromAsar]: true,
  [FuseV1Options.GrantFileProtocolExtraPrivileges]: false,
}

export default async function harden(context) {
  const executable =
    context.electronPlatformName === 'darwin'
      ? path.join(
          context.appOutDir,
          `${context.packager.appInfo.productFilename}.app`,
          'Contents',
          'MacOS',
          context.packager.appInfo.productFilename,
        )
      : path.join(context.appOutDir, 'distributed-app')

  // Flipping a fuse rewrites bytes inside the Electron Framework binary, which
  // invalidates the ad-hoc signature Electron's prebuilt framework ships with.
  // Nothing else re-signs it — `identity` is null, so electron-builder skips
  // signing entirely — and macOS kills the process on the first page-in of the
  // page the fuse wire lives in, which is the page `IsRunAsNodeEnabled()` reads
  // before anything else runs. `resetAdHocDarwinSignature` re-seals the bundle
  // with `codesign --sign - --deep`; it does nothing off a `.app` path, so the
  // Linux executable above is unaffected. It belongs here rather than in
  // `fuseConfig`, which `package.mjs` reads back as a list of fuses to check
  // against the packaged binary — a flag in there is a fuse that does not exist.
  await flipFuses(executable, { ...fuseConfig, resetAdHocDarwinSignature: true })
}
