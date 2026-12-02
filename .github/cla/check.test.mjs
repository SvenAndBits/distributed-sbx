import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  agreementEffective,
  agreementSha256,
  agreementVersion,
  commentBody,
  commenter,
  evaluate,
  newSignatures,
  run,
  sentence,
  signaturesBranch,
  signaturesPath,
  statusContext,
} from './check.mjs'

const ownerId = 1
const owner = { id: ownerId, login: 'SvenAndBits', type: 'User' }
const bot = { id: 49699333, login: 'dependabot[bot]', type: 'Bot' }
const alice = { id: 7, login: 'alice', type: 'User' }
const bob = { id: 8, login: 'bob', type: 'User' }
const commit = (sha, author, verified = false) => ({
  sha,
  author,
  commit: { verification: { verified } },
})
const signature = (user, version = agreementVersion) => ({
  id: user.id,
  login: user.login,
  agreementVersion: version,
})
const ids = (users) => users.map((u) => u.id)

test('CLA.md changes only together with its version, date and SHA-256', () => {
  const text = readFileSync(new URL('../../CLA.md', import.meta.url))
  assert.equal(
    createHash('sha256').update(text).digest('hex'),
    agreementSha256,
    'CLA.md changed: raise agreementVersion, set agreementEffective and update agreementSha256',
  )
  assert.ok(
    text.toString().includes(`\nVersion ${agreementVersion}, effective ${agreementEffective}.`),
  )
  assert.match(agreementEffective, /^\d{4}-\d{2}-\d{2}$/)
})

test('the pull request author signs, and their own commits need nothing else', () => {
  const result = evaluate({
    pullAuthor: alice,
    commits: [commit('a1', alice), commit('a2', alice)],
    ownerId,
    signatures: [],
  })
  assert.deepEqual(result, { missing: [{ id: 7, login: 'alice' }], unlinked: [], unverified: [] })
})

test('only signatures of the current agreement version count', () => {
  const result = evaluate({
    pullAuthor: alice,
    commits: [commit('a1', alice)],
    ownerId,
    signatures: [signature(alice, agreementVersion - 1)],
  })
  assert.deepEqual(ids(result.missing), [alice.id])
})

test("the owner's and a Bot's pull requests are exempt, with their own commits", () => {
  for (const author of [owner, bot]) {
    const result = evaluate({
      pullAuthor: author,
      commits: [commit('o1', owner), commit('b1', bot)],
      ownerId,
      signatures: [],
    })
    assert.deepEqual(result, { missing: [], unlinked: [], unverified: [] })
  }
})

test("forged: the owner's email in someone else's pull request fails unless verified", () => {
  const forged = evaluate({
    pullAuthor: alice,
    commits: [commit('o1', owner)],
    ownerId,
    signatures: [signature(alice)],
  })
  assert.deepEqual(forged.unverified, ['o1'])
  const verified = evaluate({
    pullAuthor: alice,
    commits: [commit('o1', owner, true)],
    ownerId,
    signatures: [signature(alice)],
  })
  assert.deepEqual(verified.unverified, [])
})

test("forged: a bot's email in someone else's pull request fails unless verified", () => {
  const result = evaluate({
    pullAuthor: alice,
    commits: [commit('b1', bot), commit('b2', bot, true)],
    ownerId,
    signatures: [signature(alice)],
  })
  assert.deepEqual(result.unverified, ['b1'])
})

test("forged: a signer's email does not stand in for an author who has not signed", () => {
  const result = evaluate({
    pullAuthor: alice,
    commits: [commit('b1', bob)],
    ownerId,
    signatures: [signature(bob)],
  })
  assert.deepEqual(ids(result.missing), [alice.id])
})

test('a commit of another account counts once that account has signed', () => {
  const unsigned = evaluate({
    pullAuthor: alice,
    commits: [commit('a1', alice), commit('b1', bob)],
    ownerId,
    signatures: [signature(alice)],
  })
  assert.deepEqual(ids(unsigned.missing), [bob.id])
  const signed = evaluate({
    pullAuthor: alice,
    commits: [commit('a1', alice), commit('b1', bob)],
    ownerId,
    signatures: [signature(alice), signature(bob)],
  })
  assert.deepEqual(signed, { missing: [], unlinked: [], unverified: [] })
})

test('a commit without a linked account fails, also in the owner pull request', () => {
  const result = evaluate({
    pullAuthor: owner,
    commits: [commit('u1', null)],
    ownerId,
    signatures: [],
  })
  assert.deepEqual(result.unlinked, ['u1'])
})

const at = (created_at, updated_at = created_at) => ({ created_at, updated_at })

test('an exact sentence by an account that has to sign records the comment', () => {
  const comments = [
    { id: 10, user: bob, body: sentence, ...at('2026-12-03T10:00:00Z') },
    { id: 11, user: alice, body: `Sure. ${sentence}`, ...at('2026-12-03T11:00:00Z') },
    {
      id: 12,
      user: alice,
      body: `  ${sentence.toUpperCase()}\n`,
      ...at('2026-12-03T12:00:00Z', '2026-12-03T12:30:00Z'),
    },
    { id: 13, user: alice, body: sentence, ...at('2026-12-03T13:00:00Z') },
  ]
  const signatures = newSignatures({
    comments,
    missing: [{ id: 7, login: 'alice' }],
    pullRequest: 3,
    agreementBlob: 'blob1',
  })
  assert.deepEqual(signatures, [
    {
      login: 'alice',
      id: 7,
      pullRequest: 3,
      commentId: 12,
      commentBody: `  ${sentence.toUpperCase()}\n`,
      commentCreatedAt: '2026-12-03T12:00:00Z',
      commentUpdatedAt: '2026-12-03T12:30:00Z',
      signedAt: '2026-12-03T12:30:00Z',
      agreementVersion,
      agreementBlob: 'blob1',
    },
  ])
})

test('a version-1 comment does not sign version 2', () => {
  const comments = [{ id: 20, user: alice, body: sentence, ...at('2027-03-01T09:00:00Z') }]
  const missing = [{ id: 7, login: 'alice' }]
  const version2 = '2027-06-01'
  assert.deepEqual(newSignatures({ comments, missing, pullRequest: 3, effective: version2 }), [])
  assert.equal(
    newSignatures({ comments, missing, pullRequest: 3, effective: '2027-03-01' }).length,
    1,
  )
})

test('an edited comment signs at its last edit, which must be on or after the date', () => {
  const missing = [{ id: 7, login: 'alice' }]
  const edited = [
    { id: 21, user: alice, body: sentence, ...at('2027-03-01T09:00:00Z', '2027-07-01T09:00:00Z') },
  ]
  const [signed] = newSignatures({
    comments: edited,
    missing,
    pullRequest: 3,
    effective: '2027-06-01',
  })
  assert.equal(signed.signedAt, '2027-07-01T09:00:00Z')
  assert.equal(signed.commentCreatedAt, '2027-03-01T09:00:00Z')
  assert.equal(signed.commentUpdatedAt, '2027-07-01T09:00:00Z')
})

test('the comment names the sentence, the accounts, the commits and co-authors', () => {
  const body = commentBody({
    agreementUrl: 'https://example.test/CLA.md',
    missing: [{ id: 7, login: 'alice' }],
    unlinked: ['u1'],
    unverified: ['o1'],
    tooManyCommits: false,
  })
  assert.match(body, /^<!-- cla-check -->/)
  assert.ok(body.includes(`\`\`\`\n${sentence}\n\`\`\``))
  assert.ok(body.includes('Not signed: @alice'))
  assert.ok(body.includes('not linked to a GitHub account: u1'))
  assert.ok(body.includes('without a verified signature: o1'))
  assert.ok(body.includes('Co-authored-by:'))
})

// A GitHub API with the calls run() makes, over in-memory state.
function fakeGitHub({
  pull,
  commits,
  comments = [],
  branch = true,
  file,
  conflicts = 0,
  conflictStatus = 409,
}) {
  const state = {
    branch,
    file,
    fileSha: file ? 'file0' : undefined,
    conflicts,
    statuses: [],
    created: [],
    updated: [],
    writes: 0,
  }
  const status = (code) => Object.assign(new Error(`HTTP ${code}`), { status: code })
  const github = {
    paginate: async (method, params) => (await method(params)).data,
    rest: {
      pulls: {
        get: async () => ({ data: pull }),
      },
      issues: {
        listComments: async () => ({ data: comments }),
        createComment: async ({ body }) => state.created.push(body),
        updateComment: async ({ comment_id, body }) => state.updated.push({ comment_id, body }),
      },
      git: {
        getRef: async ({ ref }) => {
          assert.equal(ref, `heads/${signaturesBranch}`)
          if (!state.branch) throw status(404)
          return { data: {} }
        },
        createTree: async ({ tree }) => ({ data: { sha: 'tree1', tree } }),
        createCommit: async ({ parents }) => {
          assert.deepEqual(parents, [])
          return { data: { sha: 'commit1' } }
        },
        createRef: async ({ ref }) => {
          assert.equal(ref, `refs/heads/${signaturesBranch}`)
          state.branch = true
          state.file = state.pendingTree
          state.fileSha = 'file1'
        },
      },
      repos: {
        getContent: async ({ path, ref }) => {
          if (path === 'CLA.md') return { data: { sha: 'blob-cla' } }
          assert.equal(path, signaturesPath)
          assert.equal(ref, signaturesBranch)
          if (!state.file) throw status(404)
          const content = Buffer.from(JSON.stringify(state.file)).toString('base64')
          return { data: { sha: state.fileSha, content } }
        },
        createOrUpdateFileContents: async ({ sha, content, branch }) => {
          assert.equal(branch, signaturesBranch)
          state.writes++
          if (state.conflicts > 0) {
            state.conflicts--
            // The other run's write: it changed the file, or created it.
            state.file ??= { signatures: [] }
            state.fileSha = `file-moved-${state.conflicts}`
            throw status(conflictStatus)
          }
          assert.equal(sha, state.fileSha)
          state.file = JSON.parse(Buffer.from(content, 'base64').toString())
          state.fileSha = `file-${state.writes}`
        },
        createCommitStatus: async (s) => state.statuses.push(s),
        // The compare API: at most 250 commits, the total beside them. A head
        // that moved later has more commits than the SHA asked for.
        compareCommitsWithBasehead: async ({ basehead }) => {
          state.compared = basehead
          const head = basehead.split('...')[1]
          const end = commits.findIndex((c) => c.sha === head)
          const listed = commits.slice(0, end + 1)
          return {
            data: { commits: listed.slice(0, 250), total_commits: listed.length },
          }
        },
      },
    },
  }
  // createTree hands its content to createRef, as the branch's only file.
  const createTree = github.rest.git.createTree
  github.rest.git.createTree = async (params) => {
    state.pendingTree = JSON.parse(params.tree[0].content)
    return createTree(params)
  }
  return { github, state }
}

const context = (number) => ({
  repo: { owner: 'SvenAndBits', repo: 'distributed-sbx' },
  payload: {
    issue: { number },
    repository: { default_branch: 'main', owner: { id: ownerId } },
  },
})
const core = { info() {}, notice() {} }
const pullOf = (user, head) => ({ user, head: { sha: head }, base: { sha: 'base' } })
const signing = {
  id: 50,
  user: alice,
  body: sentence,
  created_at: '2026-12-02T10:00:00Z',
  updated_at: '2026-12-02T10:00:00Z',
}

test('run: a missing branch is created with the first signature', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice)],
    comments: [signing],
    branch: false,
  })
  await run({ github, context: context(3), core })
  assert.equal(state.branch, true)
  assert.deepEqual(ids(state.file.signatures), [alice.id])
  assert.equal(state.file.signatures[0].agreementBlob, 'blob-cla')
  assert.equal(state.statuses.at(-1).state, 'success')
})

test('run: a missing file on an existing branch is created', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice)],
    comments: [signing],
  })
  await run({ github, context: context(3), core })
  assert.equal(state.writes, 1)
  assert.deepEqual(ids(state.file.signatures), [alice.id])
  assert.equal(state.statuses.at(-1).state, 'success')
})

test('run: a conflicting write is read and written again', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice)],
    comments: [signing],
    file: { signatures: [signature(bob)] },
    conflicts: 2,
  })
  await run({ github, context: context(3), core })
  assert.equal(state.writes, 3)
  assert.deepEqual(ids(state.file.signatures), [bob.id, alice.id])
})

test('run: two runs creating the file at once: the 422 is read and written again', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice)],
    comments: [signing],
    conflicts: 1,
    conflictStatus: 422,
  })
  await run({ github, context: context(3), core })
  assert.equal(state.writes, 2)
  assert.deepEqual(ids(state.file.signatures), [alice.id])
  assert.equal(state.statuses.at(-1).state, 'success')
})

test('run: an unsigned author fails on the evaluated head and gets one comment', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h2'),
    commits: [commit('h1', alice), commit('h2', alice)],
  })
  await run({ github, context: context(3), core })
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.context, s.state]),
    [['h2', statusContext, 'failure']],
  )
  assert.equal(state.created.length, 1)
  assert.ok(state.created[0].includes(sentence))
})

test('run: the existing comment of the workflow account is updated, not another one', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice)],
    comments: [
      { id: 60, user: { ...bot, login: 'other[bot]' }, body: '<!-- cla-check --> fake' },
      { id: 61, user: { login: commenter, type: 'Bot' }, body: '<!-- cla-check --> old' },
      signing,
    ],
    file: { signatures: [] },
  })
  await run({ github, context: context(3), core })
  assert.deepEqual(
    state.updated.map((u) => u.comment_id),
    [61],
  )
  assert.equal(state.created.length, 0)
})

test('run: more than 250 commits fail on the head', async () => {
  const commits = Array.from({ length: 301 }, (_, i) => commit(`c${i}`, alice))
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'c300'),
    commits,
    file: { signatures: [signature(alice)] },
  })
  await run({ github, context: context(3), core })
  assert.equal(state.statuses.length, 1)
  assert.equal(state.statuses[0].sha, 'c300')
  assert.equal(state.statuses[0].state, 'failure')
  assert.match(state.created[0], /more than 250 commits/)
})

test('run: a head that moved after it was read is not evaluated or reported here', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice), commit('h2', null)],
    file: { signatures: [signature(alice)] },
  })
  await run({ github, context: context(3), core })
  assert.equal(state.compared, 'base...h1')
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.state]),
    [['h1', 'success']],
  )
})
