import type { Fixture } from './setup.ts'

/**
 * How a worker finds its fleet.
 *
 * Global setup starts one fleet per worker and publishes each under its
 * worker's parallel index. A worker then takes its own under the unsuffixed
 * names every spec reads — at module scope, many of them, which is why this
 * runs from the config: Playwright loads the config in each worker before any
 * test file. Parallel indices are never shared by two running workers, so a
 * test owns a whole fleet for as long as it runs.
 */

const NAMES: Record<keyof Fixture, string> = {
  certificateSpki: 'DISTRIBUTED_BROWSER_CERTIFICATE_SPKI',
  gitlab: 'DISTRIBUTED_BROWSER_GITLAB',
  app: 'DISTRIBUTED_BROWSER_APP',
  loopbackApp: 'DISTRIBUTED_BROWSER_LOOPBACK_APP',
  loopbackHub: 'DISTRIBUTED_BROWSER_LOOPBACK_HUB',
  hub: 'DISTRIBUTED_BROWSER_HUB',
  token: 'DISTRIBUTED_BROWSER_TOKEN',
  cwd: 'DISTRIBUTED_BROWSER_CWD',
  projectDir: 'DISTRIBUTED_BROWSER_PROJECT_DIR',
  githubProjectDir: 'DISTRIBUTED_BROWSER_GITHUB_PROJECT_DIR',
  password: 'DISTRIBUTED_BROWSER_PASSWORD',
  nodeControl: 'DISTRIBUTED_BROWSER_NODE_CONTROL',
  nowhere: 'DISTRIBUTED_BROWSER_NOWHERE',
}

const keys = Object.keys(NAMES) as (keyof Fixture)[]

/** Puts a fleet's addresses where the worker with this parallel index finds them. */
export function publishFleet(index: number, fixture: Fixture): void {
  for (const key of keys) process.env[`${NAMES[key]}_${index}`] = fixture[key]
}

/** Takes this worker's fleet under the names the specs read. */
export function adoptFleet(): void {
  const index = process.env.TEST_PARALLEL_INDEX
  // The runner process loads the config too, and owns every fleet rather
  // than one: only a worker has an index.
  if (index === undefined) return
  for (const key of keys) {
    const value = process.env[`${NAMES[key]}_${index}`]
    // Defends exclusivity: a worker without a fleet of its own must not run
    // against another worker's account-wide state.
    if (value === undefined) throw new Error(`No browser fleet was started for worker ${index}`)
    process.env[NAMES[key]] = value
  }
}
