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
  commenter,
  contributionProblems,
  evidenceBranch,
  evidencePath,
  run,
  signatureFiles,
  signaturePath,
  signatureProblem,
  signatureText,
  signingProblems,
  statusContext,
  webFlow,
} from './check.mjs'

const read = (path) => readFileSync(new URL(path, import.meta.url))
const ownerId = 1
const owner = { id: ownerId, login: 'SvenAndBits', type: 'User' }
const bot = { id: 49699333, login: 'dependabot[bot]', type: 'Bot' }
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
  assert.match(signatureProblem(signed(alice), bob, today), /names Alice/)
  assert.match(signatureProblem(signed({ ...alice, id: 70 }), alice, today), /account ID 70/)
  const old = signed(alice).replace(`version: ${agreementVersion}`, 'version: 0')
  assert.match(signatureProblem(old, alice, today), /agreement version 0/)
  const otherText = signed(alice).replace(agreementSha256, 'f'.repeat(64))
  assert.match(signatureProblem(otherText, alice, today), /current agreement is version/)
  assert.match(signatureProblem(signed(alice, '2026-12-01'), alice, today), /date 2026-12-01/)
  assert.match(signatureProblem(signed(alice, '2026-12-05'), alice, today), /date 2026-12-05/)
  assert.match(signatureProblem(signed(alice, '2026-02-30'), alice, today), /date 2026-02-30/)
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
  assert.match(problems({ files: [added(alice, 'removed')] })[0], /removed/)
  assert.match(problems({ signature: signed({ ...alice, id: 70 }) })[0], /account ID 70/)
  assert.match(
    problems({ signature: signed(alice).replace(agreementSha256, '0'.repeat(64)) })[0],
    /current agreement/,
  )
  assert.match(problems({ commits: [commit('s1', alice, { verified: false })] })[0], /s1.*unsigned/)
  assert.match(problems({ commits: [commit('s1', bob, { author: alice })] })[0], /s1.*for bob/)
  assert.match(problems({ commits: [commit('s1', flow, { author: alice })] })[0], /web editor/)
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
    ownerId,
    signed: new Set([alice.id, bob.id]),
  })
  assert.deepEqual(problems, [])
})

test('contribution: an unsigned author fails', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('a1', alice)],
    ownerId,
    signed: new Set(),
  })
  assert.match(problem, /Alice has not signed/)
})

test('contribution: an unverified commit fails, also with a signer as committer', () => {
  const problems = contributionProblems({
    pullAuthor: alice,
    commits: [commit('a1', alice, { verified: false })],
    ownerId,
    signed: new Set([alice.id]),
  })
  assert.equal(problems.length, 1)
  assert.match(problems[0], /a1 has no signature GitHub verified \(unsigned\)/)
})

test('contribution: a commit verified for a non-signer fails', () => {
  const [problem] = contributionProblems({
    pullAuthor: alice,
    commits: [commit('m1', mallory)],
    ownerId,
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
      ownerId,
      signed: new Set([alice.id, bob.id]),
    })
    assert.match(unsigned[0], /f1 has no signature GitHub verified/)
    const byMallory = contributionProblems({
      pullAuthor: alice,
      commits: [commit('f2', mallory, { author: forged })],
      ownerId,
      signed: new Set([alice.id, bob.id]),
    })
    assert.match(byMallory[0], /f2 is signed for mallory/)
  }
})

test('contribution: verified commits of the owner and bots count', () => {
  const problems = contributionProblems({
    pullAuthor: alice,
    commits: [commit('o1', owner), commit('b1', bot), commit('b2', flow, { author: bot })],
    ownerId,
    signed: new Set([alice.id]),
  })
  assert.deepEqual(problems, [])
})

test('contribution: a web editor commit counts only for the pull request author', () => {
  const signed = new Set([alice.id, bob.id])
  const own = contributionProblems({
    pullAuthor: alice,
    commits: [commit('w1', flow, { author: alice })],
    ownerId,
    signed,
  })
  assert.deepEqual(own, [])
  // Another signer as author: refused, as the author account of a web-flow
  // commit is not proof of authorship.
  const other = contributionProblems({
    pullAuthor: alice,
    commits: [commit('w2', flow, { author: bob })],
    ownerId,
    signed,
  })
  assert.match(other[0], /w2 was made in GitHub's web editor by bob/)
  const unlinked = contributionProblems({
    pullAuthor: alice,
    commits: [commit('w3', flow, { author: null })],
    ownerId,
    signed,
  })
  assert.match(unlinked[0], /w3 is not linked/)
})

test('contribution: no signature file is read for the author of a web-flow commit', () => {
  const accounts = accountsToCheck({
    pullAuthor: alice,
    commits: [commit('w1', flow, { author: bob }), commit('c1', mallory)],
    ownerId,
  })
  assert.deepEqual(
    accounts.map((a) => a.id),
    [alice.id, mallory.id],
  )
})

// A GitHub API with the calls run() makes, over in-memory state. `files` maps
// `ref:path` to file text.
function fakeGitHub({
  pull,
  commits,
  changed = [],
  files = {},
  comments = [],
  branch = true,
  evidence,
  conflicts = 0,
}) {
  const state = {
    branch,
    evidence,
    evidenceSha: evidence ? 'file0' : undefined,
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
          state.pendingTree = JSON.parse(tree[0].content)
          return { data: { sha: 'tree1' } }
        },
        createCommit: async ({ parents }) => {
          assert.deepEqual(parents, [])
          return { data: { sha: 'commit1' } }
        },
        createRef: async ({ ref }) => {
          assert.equal(ref, `refs/heads/${evidenceBranch}`)
          state.branch = true
          state.evidence = state.pendingTree
          state.evidenceSha = 'file1'
        },
      },
      repos: {
        getContent: async ({ path, ref }) => {
          state.reads.push(`${ref}:${path}`)
          if (path === 'CLA.md') return { data: { sha: 'blob-cla', content: encode('') } }
          if (ref === evidenceBranch) {
            assert.equal(path, evidencePath)
            if (!state.evidence) throw status(404)
            return {
              data: { sha: state.evidenceSha, content: encode(JSON.stringify(state.evidence)) },
            }
          }
          const text = files[`${ref}:${path}`]
          if (text === undefined) throw status(404)
          return { data: { sha: 'blob', content: encode(text) } }
        },
        createOrUpdateFileContents: async ({ sha, content, branch }) => {
          assert.equal(branch, evidenceBranch)
          state.writes++
          if (state.conflicts > 0) {
            state.conflicts--
            state.evidence ??= { signatures: [] }
            state.evidenceSha = `file-moved-${state.conflicts}`
            throw status(409)
          }
          assert.equal(sha, state.evidenceSha)
          state.evidence = JSON.parse(Buffer.from(content, 'base64').toString())
          state.evidenceSha = `file-${state.writes}`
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

const context = (number) => ({
  repo: { owner: 'SvenAndBits', repo: 'distributed-sbx' },
  payload: {
    pull_request: { number },
    repository: { default_branch: 'main', owner: { id: ownerId } },
  },
})
const core = { info() {} }
const pullOf = (user, head) => ({ user, head: { sha: head }, base: { sha: 'base' } })
const code = [{ filename: 'daemon/main.go', status: 'modified' }]
const onMain = (...users) =>
  Object.fromEntries(users.map((u) => [`main:${signaturePath(u.login)}`, signed(u)]))

test('run: a valid signing pull request passes and stores its evidence once', async () => {
  const setup = {
    pull: pullOf(alice, 's2'),
    commits: [commit('s1', alice), commit('s2', alice)],
    changed: [added(alice)],
    files: { [`s2:${signaturePath(alice.login)}`]: signed(alice) },
    branch: false,
  }
  const { github, state } = fakeGitHub(setup)
  await run({ github, context: context(3), core, now })
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.context, s.state]),
    [['s2', statusContext, 'success']],
  )
  assert.equal(state.created.length, 0)
  assert.deepEqual(state.evidence.signatures, [
    {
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
    },
  ])
  // A second run of the same head adds nothing.
  const again = fakeGitHub({ ...setup, branch: true, evidence: state.evidence })
  await run({ github: again.github, context: context(3), core, now })
  assert.equal(again.state.writes, 0)
  assert.equal(again.state.evidence.signatures.length, 1)
})

test('run: a conflicting evidence write is read and written again', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 's1'),
    commits: [commit('s1', alice)],
    changed: [added(alice)],
    files: { [`s1:${signaturePath(alice.login)}`]: signed(alice) },
    evidence: { signatures: [{ login: 'bob', commit: 'b0' }] },
    conflicts: 2,
  })
  await run({ github, context: context(3), core, now })
  assert.equal(state.writes, 3)
  assert.deepEqual(
    state.evidence.signatures.map((s) => s.commit),
    ['b0', 's1'],
  )
})

test('run: an invalid signing pull request fails and stores nothing', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 's1'),
    commits: [commit('s1', alice, { verified: false })],
    changed: [added(alice)],
    files: { [`s1:${signaturePath(alice.login)}`]: signed(alice) },
    branch: false,
  })
  await run({ github, context: context(3), core, now })
  assert.equal(state.statuses[0].state, 'failure')
  assert.equal(state.branch, false)
  assert.match(state.created[0], /s1 has no signature GitHub verified/)
})

test('run: a signer with verified commits passes; files are read from the default branch', async () => {
  const { github, state } = fakeGitHub({
    pull: pullOf(alice, 'a1'),
    commits: [commit('a1', alice)],
    changed: code,
    files: { ...onMain(alice), [`a1:${signaturePath(alice.login)}`]: signed(alice) },
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.statuses[0].state, 'success')
  assert.deepEqual(state.reads, [`main:${signaturePath(alice.login)}`])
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
  })
  await run({ github, context: context(4), core, now })
  assert.equal(state.compared, 'base...h1')
  assert.deepEqual(
    state.statuses.map((s) => [s.sha, s.state]),
    [['h1', 'success']],
  )
})

test("run: the owner's and a bot's pull requests are exempt", async () => {
  for (const author of [owner, bot]) {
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
