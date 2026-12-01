import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
// From vitest rather than vite, because one config describes both the bundle and
// the tests that run against the same module graph.
import { defineConfig } from 'vitest/config'

import manifest from './package.json' with { type: 'json' }
import { pdfjsAssetLicences, pdfjsAssets } from './vite/pdfjs-assets.ts'
import { terminalPalette } from './vite/terminal-palette.ts'
import { thirdPartyNoticesFile } from './vite/third-party-notices.ts'

/**
 * The hub's web app.
 *
 * It is a static bundle with no build-time knowledge of where its hub is. The
 * same files serve a hub on localhost, a hub behind a company proxy, and a hub
 * in a desktop shell; which one is said at runtime, by the operator.
 *
 * `base` is relative so the bundle works from a subdirectory as happily as from
 * a root, behind a proxy that mounts it under a path.
 */
/**
 * What this bundle says it is, in the header and nowhere else.
 *
 * `VERSION` is what the Makefile computes from the tag and stamps into both
 * daemons; a bundle built through `make` therefore carries the same string the
 * hub it will talk to carries, which is what makes comparing them mean
 * anything. Built any other way — `pnpm build`, `pnpm dev`, a fresh clone — it
 * falls back to the manifest, which knope keeps on the released version. Those
 * two disagree in a working tree ahead of a tag, and that is correct: such a
 * bundle really is not the release.
 */
// `||` rather than `??`: an empty `VERSION` in the environment is a caller
// that has no version, not a caller asking for the empty one.
const version = process.env.VERSION || manifest.version

export default defineConfig({
  base: './',
  define: { __VERSION__: JSON.stringify(version) },
  plugins: [
    terminalPalette(),
    react(),
    tailwindcss(),
    pdfjsAssets(),
    thirdPartyNoticesFile({
      title: 'the Distributed hub',
      // json-schema-library's dependency; its package.json has no `license`
      // field and its LICENSE file is the MIT licence.
      declared: { 'valid-url': 'MIT' },
      // The Tailwind plugin writes its preflight and utilities into the
      // stylesheet without adding tailwindcss's files to the module graph.
      packages: ['tailwindcss'],
      // The fonts and icons are copied into the source tree, not imported from
      // a package, so their licences are listed here.
      assets: [
        { name: 'Public Sans', licence: 'OFL-1.1', file: 'src/fonts/LICENSE-public-sans' },
        { name: 'JetBrains Mono', licence: 'OFL-1.1', file: 'src/fonts/LICENSE-jetbrains-mono' },
        {
          name: 'CaskaydiaMono Nerd Font',
          licence: 'OFL-1.1',
          file: 'src/fonts/LICENSE-caskaydia-mono-nf',
        },
        {
          name: 'Mononoki Nerd Font',
          licence: 'OFL-1.1',
          file: 'src/fonts/LICENSE-mononoki-nerd-font',
        },
        {
          name: 'Nerd Fonts glyph sets in CaskaydiaMono Nerd Font and Mononoki Nerd Font',
          licence: 'MIT, OFL-1.1, CC-BY-4.0, Apache-2.0, Unlicense',
          file: 'src/fonts/LICENSE-nerd-fonts-glyphs',
        },
        { name: 'Lucide', licence: 'ISC AND MIT', file: 'src/ui/LICENSE.lucide' },
        { name: 'Material Icon Theme', licence: 'MIT', file: 'src/ui/file-icons/LICENSE' },
        { name: 'lucide-animated', licence: 'MIT', file: 'public/lucide-animated-LICENSE.txt' },
        // pdfjsAssets copies these from pdfjs-dist beside the bundle.
        ...pdfjsAssetLicences(),
      ],
    }),
  ],
  // The terminal palette is one file read by two languages, and it lives with
  // the other things the node and the hub have to agree on exactly. The bundler
  // reads it at build time wherever it is; the dev server refuses to serve
  // anything above its root unless told: only the palette and the packaged
  // guides — the repository above it holds an operator's secrets, and `/@fs/`
  // would serve every one of them.
  server: {
    fs: {
      allow: [
        '.',
        '../protocol/terminal-palette.json',
        '../docs/vault-configuration.md',
        '../docs/provider-login-recovery.md',
        // Vite checks both the source path and the raw-import ID against this list.
        '../docs/vault-configuration.md?raw',
        '../docs/provider-login-recovery.md?raw',
      ],
    },
  },
  test: {
    // Node, because everything under test here runs against a real socket or a
    // real server rather than against a document. A test that needs a DOM says
    // so with `@vitest-environment jsdom` at the top of the file; making it the
    // default would put jsdom's Event class in front of Node's WebSocket, which
    // is a fight neither of them wins.
    environment: 'node',
    // `testing/` is the checks that are not about the app's own modules — the
    // terminal fidelity comparison, which is about xterm agreeing with the
    // daemon's emulator and would be in the way sitting inside `src`. `e2e/`
    // is the suites that start real daemons and drive them with the app's own
    // client; they are slow, and they are still `make test`, because a wiring
    // failure nobody runs the test for is a wiring failure that ships.
    // The VM helpers' credential redaction and command diagnostics run on every
    // pull request. The remaining `e2e-vm/` tests install packages on a throwaway
    // machine and may need credentials and a hypervisor.
    include: [
      'src/**/*.test.ts',
      'src/**/*.test.tsx',
      'testing/**/*.test.ts',
      'e2e/**/*.test.ts',
      'e2e-vm/secrets.test.ts',
      'e2e-vm/machine.test.ts',
    ],
    // A hub, two nodes and a Go build apiece: generous, and each assertion
    // inside still waits with a deadline of its own.
    testTimeout: 60_000,
    hookTimeout: 120_000,
  },
})
