import { readFile, rename, writeFile } from 'node:fs/promises'

import {
  emptyProfiles,
  type ProfileState,
  parseProfiles,
  serializeProfiles,
  validateProfiles,
} from './profiles.js'

/**
 * `profiles.json` under the app's user data. The in-memory state is
 * authoritative: a write replaces it at once and reaches the disk in call
 * order, so a later write never lands under an earlier one.
 */
export class ProfileStore {
  private current: ProfileState
  private queue: Promise<void> = Promise.resolve()
  private readonly listeners = new Set<(state: ProfileState) => void>()

  private constructor(
    private readonly file: string,
    state: ProfileState,
  ) {
    this.current = state
  }

  /**
   * A missing file is an install with no profiles. A file that does not parse
   * or validate is refused, never replaced with an empty store: it holds the
   * operator's hubs.
   */
  static async load(file: string): Promise<ProfileStore> {
    let text: string
    try {
      text = await readFile(file, 'utf8')
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') {
        return new ProfileStore(file, emptyProfiles)
      }
      throw error
    }
    return new ProfileStore(file, parseProfiles(text))
  }

  get state(): ProfileState {
    return this.current
  }

  /** Refuses a state that fails validation before anything changes, in memory or on disk. */
  write(next: ProfileState): Promise<void> {
    const state = validateProfiles(next)
    const text = serializeProfiles(state)
    this.current = state
    const temporary = `${this.file}.tmp`
    const written = this.queue.then(async () => {
      await writeFile(temporary, text, { mode: 0o600 })
      await rename(temporary, this.file)
    })
    // A failed write must not stop the writes after it; its caller hears the failure.
    this.queue = written.catch(() => {})
    for (const listener of this.listeners) listener(state)
    return written
  }

  onChange(listener: (state: ProfileState) => void): () => void {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }
}
