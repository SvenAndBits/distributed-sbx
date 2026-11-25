import { execFileSync, spawn } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, writeFileSync } from 'node:fs'
import type { IncomingMessage, ServerResponse } from 'node:http'
import { join } from 'node:path'

/** Real immutable Git objects behind the browser fixture's inaccessible GitLab boundary. */
export function gitlabSource(directory: string, deployment: string) {
  const root = join(directory, deployment)
  const work = join(root, 'work')
  mkdirSync(work, { recursive: true })
  const git = (...args: string[]) =>
    execFileSync('git', ['-C', work, ...args], { encoding: 'utf8' }).trim()
  git('init', '--initial-branch=main')
  git('config', 'user.name', 'Browser fixture')
  git('config', 'user.email', 'browser@example.test')
  const asset = Buffer.from(`Private GitLab asset from ${deployment}\n`)
  const oid = createHash('sha256').update(asset).digest('hex')
  writeFileSync(join(work, '.gitattributes'), '*.bin filter=lfs diff=lfs merge=lfs -text\n')
  writeFileSync(
    join(work, 'private.bin'),
    `version https://git-lfs.github.com/spec/v1\noid sha256:${oid}\nsize ${asset.length}\n`,
  )
  writeFileSync(join(work, 'schema.graphql'), `# ${deployment}\ntype Query { version: String }\n`)
  git('add', '.')
  git('commit', '-m', 'Initial schema')
  git('tag', 'main')
  git('checkout', '-b', 'release/next')
  writeFileSync(
    join(work, 'schema.graphql'),
    `# ${deployment}\ntype Query { version: String, health: Boolean }\n`,
  )
  git('add', '.')
  git('commit', '-m', 'Extend schema')
  git('tag', '-a', 'v2.4.0', '-m', 'Schema release')
  execFileSync('git', ['clone', '--bare', work, join(root, 'source.git')], { stdio: 'pipe' })
  return {
    serve(request: IncomingMessage, response: ServerResponse, suffix: string) {
      // LFS object tickets are separate from the account PAT used on batch.
      if (suffix === `/info/lfs/objects/${oid}`) {
        if (request.headers.authorization !== `Bearer object-${deployment}`) {
          response.writeHead(403).end('LFS object ticket required')
          return
        }
        response
          .writeHead(200, {
            'content-type': 'application/octet-stream',
            'content-length': asset.length,
          })
          .end(asset)
        return
      }
      // Git requests credentials only after the source's authentication challenge.
      if (request.headers.authorization === undefined) {
        response.writeHead(401, { 'www-authenticate': 'Basic realm="GitLab"' }).end()
        return
      }
      const encoded = request.headers.authorization?.replace(/^Basic /, '') ?? ''
      const token = Buffer.from(encoded, 'base64').toString().split(':').slice(1).join(':')
      // Fixture credential isolation: only this deployment's account PAT can acquire its source.
      const accepted =
        deployment === 'gitlab'
          ? ['fixture-personal', 'fixture-renamed'].includes(token)
          : token === 'fixture-work'
      if (!accepted) {
        response
          .writeHead(403, { 'content-type': 'text/plain' })
          .end('GitLab repository read denied')
        return
      }
      if (suffix === '/info/lfs/objects/batch') {
        let body = ''
        request.on('data', (chunk: Buffer) => {
          body += chunk.toString()
        })
        request.on('end', () => {
          const asked = JSON.parse(body) as { objects: { oid: string; size: number }[] }
          response.writeHead(200, { 'content-type': 'application/vnd.git-lfs+json' }).end(
            JSON.stringify({
              objects: asked.objects.map((object) =>
                object.oid === oid
                  ? {
                      oid,
                      size: asset.length,
                      actions: {
                        download: {
                          href: `https://${request.headers.host}/${deployment}/acme/payments-api.git/info/lfs/objects/${oid}`,
                          header: { Authorization: `Bearer object-${deployment}` },
                        },
                      },
                    }
                  : { ...object, error: { code: 404, message: 'LFS object not found' } },
              ),
            }),
          )
        })
        return
      }
      const url = new URL(request.url ?? '', 'https://localhost')
      const child = spawn('git', ['http-backend'], {
        env: {
          ...process.env,
          GIT_PROJECT_ROOT: root,
          GIT_HTTP_EXPORT_ALL: '1',
          GIT_CONFIG_GLOBAL: '/dev/null',
          GIT_CONFIG_SYSTEM: '/dev/null',
          PATH_INFO: `/source.git${suffix}`,
          QUERY_STRING: url.search.slice(1),
          REQUEST_METHOD: request.method,
          CONTENT_TYPE: request.headers['content-type'] ?? '',
          CONTENT_LENGTH: request.headers['content-length'] ?? '',
        },
        stdio: ['pipe', 'pipe', 'pipe'],
      })
      const chunks: Buffer[] = []
      const errors: Buffer[] = []
      child.stdout.on('data', (chunk: Buffer) => chunks.push(chunk))
      child.stderr.on('data', (chunk: Buffer) => errors.push(chunk))
      child.on('error', (error) => response.writeHead(500).end(error.message))
      child.on('close', (code) => {
        if (response.destroyed || response.writableEnded) return
        if (code !== 0) {
          response.writeHead(500).end(Buffer.concat(errors))
          return
        }
        const body = Buffer.concat(chunks)
        const separator = '\r\n\r\n'
        const boundary = body.indexOf(separator)
        if (boundary < 0) {
          response.writeHead(500).end('Git HTTP backend returned no headers')
          return
        }
        let status = 200
        const headers: Record<string, string> = {}
        for (const line of body.subarray(0, boundary).toString().split('\r\n')) {
          const colon = line.indexOf(':')
          const name = line.slice(0, colon).toLowerCase()
          const value = line.slice(colon + 1).trim()
          if (name === 'status') status = Number.parseInt(value, 10)
          else headers[name] = value
        }
        response.writeHead(status, headers).end(body.subarray(boundary + separator.length))
      })
      request.on('aborted', () => child.kill('SIGTERM'))
      response.on('close', () => {
        if (!response.writableEnded) child.kill('SIGTERM')
      })
      request.pipe(child.stdin)
    },
  }
}
