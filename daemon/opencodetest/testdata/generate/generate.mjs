// Development only. Reads a newly bootstrapped pinned service in a temporary
// HOME, never an operator database. Dumps DDL and schema migration rows only.
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { execFileSync, spawn } from 'node:child_process'
import { DatabaseSync } from 'node:sqlite'

// Caller validation: resolve the provisioned binary before creating fixture state.
if (!process.env.OPENCODE_V2_BINARY) {
  throw new Error('OPENCODE_V2_BINARY must name the pinned standalone CLI; run make opencode-fixtures')
}
const binary = path.resolve(process.env.OPENCODE_V2_BINARY)
// Caller validation: never label a fixture from a different CLI as the pinned release.
const version = execFileSync(binary, ['--version'], { encoding: 'utf8' }).trim()
if (version !== 'opencode v2.2.6') throw new Error(`Expected OpenCode 2.2.6; received ${version}`)
const output = path.resolve('../..')
await mkdir(output, { recursive: true })
const home = await mkdtemp(path.join(tmpdir(), 'distributed-schema-only-'))
const command = spawn(binary, ['serve', '--service', '--hostname', '127.0.0.1', '--port', '0'], {
  env: {
    PATH: process.env.PATH,
    HOME: home,
    XDG_DATA_HOME: path.join(home, 'data'),
    XDG_STATE_HOME: path.join(home, 'state'),
    XDG_CONFIG_HOME: path.join(home, 'config'),
    XDG_CACHE_HOME: path.join(home, 'cache'),
    OPENCODE_DISABLE_MODELS_FETCH: '1',
  },
  cwd: home,
})
try {
  await new Promise((resolve, reject) => {
    let text = ''
    const timeout = setTimeout(
      () => reject(new Error('Native schema fixture did not start')),
      45000,
    )
    const read = (chunk) => {
      text += chunk
      if (/http:\/\/127\.0\.0\.1:\d+/.test(text)) {
        clearTimeout(timeout)
        resolve()
      }
    }
    command.stdout.on('data', read)
    command.stderr.on('data', read)
    command.once('exit', (code) => {
      clearTimeout(timeout)
      reject(new Error(`Native fixture exited ${code}: ${text}`))
    })
  })
  const db = new DatabaseSync(path.join(home, 'data', 'opencode', 'opencode.db'), {
    readOnly: true,
  })
  try {
    let sql =
      '-- Schema-only fixture: OpenCode standalone CLI 2.2.6, SHA dc2ffcf8bf26f9e669b6aa22b95f50e12be15e06.\n-- No session, project, credential, KV or event data is exported.\n'
    const definitions = db
      .prepare(
        "SELECT type,name,sql FROM sqlite_schema WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END,name",
      )
      .all()
    for (const row of definitions) sql += `${row.sql};\n`
    const journals = definitions.filter((row) => row.type === 'table' && /migration/.test(row.name))
    for (const journal of journals) {
      for (const row of db.prepare(`SELECT * FROM "${journal.name}"`).all()) {
        const quote = (value) =>
          value === null
            ? 'NULL'
            : typeof value === 'number'
              ? String(value)
              : `'${String(value).replaceAll("'", "''")}'`
        sql += `INSERT INTO "${journal.name}" (${Object.keys(row)
          .map((key) => `"${key}"`)
          .join(',')}) VALUES (${Object.values(row).map(quote).join(',')});\n`
      }
    }
    await writeFile(path.join(output, 'opencode-2.2.6-schema.sql'), sql)
  } finally {
    db.close()
  }
} finally {
  command.kill('SIGTERM')
  await new Promise((resolve) => command.once('exit', resolve))
  await rm(home, { recursive: true, force: true })
}
