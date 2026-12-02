import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  accountsToCheck,
  agreementEffective,
  agreementSha256,
  agreementVersion,
  assent,
  commentBody,
  commenter,
  contributionProblems,
  evidenceBranch,
  evidenceMatches,
  evidencePath,
  ownerId,
  run,
  signatureFiles,
  signaturePath,
  signatureProblem,
  signatureText,
  signingProblems,
  statusContext,
  verificationLimit,
  webFlow,
} from './check.mjs'

const read = (path) => readFileSync(new URL(path, import.meta.url))
const owner = { id: ownerId, login: 'SvenAndBits', type: 'User' }
const bot = { id: 49699333, login: 'dependabot[bot]', type: 'Bot' }
const actions = { id: 41898282, login: 'github-actions[bot]', type: 'Bot' }
const unknownApp = { id: 555, login: 'some-app[bot]', type: 'Bot' }
const alice = { id: 7, login: 'Alice', type: 'User' }
const bob = { id: 8, login: 'bob', type: 'User' }
const mallory = { id: 9, login: 'mallory', type: 'User' }
const flow = { ...webFlow, type: 'User' }
const today = '2026-12-03'
const now = new Date(`${today}T12:00:00Z`)
const verification = (verified) => ({
  verified,
  reason: verified ? 'valid' : 'unsigned',
  signature: verified ? '-----BEGIN SSH SIGNATURE-----\nsig\n-----END SSH SIGNATURE-----' : null,
  payload: verified ? 'tree t\nauthor a\ncommitter c\n\nmessage\n' : null,
  verified_at: verified ? '2026-12-03T10:00:00Z' : null,
})
// A commit as the compare API lists it: `author` and `committer` are the
// accounts GitHub links to the author and committer email.
const commit = (sha, committer, { author = committer, verified = true } = {}) => ({
  sha,
  author,
  committer,
  commit: { verification: verification(verified) },
})
const signed = (user, date = today) => signatureText({ login: user.login, id: user.id, date })
const added = (user, status = 'added') => ({ filename: signaturePath(user.login), status })

test('CLA.md changes only together with its version, date and SHA-256', () => {
  const text = read('../../CLA.md')
  assert.equal(
    createHash('sha256').update(text).digest('hex'),
    agreementSha256,
    'CLA.md changed: raise agreementVersion, set agreementEffective and update agreementSha256',
  )
  assert.ok(
    text.toString().includes(`\nVersion ${agreementVersion}, effective ${agreementEffective}.`),
  )
  assert.match(agreementEffective, /^\d{4}-\d{2}-\d{2}$/)
  assert.ok(text.toString().includes(`\n${assent}\n`), 'CLA.md states the sentence of assent')
})

test('CONTRIBUTING.md shows the signature template the check verifies', () => {
  const template = signatureText({ login: '<login>', id: '<id>', date: '<date>' })
  assert.ok(read('../../CONTRIBUTING.md').toString().includes(`\`\`\`markdown\n${template}\`\`\``))
})

test('the ruleset requires the status the workflow sets, from the GitHub Actions app', () => {
  const ruleset = JSON.parse(read('../rulesets/main.json'))
  const checks = ruleset.rules.find((r) => r.type === 'required_status_checks')
  assert.deepEqual(checks.parameters.required_status_checks, [
    { context: statusContext, integration_id: 15368 },
  ])
  assert.deepEqual(ruleset.conditions.ref_name.include, ['~DEFAULT_BRANCH'])
})

test('a signature file of the template is valid; each field is checked', () => {
  assert.equal(signatureProblem(signed(alice), alice, today), undefined)
  // Login case and CRLF line endings do not matter.
  assert.equal(
    signatureProblem(signed({ ...alice, login: 'alice' }).replace(/\n/g, '\r\n'), alice, today),
    undefined,
  )
  assert.match(signatureProblem(signed(alice), bob, today), /login and account ID/)
  assert.match(signatureProblem(signed({ ...alice, id: 70 }), alice, today), /account ID/)
  const old = signed(alice).replace(`version: ${agreementVersion}`, 'version: 0')
  assert.match(signatureProblem(old, alice, today), /current agreement/)
  const otherText = signed(alice).replace(agreementSha256, 'f'.repeat(64))
  assert.match(signatureProblem(otherText, alice, today), /current agreement/)
  for (const date of ['2026-12-01', '2026-12-05', '2026-02-30']) {
    assert.match(signatureProblem(signed(alice, date), alice, today), /its date/)
  }
  const reworded = signed(alice).replace('I sign it', 'I might sign it')
  assert.match(signatureProblem(reworded, alice, today), /template/)
})

test('signing: a valid signing pull request has no problems', () => {
  for (const status of ['added', 'modified']) {
    const problems = signingProblems({
      pullAuthor: alice,
      files: [added(alice, status)],
      commits: [commit('s1', alice), commit('s2', alice)],
      signature: signed(alice),
      today,
    })
    assert.deepEqual(problems, [])
  }
})

test('signing: each way a signing pull request is invalid', () => {
  const valid = {
    pullAuthor: alice,
    files: [added(alice)],
    commits: [commit('s1', alice)],
    signature: signed(alice),
    today,
  }
  const problems = (change) => signingProblems({ ...valid, ...change })
  assert.match(
    problems({ files: [added(alice), { filename: 'Makefile', status: 'modified' }] })[0],
    /changes nothing else/,
  )
  assert.match(problems({ files: [added(bob)] })[0], /only its author's own signature file/)
  assert.match(problems({ files: [added(alice, 'removed')] })[0], /own signature file/)
  assert.match(problems({ signature: undefined })[0], /regular file/)
  assert.match(problems({ signature: signed({ ...alice, id: 70 }) })[0], /account ID/)
  assert.match(
    problems({ signature: signed(alice).replace(agreementSha256, '0'.repeat(64)) })[0],
    /current agreement/,
  )
  assert.match(problems({ commits: [commit('s1', alice, { verified: false })] })[0], /s1.*unsigned/)
  assert.match(problems({ commits: [commit('s1', bob, { author: alice })] })[0], /s1 is not signed/)
  assert.match(problems({ commits: [commit('s1', flow, { author: alice })] })[0], /web editor/)
  assert.match(
    problems({ commits: [commit('s1', { login: 'alice' })] })[0],
    /s1 is not signed for the pull request author/,
  )
  const large = commit('s1', alice)
  large.commit.verification.payload = 'x'.repeat(verificationLimit + 1)
  assert.match(problems({ commits: [large] })[0], new RegExp(`larger than ${verificationLimit}`))
})

test('signing: problems repeat nothing from the submitted file or file names', () => {
  const hostile = '@everyone <img src=x> `code`'
  const problems = signingProblems({
    pullAuthor: alice,
    files: [{ filename: `${hostile}.md`, status: 'added' }, added(alice)],
    commits: [commit('s1', alice)],
    signature: signed({ login: hostile, id: hostile }),
    today,
  })
  for (const problem of problems) assert.doesNotMatch(problem, /[@<`]/)
  const fields = signingProblems({
    pullAuthor: alice,
    files: [added(alice)],
    commits: [commit('s1', alice)],
    signature: signed({ login: hostile, id: hostile }),
    today,
  })
  assert.equal(fields.length, 1)
  assert.doesNotMatch(fields[0], /[@<`]/)
})

test('signing: any change to a signature file is a signing pull request', () => {
  const files = [
    { filename: 'README.md', status: 'modified' },
    { filename: signaturePath('bob'), previous_filename: 'x.md', status: 'renamed' },
    { filename: 'y.md', previous_filename: signaturePath('carol'), status: 'renamed' },
  ]
  assert.equal(signatureFiles(files).length, 2)
})

test('contribution: a signer with verified commits passes', () => {
  const problems = contributionProblems({
    pullAuthor: alice,
    commits: [commit('a1', alice), commit('a2', bob)],
    signed: new Set([alice.id, bob.id]),
  })
  assert.deepEqual(problems, [])
})

test('contribution: an unsigned author fails', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('a1', alice)],
    signed: new Set(),
  })
  assert.match(problem, /Alice has not signed/)
})

test('contribution: an unverified commit fails, also with a signer as committer', () => {
  const problems = contributionProblems({
    pullAuthor: alice,
    commits: [commit('a1', alice, { verified: false })],
    signed: new Set([alice.id]),
  })
  assert.equal(problems.length, 1)
  assert.match(problems[0], /a1 has no signature GitHub verified \(unsigned\)/)
})

test('contribution: a commit verified for a non-signer fails', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('m1', mallory)],
    signed: new Set([alice.id]),
  })
  assert.match(problem, /m1 is signed for mallory, who has not signed/)
})

test("contribution: a forged author email with the owner's, a bot's or a signer's address", () => {
  // The author email decides nothing. Unsigned, the commits fail; signed by
  // mallory's key, they count for mallory, who has not signed.
  for (const forged of [owner, bot, bob]) {
    const unsigned = contributionProblems({
      pullAuthor: alice,
      commits: [commit('f1', forged, { verified: false })],
      signed: new Set([alice.id, bob.id]),
    })
    assert.match(unsigned[0], /f1 has no signature GitHub verified/)
    const byMallory = contributionProblems({
      pullAuthor: alice,
      commits: [commit('f2', mallory, { author: forged })],
      signed: new Set([alice.id, bob.id]),
    })
    assert.match(byMallory[0], /f2 is signed for mallory/)
  }
})

test("contribution: the owner's verified commits count, the listed bots' do not", () => {
  const problems = contributionProblems({
    pullAuthor: alice,
    commits: [commit('o1', owner), commit('b1', bot), commit('b2', actions)],
    signed: new Set([alice.id]),
  })
  assert.equal(problems.length, 2)
  assert.match(problems[0], /b1 is signed for dependabot\[bot\], who has not signed/)
  assert.match(problems[1], /b2 is signed for github-actions\[bot\], who has not signed/)
})

test('contribution: an unknown app account is not exempt as committer', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('x1', unknownApp)],
    signed: new Set([alice.id]),
  })
  assert.match(problem, /x1 is signed for some-app\[bot\], who has not signed/)
})

test('contribution: an account without an ID counts as unlinked', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('n1', { login: 'ghost' })],
    signed: new Set([alice.id]),
  })
  assert.match(problem, /n1 is not linked/)
})

test('contribution: a web editor commit counts only for the pull request author', () => {
  const signed = new Set([alice.id, bob.id])
  const verdict = (author) =>
    contributionProblems({ pullAuthor: alice, commits: [commit('w1', flow, { author })], signed })
  assert.deepEqual(verdict(alice), [])
  // Another signer, the owner or a bot as author: refused, as the author
  // account of a web-flow commit is not proof of authorship.
  for (const author of [bob, owner, bot]) {
    assert.match(verdict(author)[0], /w1 was made in GitHub's web editor by another account/)
  }
  assert.match(verdict(null)[0], /w1 is not linked/)
})

test('contribution: no signature file is read for the author of a web-flow commit', () => {
  const accounts = accountsToCheck({
    pullAuthor: alice,
    commits: [commit('w1', flow, { author: bob }), commit('c1', mallory), commit('o1', owner)],
  })
  assert.deepEqual(
    accounts.map((a) => a.id),
    [alice.id, mallory.id],
  )
})

test('evidence matches the current agreement, the account and the exact file text', () => {
  const record = { id: alice.id, agreementVersion, agreementSha256, signatureFile: signed(alice) }
  assert.ok(evidenceMatches(record, alice, signed(alice)))
  assert.ok(!evidenceMatches(record, bob, signed(alice)))
  assert.ok(!evidenceMatches(record, alice, signed(alice, '2026-12-02')))
  assert.ok(!evidenceMatches({ ...record, agreementVersion: 0 }, alice, signed(alice)))
  assert.ok(!evidenceMatches({ ...record, agreementSha256: 'f' }, alice, signed(alice)))
  assert.ok(!evidenceMatches(null, alice, signed(alice)))
})

test('the comment shows the expected file built from the account, without markup', () => {
  const body = commentBody({
    agreementUrl: 'https://example.test/CLA.md',
    contributingUrl: 'https://example.test/CONTRIBUTING.md',
    problems: ['p'],
    signer: { login: 'Alice<b>`@x', id: 7 },
    today,
  })
  assert.ok(body.includes(`\`${signaturePath('Alicebx')}\``))
  assert.ok(body.includes(signed({ login: 'Alicebx', id: 7 }).trimEnd()))
  assert.doesNotMatch(body, /<b>|@x/)
})

// A GitHub API with the calls run() makes, over in-memory state. `files` maps
// `ref:path` to file text, or to a contents API answer for other types.
function fakeGitHub({
  pull,
  commits,
  changed = [],
  files = {},
  comments = [],
  branch = true,
  evidence = {},
  conflicts = 0,
}) {
  const state = {
    branch,
    evidence: { ...evidence },
    conflicts,
    statuses: [],
    created: [],
    updated: [],
    writes: 0,
    reads: [],
  }
  const status = (code) => Object.assign(new Error(`HTTP ${code}`), { status: code })
  const encode = (text) => Buffer.from(text).toString('base64')
  const github = {
    paginate: async (method, params) => (await method(params)).data,
    rest: {
      pulls: { get: async () => ({ data: pull }) },
      issues: {
        listComments: async () => ({ data: comments }),
        createComment: async ({ body }) => state.created.push(body),
        updateComment: async ({ comment_id, body }) => state.updated.push({ comment_id, body }),
      },
      git: {
        getRef: async ({ ref }) => {
          assert.equal(ref, `heads/${evidenceBranch}`)
          if (!state.branch) throw status(404)
          return { data: {} }
        },
        createTree: async ({ tree }) => {
          state.pendingTree = tree
          return { data: { sha: 'tree1' } }
        },
        createCommit: async ({ parents }) => {
          assert.deepEqual(parents, [])
          return { data: { sha: 'commit1' } }
        },
        createRef: async ({ ref }) => {
          assert.equal(ref, `refs/heads/${evidenceBranch}`)
          state.branch = true
          for (const entry of state.pendingTree) state.evidence[entry.path] = entry.content
        },
      },
      repos: {
        getContent: async ({ path, ref }) => {
          state.reads.push(`${ref}:${path}`)
          if (path === 'CLA.md') return { data: { sha: 'blob-cla', type: 'file', path } }
          const text = ref === evidenceBranch ? state.evidence[path] : files[`${ref}:${path}`]
          if (text === undefined && ref === evidenceBranch && state.branch) {
            const listing = Object.keys(state.evidence)
              .filter((key) => key.startsWith(`${path}/`))
              .map((key) => ({ type: 'file', path: key }))
            if (listing.length > 0) return { data: listing }
          }
          if (text === undefined) throw status(404)
          if (typeof text !== 'string') return { data: text }
          return { data: { sha: 'blob', type: 'file', path, content: encode(text) } }
        },
        createOrUpdateFileContents: async ({ path, sha, content, branch }) => {
          assert.equal(branch, evidenceBranch)
          assert.equal(sha, undefined)
          state.writes++
          if (state.conflicts > 0) {
            state.conflicts--
            throw status(409)
          }
          state.evidence[path] = Buffer.from(content, 'base64').toString()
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
            data: { commits: listed.slice(0, 250), total_commits: listed.length, files: changed },
          }
        },
      },
    },
  }
  return { github, state }
}

const context = (number, action = 'opened') => ({
  repo: { owner: 'SvenAndBits', repo: 'distributed-sbx' },
  payload: { action, pull_request: { number }, repository: { default_branch: 'main' } },
})
const core = {
  failed: [],
  info() {},
  setFailed(message) {
    this.failed.push(message)
  },
}
const pullOf = (user, head, merged = false) => ({
  user,
  head: { sha: head },
  base: { sha: 'base' },
  merged,
})
const code = [{ filename: 'daemon/main.go', status: 'modified' }]
const onMain = (...users) =>
  Object.fromEntries(users.map((u) => [`main:${signaturePath(u.login)}`, signed(u)]))
// The evidence a merged signing pull request of each user left.
const recorded = (...users) =>
  Object.fromEntries(
    users.map((u) => [
      evidencePath(u.login, `sig-${u.id}`),
      JSON.stringify({ id: u.id, agreementVersion, agreementSha256, signatureFile: signed(u) }),
    ]),
  )
const signing = (merged) => ({
  pull: pullOf(alice, 's2', merged),
  commits: [commit('s1', alice), commit('s2', alice)],
  changed: [added(alice)],
  files: { [`s2:${signaturePath(alice.login)}`]: signed(alice) },
  branch: false,
})

test('run: a valid open signing pull request passes and stores nothing', async () => {
  const { github, state } = fakeGitHub(signing(false))
  await run({ github, context: context(3), core, now })
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.context, s.state]),
    [['s2', statusContext, 'success']],
  )
  assert.equal(state.created.length, 0)
  assert.equal(state.branch, false)
  assert.equal(state.writes, 0)
})

test('run: a merged signing pull request stores its evidence once, in its own file', async () => {
  const { github, state } = fakeGitHub(signing(true))
  await run({ github, context: context(3, 'closed'), core, now })
  assert.equal(state.statuses.length, 0)
  const path = evidencePath('Alice', 's2')
  assert.equal(path, 'signatures/alice/s2.json')
  assert.deepEqual(JSON.parse(state.evidence[path]), {
    login: 'Alice',
    id: 7,
    pullRequest: 3,
    commit: 's2',
    signatureFile: signed(alice),
    signature: verification(true).signature,
    payload: verification(true).payload,
    verifiedAt: '2026-12-03T10:00:00Z',
    agreementVersion,
    agreementSha256,
    agreementBlob: 'blob-cla',
  })
  // A second run of the same merge adds nothing.
  const again = fakeGitHub({ ...signing(true), branch: true, evidence: state.evidence })
  await run({ github: again.github, context: context(3, 'closed'), core, now })
  assert.equal(again.state.writes, 0)
})

test('run: a conflicting evidence write is read and written again', async () => {
  const { github, state } = fakeGitHub({ ...signing(true), branch: true, conflicts: 2 })
  await run({ github, context: context(3, 'closed'), core, now })
  assert.equal(state.writes, 3)
  assert.ok(state.evidence[evidencePath('alice', 's2')])
})

test('run: a closed signing pull request that was not merged stores nothing', async () => {
  const { github, state } = fakeGitHub(signing(false))
  await run({ github, context: context(3, 'closed'), core, now })
  assert.equal(state.branch, false)
  assert.equal(state.statuses.length, 0)
})

test('run: an invalid signing pull request fails, also when merged stores nothing', async () => {
  const invalid = (merged) => ({
    ...signing(merged),
    commits: [commit('s1', alice), commit('s2', alice, { verified: false })],
  })
  const open = fakeGitHub(invalid(false))
  await run({ github: open.github, context: context(3), core, now })
  assert.equal(open.state.statuses[0].state, 'failure')
  assert.match(open.state.created[0], /s2 has no signature GitHub verified/)
  assert.ok(open.state.created[0].includes(signed(alice).trimEnd()))
  const merged = fakeGitHub(invalid(true))
  core.failed = []
  await run({ github: merged.github, context: context(3, 'closed'), core, now })
  assert.equal(merged.state.branch, false)
  assert.equal(core.failed.length, 1)
  assert.match(merged.state.created[0], /merged, but its signature is not recorded/)
  assert.match(merged.state.created[0], /new signing pull request/)
})

test('run: a signature path that is not a regular file fails cleanly', async () => {
  const path = signaturePath(alice.login)
  for (const answer of [
    [{ type: 'file', path: `${path}/x` }],
    { type: 'submodule', path },
    { type: 'symlink', path },
    { type: 'file', path: 'CLA.md', content: '' },
  ]) {
    const { github, state } = fakeGitHub({
      ...signing(false),
      files: { [`s2:${path}`]: answer },
    })
    await run({ github, context: context(3), core, now })
    assert.equal(state.statuses[0].state, 'failure')
    assert.match(state.created[0], /regular file/)
  }
})

test('run: a signer with verified commits passes; files are read from the default branch', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a1'),
    commits: [commit('a1', alice)],
    changed: code,
    files: { ...onMain(alice), [`a1:${signaturePath(alice.login)}`]: signed(alice) },
    evidence: recorded(alice),
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.statuses[0].state, 'success')
  assert.deepEqual(state.reads.slice(0, 1), [`main:${signaturePath(alice.login)}`])
  assert.ok(state.reads.slice(1).every((r) => r.startsWith(`${evidenceBranch}:`)))
})

test('run: a signature file on the default branch without matching evidence does not count', async () => {
  for (const evidence of [{}, recorded({ ...alice, login: 'Alice' }, bob)]) {
    const stale = Object.fromEntries(
      Object.entries(evidence).map(([k, v]) => [k, v.replace('2026-12-03', '2026-12-02')]),
    )
    const { github, state } = fakeGitHub({
      pull: pullOf(alice, 'a1'),
      commits: [commit('a1', alice)],
      changed: code,
      files: onMain(alice),
      evidence: stale,
    })
    await run({ github, context: context(4), core, now })
    assert.equal(state.statuses[0].state, 'failure')
    assert.match(state.created[0], /Alice has not signed/)
  }
})

test('run: an unsigned author fails with one comment that carries the template', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a2'),
    commits: [commit('a1', alice), commit('a2', alice)],
    changed: code,
    // A signature file on the pull request's own branch does not count.
    files: { [`a2:${signaturePath(alice.login)}`]: signed(alice) },
  })
  await run({ github, context: context(4), core, now })
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.state]),
    [['a2', 'failure']],
  )
  assert.equal(state.created.length, 1)
  assert.ok(state.created[0].includes(signaturePath(alice.login)))
  assert.ok(state.created[0].includes(signed(alice).trimEnd()))
})

test('run: a signature file of an older agreement version does not count', async () => {
  const old = signed(alice).replace(`version: ${agreementVersion}`, 'version: 0')
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a1'),
    commits: [commit('a1', alice)],
    changed: code,
    files: { [`main:${signaturePath(alice.login)}`]: old },
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.statuses[0].state, 'failure')
  assert.match(state.created[0], /Alice has not signed/)
})

test('run: a commit verified for a non-signer fails', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'm1'),
    commits: [commit('m1', mallory)],
    changed: code,
    files: onMain(alice),
    evidence: recorded(alice),
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.statuses[0].state, 'failure')
  assert.match(state.created[0], /m1 is signed for mallory/)
})

test('run: the existing comment of the workflow account is updated, not another one', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a1'),
    commits: [commit('a1', alice)],
    changed: code,
    files: onMain(alice),
    evidence: recorded(alice),
    comments: [
      { id: 60, user: { ...bot, login: 'other[bot]' }, body: '<!-- cla-check --> fake' },
      { id: 61, user: { login: commenter, type: 'Bot' }, body: '<!-- cla-check --> old' },
    ],
  })
  await run({ github, context: context(4), core, now })
  assert.deepEqual(
    state.updated.map((u) => u.comment_id),
    [61],
  )
  assert.equal(state.created.length, 0)
  assert.equal(state.statuses[0].state, 'success')
})

test('run: more than 250 commits fail on the head', async () => {
  const commits = Array.from({ length: 301 }, (_, i) => commit(`c${i}`, alice))
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'c300'),
    commits,
    changed: code,
    files: onMain(alice),
    evidence: recorded(alice),
  })
  await run({ github, context: context(4), core, now })
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.state]),
    [['c300', 'failure']],
  )
  assert.match(state.created[0], /more than 250 commits/)
})

test('run: 300 changed files fail, as the list may be cut off', async () => {
  const changed = Array.from({ length: 300 }, (_, i) => ({ filename: `f${i}`, status: 'added' }))
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a1'),
    commits: [commit('a1', alice)],
    changed,
    files: onMain(alice),
    evidence: recorded(alice),
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.statuses[0].state, 'failure')
  assert.match(state.created[0], /300 or more files/)
})

test('run: a head that moved after it was read is not evaluated or reported here', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'h1'),
    commits: [commit('h1', alice), commit('h2', mallory, { verified: false })],
    changed: code,
    files: onMain(alice),
    evidence: recorded(alice),
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.compared, 'base...h1')
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.state]),
    [['h1', 'success']],
  )
})

test("run: the owner's and the listed bots' pull requests are exempt", async () => {
  for (const author of [owner, bot, actions]) {
    const { github, state } = fakeGitHub({
      pull: pullOf(author, 'o1'),
      commits: [commit('o1', author, { verified: false })],
      changed: [...code, added(bob)],
    })
    await run({ github, context: context(5), core, now })
    assert.equal(state.statuses[0].state, 'success')
    assert.deepEqual(state.reads, [])
  }
})

test('run: an unknown app account is not exempt as pull request author', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(unknownApp, 'x1'),
    commits: [commit('x1', unknownApp)],
    changed: code,
  })
  await run({ github, context: context(6), core, now })
  assert.equal(state.statuses[0].state, 'failure')
  assert.match(state.created[0], /some-app\[bot\] has not signed/)
})
