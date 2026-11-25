import { join, resolve } from 'node:path'

/** Native setup and discovery must use this node's files, not the runner's. */
export function nodeEnvironment(home: string): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {
    ...process.env,
    HOME: home,
    CLAUDE_CONFIG_DIR: join(home, '.claude'),
    XDG_CONFIG_HOME: join(home, '.config'),
    XDG_DATA_HOME: join(home, 'data'),
    XDG_STATE_HOME: join(home, 'state'),
    XDG_CACHE_HOME: join(home, 'cache'),
    DISTRIBUTED_SHARE_DIR: resolve(import.meta.dirname, '../../bin/share/distributed'),
    DISTRIBUTED_OPENCODE_INSTALL_CONFIG_DIR: join(home, '.config', 'opencode'),
  }
  // Native overrides bypass HOME/XDG, including the private service settings.
  delete env.OPENCODE_CONFIG_DIR
  delete env.OPENCODE_CONFIG
  delete env.OPENCODE_CONFIG_CONTENT
  delete env.OPENCODE_DB
  return env
}
