import assert from 'node:assert/strict'
import { test } from 'node:test'
import { agreementVersion, commentBody, evaluate, newSignatures, sentence } from './check.mjs'

const ownerId = 1
const user = (id, login, type = 'User') => ({ id, login, type })
const commit = (sha, author) => ({ sha, author })

test('an author without a signature must sign, once per account', () => {
  const result = evaluate({
    commits: [commit('a1', user(7, 'alice')), commit('a2', user(7, 'alice'))],
    ownerId,
    signatures: [],
  })
  assert.deepEqual(result, { unlinked: [], missing: [{ id: 7, login: 'alice' }] })
})

test('signatures match the account id, not the login', () => {
  const result = evaluate({
    commits: [commit('a1', user(7, 'alice-renamed')), commit('b1', user(8, 'bob'))],
    ownerId,
    signatures: [
      { id: 7, login: 'alice' },
      { id: 99, login: 'bob' },
    ],
  })
  assert.deepEqual(result.missing, [{ id: 8, login: 'bob' }])
})

test('the owner and Bot accounts are exempt by id and type', () => {
  const result = evaluate({
    commits: [
      commit('o1', user(ownerId, 'SvenAndBits')),
      commit('d1', user(49699333, 'dependabot[bot]', 'Bot')),
      commit('f1', user(5, 'robot[bot]')),
    ],
    ownerId,
    signatures: [],
  })
  assert.deepEqual(result.missing, [{ id: 5, login: 'robot[bot]' }])
})

test('a commit without a linked account is reported by sha, never matched by name', () => {
  const result = evaluate({
    commits: [commit('u1', null), commit('o1', user(ownerId, 'SvenAndBits'))],
    ownerId,
    signatures: [],
  })
  assert.deepEqual(result, { unlinked: ['u1'], missing: [] })
})

test('only an exact sentence by an account that has to sign records a signature', () => {
  const comments = [
    { id: 10, user: user(8, 'bob'), body: sentence },
    { id: 11, user: user(7, 'alice'), body: `Sure. ${sentence}` },
    { id: 12, user: user(7, 'alice'), body: `  ${sentence.toUpperCase()}\n` },
    { id: 13, user: user(7, 'alice'), body: sentence },
  ]
  const signatures = newSignatures({
    comments,
    missing: [{ id: 7, login: 'alice' }],
    pullRequest: 3,
    now: '2026-12-01T00:00:00Z',
  })
  assert.deepEqual(signatures, [
    {
      login: 'alice',
      id: 7,
      pullRequest: 3,
      commentId: 12,
      signedAt: '2026-12-01T00:00:00Z',
      agreementVersion,
    },
  ])
})

test('the comment names the sentence, the missing accounts and the unlinked commits', () => {
  const body = commentBody({
    agreementUrl: 'https://example.test/CLA.md',
    unlinked: ['u1'],
    missing: [{ id: 7, login: 'alice' }],
  })
  assert.match(body, /^<!-- cla-check -->/)
  assert.ok(body.includes(`\`\`\`\n${sentence}\n\`\`\``))
  assert.ok(body.includes('Not signed: @alice'))
  assert.ok(body.includes('not linked to a GitHub account') && body.includes('u1'))
})
