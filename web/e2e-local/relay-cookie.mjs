import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, mkdtemp, readFile, rm } from 'node:fs/promises'
import { createServer } from 'node:http'
import { createServer as createTLSServer } from 'node:https'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

export const hostname = 'lease.proxy.distributed.localhost'
const cookie = '__Host-distributed_relay=proof'

export async function closeRelayFixture(home, servers) {
  const results = await Promise.allSettled([
    ...servers.map(
      (server) =>
        new Promise((resolve, reject) =>
          server.close((error) => (error ? reject(error) : resolve())),
        ),
    ),
    rm(home, { recursive: true, force: true }),
  ])
  const errors = results
    .filter((result) => result.status === 'rejected')
    .map((result) => result.reason)
  // Report every teardown failure to the caller after attempting all resources.
  if (errors.length > 0) throw new AggregateError(errors, 'relay fixture cleanup failed')
}

export async function relayFixture({ httpsPort = 0 } = {}) {
  assert.equal(process.platform, 'linux', 'this fixture uses Linux NSS trust stores')
  const home = await mkdtemp(join(tmpdir(), 'distributed-relay-browser-'))
  const servers = []
  try {
    const profile = join(home, 'profile')
    await mkdir(profile)
    const databases = [join(home, '.local/share/pki/nssdb'), profile]
    for (const db of databases) {
      await mkdir(db, { recursive: true })
      execFileSync('certutil', ['-N', '--empty-password', '-d', `sql:${db}`])
    }
    const ca = join(home, 'ca.pem')
    const key = join(home, 'server.key')
    const cert = join(home, 'server.pem')
    const openssl = (args) => execFileSync('openssl', args, { stdio: 'pipe' })
    openssl([
      'req',
      '-x509',
      '-newkey',
      'rsa:2048',
      '-nodes',
      '-days',
      '1',
      '-subj',
      '/CN=Relay test CA',
      '-keyout',
      join(home, 'ca.key'),
      '-out',
      ca,
      '-addext',
      'basicConstraints=critical,CA:TRUE',
    ])
    openssl([
      'req',
      '-newkey',
      'rsa:2048',
      '-nodes',
      '-subj',
      '/CN=*.proxy.distributed.localhost',
      '-keyout',
      key,
      '-out',
      join(home, 'server.csr'),
      '-addext',
      'subjectAltName=DNS:*.proxy.distributed.localhost',
    ])
    openssl([
      'x509',
      '-req',
      '-in',
      join(home, 'server.csr'),
      '-CA',
      ca,
      '-CAkey',
      join(home, 'ca.key'),
      '-CAcreateserial',
      '-days',
      '1',
      '-copy_extensions',
      'copy',
      '-out',
      cert,
    ])
    const requests = []
    const handle = (request, response) => {
      requests.push({
        host: request.headers.host,
        path: request.url,
        cookie: request.headers.cookie ?? '',
        peer: request.socket.remoteAddress,
      })
      response.setHeader('Content-Type', 'text/html')
      if (request.url === '/bootstrap') {
        response.setHeader('Set-Cookie', `${cookie}; Secure; HttpOnly; Path=/; SameSite=Lax`)
        response.writeHead(302, { Location: '/app' })
      }
      response.end('<a href="/next">Next</a>')
    }
    const http = createServer(handle)
    const https = createTLSServer({ key: await readFile(key), cert: await readFile(cert) }, handle)
    for (const [server, port] of [
      [http, 0],
      [https, httpsPort],
    ]) {
      server.listen(port, '127.0.0.1')
      await once(server, 'listening')
      servers.push(server)
    }
    return {
      home,
      profile,
      env: {
        ...process.env,
        HOME: home,
        XDG_CONFIG_HOME: join(home, '.config'),
        XDG_DATA_HOME: join(home, '.local/share'),
        XDG_CACHE_HOME: join(home, '.cache'),
      },
      requests,
      url: (scheme, host = hostname) =>
        `${scheme}://${host}:${(scheme === 'http' ? http : https).address().port}`,
      async trust() {
        // Only this fixture's HOME and Firefox profile are trusted, never the operator's stores.
        for (const db of databases) {
          execFileSync('certutil', [
            '-A',
            '-d',
            `sql:${db}`,
            '-n',
            'Relay test CA',
            '-t',
            'C,,',
            '-i',
            ca,
          ])
        }
      },
      close: () => closeRelayFixture(home, servers),
    }
  } catch (error) {
    try {
      await closeRelayFixture(home, servers)
    } catch (cleanupError) {
      throw new AggregateError(
        [error, cleanupError],
        'relay fixture initialization and cleanup failed',
        { cause: error },
      )
    }
    throw error
  }
}

export async function verifyCookie(page, fixture, scheme) {
  const origin = fixture.url(scheme)
  fixture.requests.length = 0
  await page.goto(`${origin}/bootstrap`)
  await page.getByRole('link', { name: 'Next' }).click()
  const requests = fixture.requests.filter((request) =>
    ['/bootstrap', '/app', '/next'].includes(request.path),
  )
  assert.deepEqual(requests, [
    { host: new URL(origin).host, path: '/bootstrap', cookie: '', peer: '127.0.0.1' },
    { host: new URL(origin).host, path: '/app', cookie, peer: '127.0.0.1' },
    { host: new URL(origin).host, path: '/next', cookie, peer: '127.0.0.1' },
  ])
  assert.equal(await page.evaluate(() => document.cookie), '')
  const cookies = await page.context().cookies(origin)
  assert.equal(cookies.length, 1)
  for (const [key, value] of Object.entries({
    name: '__Host-distributed_relay',
    value: 'proof',
    domain: hostname,
    path: '/',
    httpOnly: true,
    secure: true,
    sameSite: 'Lax',
  })) {
    assert.equal(cookies[0][key], value)
  }
  await page.goto(`${fixture.url(scheme, 'sibling.proxy.distributed.localhost')}/sibling`)
  assert.equal(fixture.requests.find((request) => request.path === '/sibling').cookie, '')
}
