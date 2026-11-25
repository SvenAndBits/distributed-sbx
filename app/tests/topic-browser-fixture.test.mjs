import assert from 'node:assert/strict'
import { test } from 'node:test'
import { topicBrowserFixture } from './e2e/topic-browser-fixture.mjs'

test('topic browser fixture authenticates a new profile with its own cookie', async () => {
  const fixture = await topicBrowserFixture()
  const origin = 'app://hub-01234567'
  try {
    const initial = await fetch(`${fixture.origin}/api/auth/state`, { headers: { origin } })
    assert.equal(initial.status, 200)
    assert.equal(initial.headers.get('access-control-allow-origin'), origin)
    assert.deepEqual(await initial.json(), { authenticated: false })
    const login = await fetch(`${fixture.origin}/api/auth/password`, {
      method: 'POST',
      headers: { origin, 'content-type': 'application/json' },
      body: JSON.stringify({ password: 'fixture-password' }),
    })
    assert.equal(login.status, 200)
    assert.deepEqual(await login.json(), { token: 'fixture-token' })
    assert.equal(login.headers.get('set-cookie'), 'hub-session=operator; HttpOnly; Path=/')
    const authenticated = await fetch(`${fixture.origin}/api/auth/state`, {
      headers: { origin, cookie: 'hub-session=operator' },
    })
    assert.equal(authenticated.status, 200)
    assert.deepEqual(await authenticated.json(), { authenticated: true })
    const foreign = await fetch(`${fixture.origin}/api/auth/state`, {
      headers: { origin, cookie: 'hub-session=another-profile' },
    })
    assert.deepEqual(await foreign.json(), { authenticated: false })
    assert.deepEqual(fixture.unexpected, [])
  } finally {
    await fixture.close()
  }
})

test('topic browser fixture serves current overview, Fleet and GitLab contracts', async () => {
  const fixture = await topicBrowserFixture()
  try {
    const contracts = [
      ['/api/fleet', { revision: 1, credentials: [], machines: [] }],
      ['/api/fleet/requests', { requests: [] }],
      ['/api/topics/topic-0/fleet', { revision: 1, shares: [] }],
      ['/api/topics/topic-1/fleet', { revision: 1, shares: [] }],
      ['/api/gitlab', { linked: false, connections: [] }],
      ['/api/repositories', { state: 'no-connections', repositories: [], errors: [] }],
      [
        '/api/projects',
        {
          projects: [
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
          ],
        },
      ],
    ]
    for (const [path, expected] of contracts) {
      const response = await fetch(`${fixture.origin}${path}`)
      assert.equal(response.status, 200)
      assert.equal(response.headers.get('content-type'), 'application/json')
      assert.deepEqual(await response.json(), expected)
    }
    const overviewResponse = await fetch(`${fixture.origin}/api/overview`)
    assert.equal(overviewResponse.status, 200)
    const overview = await overviewResponse.json()
    assert.equal(overview.topics.length, 2)
    assert.deepEqual(fixture.unexpected, [])

    // Caller validation: only known topic IDs and read methods belong to this fixture.
    const refused = [
      ['GET', '/api/topics/topic-2/fleet'],
      ['GET', '/api/topics/foreign/fleet'],
      ['GET', '/api/fleet/unknown'],
      ['POST', '/api/fleet'],
      ['POST', '/api/fleet/requests'],
      ['POST', '/api/topics/topic-0/fleet'],
      ['PUT', '/api/gitlab'],
      ['GET', '/api/gitlab/unknown'],
      ['POST', '/api/repositories'],
      ['POST', '/api/projects'],
      ['GET', '/api/github/repositories'],
    ]
    for (const [method, path] of refused) {
      const response = await fetch(`${fixture.origin}${path}`, { method })
      assert.equal(response.status, 501)
      assert.deepEqual(await response.json(), {
        error: `Unexpected fixture request: ${method} ${path}`,
      })
    }
    assert.deepEqual(
      fixture.unexpected,
      refused.map(([method, path]) => `${method} ${path}`),
    )
  } finally {
    await fixture.close()
  }
})
