import { writeFileSync } from 'node:fs'
import { NOTICES_FILE, thirdPartyNotices } from '../../web/vite/third-party-notices.ts'
import manifest from '../package.json' with { type: 'json' }

// The npm packages the main process loads from app.asar. The hub's notices in
// dist/ cover only the hub bundle. The dependencies are listed directly: none
// of them has dependencies of its own.
writeFileSync(
  new URL(`../build/${NOTICES_FILE}`, import.meta.url),
  thirdPartyNotices({
    title: 'the Distributed desktop app',
    modules: [],
    packages: Object.keys(manifest.dependencies),
  }),
)
