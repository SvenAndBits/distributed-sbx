import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { createServer } from 'node:http'

const createdAt = '2026-09-22T10:00:00Z'
/** hubd's per-response node read bound for a sandbox file without a strong ETag. */
const nodeChunk = 512 * 1024

/**
 * @param {false | 'movie' | 'pdf'} media The one file in the workspace, served through a media link.
 */
export async function topicBrowserFixture(media = false) {
  const served = media
    ? {
        movie: {
          name: 'movie.webm',
          type: 'video/webm',
          testdata: 'matroska/vp9-opus.webm',
          details: {
            kind: 'video',
            status: 'ready',
            format: 'webm',
            media: {
              streams: [
                { kind: 'video', codec: 'vp9' },
                { kind: 'audio', codec: 'opus' },
              ],
            },
          },
        },
        pdf: {
          name: 'text.pdf',
          type: 'application/pdf',
          testdata: 'text.pdf',
          details: {
            kind: 'document',
            status: 'ready',
            format: 'pdf',
            document: { version: '1.4' },
          },
        },
      }[media]
    : undefined
  const file = served
    ? await readFile(new URL(`../../../filedetails/testdata/${served.testdata}`, import.meta.url))
    : undefined
  const requests = []
  const mediaReads = []
  const unexpected = []
  const projects = [
    {
      projectId: 1,
      provider: 'github',
      instance: 'https://github.com',
      namespace: 'fixture/project',
      upstreamId: 42,
    },
    {
      projectId: 2,
      provider: 'gitlab',
      instance: 'https://gitlab.example.test',
      namespace: 'fixture/project',
      upstreamId: 84,
    },
  ]
  const topics = ['Preview work', 'Other work'].map((name, index) => {
    const id = `topic-${index}`
    return {
      nodeId: 'node-1',
      nodeName: 'Desktop fixture',
      topic: { id, name, repo: '', dir: '/workspace', createdAt },
      archived: false,
      stopped: false,
    }
  })
  /** @type {import('../../../web/src/api/types.ts').FleetInventory} */
  const fleet = { revision: 1, credentials: [], machines: [] }
  /** @type {import('../../../web/src/api/types.ts').TopicFleetShares} */
  const shares = { revision: 1, shares: [] }
  /** @type {import('../../../web/src/api/types.ts').FleetRequests} */
  const fleetRequests = { requests: [] }
  const fleetEndpoints = {
    '/api/fleet': fleet,
    '/api/fleet/requests': fleetRequests,
    ...Object.fromEntries(topics.map(({ topic }) => [`/api/topics/${topic.id}/fleet`, shares])),
  }
  /** @type {import('../../../web/src/api/mcp.ts').MCPCatalog} */
  const mcpCatalog = { tools: [], overrides: {} }
  /** @type {import('../../../web/src/api/mcp.ts').MCPTopicSettings} */
  const mcpSettings = { enabled: false, overrides: {} }
  const mcpEndpoints = {
    '/api/mcp/catalog': mcpCatalog,
    '/api/mcp/approvals': { approvals: [] },
    ...Object.fromEntries(topics.map(({ topic }) => [`/api/topics/${topic.id}/mcp`, mcpSettings])),
  }
  let origin
  let lease = 0
  const tickets = new Set()
  const server = createServer(async (request, response) => {
    response.setHeader('Access-Control-Allow-Origin', request.headers.origin ?? 'app://distributed')
    response.setHeader('Access-Control-Allow-Credentials', 'true')
    response.setHeader('Access-Control-Allow-Headers', 'content-type, authorization')
    response.setHeader('Access-Control-Allow-Methods', 'GET, POST, OPTIONS')
    // As hubd/auth/origins.go exposes them to the hub's origins.
    response.setHeader('Access-Control-Expose-Headers', 'ETag, Content-Range, Accept-Ranges')
    if (request.method === 'OPTIONS') {
      response.writeHead(204)
      response.end()
      return
    }
    const url = new URL(request.url, 'http://fixture')
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = Buffer.concat(chunks).toString()
    requests.push({
      path: url.pathname,
      method: request.method,
      body,
      cookie: request.headers.cookie ?? '',
      ticket: url.searchParams.get('t'),
    })
    const json = (value, status = 200) => {
      response.writeHead(status, { 'Content-Type': 'application/json' })
      response.end(JSON.stringify(value))
    }
    const endpoints = {
      '/api/hub': { enrollUrl: '', version: '7.13.0' },
      '/api/auth/state': {
        authenticated: (request.headers.cookie ?? '')
          .split(';')
          .some((cookie) => cookie.trim() === 'hub-session=operator'),
      },
      '/api/overview': {
        topics,
        unreachable: [],
        ending: [],
        nodeNotices: {},
        browserRequests: [],
      },
      '/api/nodes': [
        {
          id: 'node-1',
          name: 'Desktop fixture',
          displayName: 'Desktop fixture',
          platform: 'linux/amd64',
          connected: true,
          canCheckout: false,
          createdAt,
        },
      ],
      '/api/nodes/node-1/sandbox-overlays/dirty': { projects: [] },
      '/api/github': { linked: false, deviceFlow: false, connections: [] },
      '/api/google': {
        configured: false,
        connected: false,
        reconnectRequired: false,
        secretsAvailable: false,
        clientId: '',
        subject: '',
        email: '',
        revision: 0,
        updatedAt: createdAt,
      },
      '/api/project-moves': { moves: [] },
      '/api/project-icons': [],
      '/api/project-favorites': [],
      '/api/project-nodes': [],
      '/api/node-icons': [],
      '/api/settings': {
        previewCap: 32 * 1024 * 1024,
        relay: { enabled: true, rewriteHost: true },
        ssh: { revision: 1 },
        harnesses: [],
        shells: [],
      },
    }
    if (url.pathname === '/api/auth/password') {
      response.setHeader('Set-Cookie', 'hub-session=operator; HttpOnly; Path=/')
      json({ token: 'fixture-token' })
    } else if (request.method === 'GET' && Object.hasOwn(fleetEndpoints, url.pathname)) {
      // Caller validation: Fleet fixtures serve only explicit reads; mutations remain unexpected.
      json(fleetEndpoints[url.pathname])
    } else if (request.method === 'GET' && Object.hasOwn(mcpEndpoints, url.pathname)) {
      // Caller validation: only authenticated reads of known MCP endpoints are fixtures;
      // mutations and unknown topics remain unexpected requests.
      const authenticated =
        request.headers.authorization === 'Bearer fixture-token' ||
        (request.headers.cookie ?? '')
          .split(';')
          .some((cookie) => cookie.trim() === 'hub-session=operator')
      if (!authenticated) json({ error: 'Unauthorized' }, 401)
      else json(mcpEndpoints[url.pathname])
    } else if (
      request.method === 'GET' &&
      ['/api/gitlab', '/api/repositories', '/api/projects'].includes(url.pathname)
    ) {
      // Saved project identities remain available without connections; mutations remain unexpected.
      const catalogEndpoints = {
        '/api/gitlab': { linked: false, connections: [] },
        '/api/repositories': { state: 'no-connections', repositories: [], errors: [] },
        '/api/projects': { projects },
      }
      json(catalogEndpoints[url.pathname])
    } else if (Object.hasOwn(endpoints, url.pathname)) json(endpoints[url.pathname])
    else if (url.pathname.endsWith('/relay-leases')) {
      const ticket = `one-use-${++lease}`
      tickets.add(ticket)
      json({
        leaseId: `lease-${lease}`,
        url: `${origin}/`,
        bootstrapUrl: `${origin}/__distributed/bootstrap?t=${ticket}&to=/`,
      })
    } else if (url.pathname === '/__distributed/bootstrap') {
      const ticket = url.searchParams.get('t')
      if (!tickets.has(ticket)) {
        unexpected.push('Invalid or reused bootstrap ticket')
        json({ error: 'Invalid or reused bootstrap ticket' }, 401)
        return
      }
      tickets.delete(ticket)
      response.writeHead(303, {
        'Set-Cookie': '__Host-distributed_relay=page; Secure; HttpOnly; SameSite=Lax; Path=/',
        Location: url.searchParams.get('to'),
      })
      response.end()
    } else if (url.pathname === '/') {
      const title = 'Development server'
      response.writeHead(200, { 'Content-Type': 'text/html' })
      response.end(
        `<!doctype html><html><head><title>${title}</title></head><body style="background:#f5f5f0;color:#222;font:18px system-ui;padding:36px"><h1>${title}</h1><label>Draft <input aria-label="Draft"></label></body></html>`,
      )
    } else if (url.pathname === '/favicon.ico') {
      response.writeHead(204)
      response.end()
    } else if (url.pathname.endsWith('/stats')) {
      response.writeHead(200, { 'Content-Type': 'text/event-stream' })
      response.write(
        `event: stats\ndata: ${JSON.stringify({ at: createdAt, cpu: 0, memory: { resident: 1024, total: 4096 }, processes: [], ports: [{ port: 3000, protocol: 'tcp', address: '127.0.0.1', pid: 42, command: 'node dev-server', cwd: '.', container: '' }] })}\n\n`,
      )
    } else if (url.pathname.endsWith('/notices')) json({ notices: [] })
    // This HTTP fixture owns pages and files, not a VM or its ancillary diagnostics.
    // Explicit refusals keep those unrelated dashboard cards honest.
    else if (
      /^\/api\/topics\/topic-[01]\/(config-drift|vault|denials|sandbox-storage)$/.test(
        url.pathname,
      ) ||
      url.pathname === '/api/nodes/node-1/sandbox-probes'
    )
      json({ error: 'Sandbox diagnostics are unavailable in the browser fixture' }, 503)
    else if (url.pathname.endsWith('/lifecycle')) json({ error: 'not found' }, 404)
    else if (url.pathname === '/api/nodes/node-1/file-details')
      json(
        served
          ? { size: file.length, details: served.details }
          : { size: 12, details: { kind: 'other', status: 'ready' } },
      )
    else if (media && url.pathname === '/api/media-links') {
      // This fixture exercises native renderer authentication, not daemon token generation.
      if (!(request.headers.cookie ?? '').includes('hub-session=operator'))
        json({ error: 'Unauthorized' }, 401)
      else
        json(
          { url: '/media/fixture-movie', expiresAt: new Date(Date.now() + 300_000).toISOString() },
          201,
        )
    } else if (media && url.pathname === '/media/fixture-movie') {
      mediaReads.push({ range: request.headers.range, cookie: request.headers.cookie ?? '' })
      const range = /^bytes=(\d+)-(\d*)$/.exec(request.headers.range ?? '')
      // Like hubd for a sandbox file without a strong ETag, the PDF is read in
      // ranges only, each answered with at most one 512 KiB node read and the
      // node's Last-Modified in place of an ETag.
      const weak = media === 'pdf'
      if (!range && weak) {
        json({ error: 'Download failed' }, 502)
        return
      }
      const start = range ? Number(range[1]) : 0
      const asked = range?.[2] ? Number(range[2]) : file.length - 1
      const end = Math.min(asked, file.length - 1, weak ? start + nodeChunk - 1 : asked)
      response.writeHead(range ? 206 : 200, {
        'Content-Type': served.type,
        'Accept-Ranges': 'bytes',
        'Content-Length': end - start + 1,
        ...(range ? { 'Content-Range': `bytes ${start}-${end}/${file.length}` } : {}),
        ...(weak ? { 'Last-Modified': new Date(Date.parse(createdAt)).toUTCString() } : {}),
      })
      response.end(file.subarray(start, end + 1))
    } else if (url.pathname === '/api/nodes/node-1/files')
      json({
        path: '/workspace',
        entries: [
          {
            name: served?.name ?? 'notes.txt',
            dir: false,
            size: file?.length ?? 12,
            modTime: createdAt,
          },
        ],
        truncated: false,
      })
    else if (url.pathname === '/api/nodes/node-1/files/content') {
      response.writeHead(200, { 'Content-Type': 'text/plain', ETag: '"notes"' })
      response.end('Topic notes\n')
    } else {
      unexpected.push(`${request.method} ${request.url}`)
      json({ error: `Unexpected fixture request: ${request.method} ${request.url}` }, 501)
    }
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  origin = `http://localhost:${server.address().port}`
  return {
    origin,
    requests,
    mediaReads,
    unexpected,
    close: async () => {
      server.closeAllConnections()
      await new Promise((resolve, reject) =>
        server.close((error) => (error ? reject(error) : resolve())),
      )
    },
  }
}
