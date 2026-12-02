// The contributor agreement check, run by .github/workflows/cla.yml through
// actions/github-script. The workflow loads this file from the default
// branch, never from the pull request.

export const sentence = 'I have read the CLA Document and I hereby sign the CLA'
// The version of CLA.md, the date it takes effect and the SHA-256 of its text.
// CLA.md states the version and the date; check.test.mjs fails when CLA.md
// changes and these do not. A new text is a new version with a new date: only
// signatures of the current version count, and only comments made or last
// edited on or after its date sign it.
export const agreementVersion = 1
export const agreementEffective = '2026-12-02'
export const agreementSha256 = 'afaf3a76e13dddb5cf8b0bd4792ac086dbe9bb7bb8f728298a35e3b4a9c581d4'
export const statusContext = 'CLA'
export const signaturesBranch = 'cla-signatures'
export const signaturesPath = 'signatures/cla.json'
// The account the workflow token comments as.
export const commenter = 'github-actions[bot]'
// The compare API lists at most this many commits without pagination.
export const commitListLimit = 250
// Attempts to write the signatures file when another run changed it meanwhile.
const writeAttempts = 3
const marker = '<!-- cla-check -->'

const exempt = (user, ownerId) => user.id === ownerId || user.type === 'Bot'

// What keeps a pull request from passing. The only identity GitHub
// authenticates is the pull request's author; a commit's `author` is the
// account its author email belongs to, which anyone can write into a commit.
// So:
// - The pull request author signs, unless it is the repository owner or a Bot
//   account.
// - A commit attributed to the pull request author is covered by that.
// - A commit attributed to the owner or a Bot in someone else's pull request
//   counts only when GitHub shows its signature as verified. GitHub verifies
//   the signature against the committer, not the author, so this refuses
//   unsigned commits that only carry such an email; it does not prove who
//   wrote the commit.
// - A commit attributed to any other account counts when that account has
//   signed.
// - In every case the pull request author has signed, unless exempt, and
//   vouches for every commit in the pull request.
// - A commit with no linked account cannot be attributed and fails.
export function evaluate({ pullAuthor, commits, ownerId, signatures }) {
  const signed = new Set(
    signatures.filter((s) => s.agreementVersion === agreementVersion).map((s) => s.id),
  )
  const missing = new Map()
  const unlinked = []
  const unverified = []
  const authorExempt = exempt(pullAuthor, ownerId)
  if (!authorExempt && !signed.has(pullAuthor.id)) {
    missing.set(pullAuthor.id, { id: pullAuthor.id, login: pullAuthor.login })
  }
  for (const commit of commits) {
    const author = commit.author
    if (!author) unlinked.push(commit.sha)
    else if (author.id === pullAuthor.id) continue
    else if (exempt(author, ownerId)) {
      if (!authorExempt && commit.commit?.verification?.verified !== true)
        unverified.push(commit.sha)
    } else if (!signed.has(author.id))
      missing.set(author.id, { id: author.id, login: author.login })
  }
  return { missing: [...missing.values()], unlinked, unverified }
}

// Signatures to record: comments that are exactly the sentence (trimmed,
// case-insensitive) by an account in `missing`, made or last edited on or after
// the date the agreement version takes effect; the first comment per account.
// An edited comment signs at the time of its last edit, `updated_at`.
export function newSignatures({
  comments,
  missing,
  pullRequest,
  agreementBlob,
  effective = agreementEffective,
}) {
  const wanted = new Set(missing.map((m) => m.id))
  const found = new Map()
  for (const comment of comments) {
    const id = comment.user?.id
    if (!wanted.has(id) || found.has(id)) continue
    if (comment.body.trim().toLowerCase() !== sentence.toLowerCase()) continue
    if (Date.parse(comment.updated_at) < Date.parse(effective)) continue
    found.set(id, {
      login: comment.user.login,
      id,
      pullRequest,
      commentId: comment.id,
      commentBody: comment.body,
      commentCreatedAt: comment.created_at,
      commentUpdatedAt: comment.updated_at,
      signedAt: comment.updated_at,
      agreementVersion,
      agreementBlob,
    })
  }
  return [...found.values()]
}

export function commentBody({ agreementUrl, missing, unlinked, unverified, tooManyCommits }) {
  if (!tooManyCommits && missing.length + unlinked.length + unverified.length === 0) {
    return `${marker}\nThe pull request author and every commit author have signed the [contributor agreement](${agreementUrl}).`
  }
  const sections = [marker]
  if (missing.length > 0) {
    sections.push(
      [
        `The pull request author and every commit author must sign the [contributor agreement](${agreementUrl}) before review. To sign, post this comment, alone:`,
        '',
        '```',
        sentence,
        '```',
        '',
        `Not signed: ${missing.map((m) => `@${m.login}`).join(', ')}`,
      ].join('\n'),
    )
  }
  if (unlinked.length > 0) {
    sections.push(
      `These commits have an author email that is not linked to a GitHub account: ${unlinked.join(', ')}. Add the email to your GitHub account or rewrite the commits with a linked email.`,
    )
  }
  if (unverified.length > 0) {
    sections.push(
      `These commits are attributed to the repository owner or a bot without a verified signature: ${unverified.join(', ')}. Rewrite them with your own author email.`,
    )
  }
  if (tooManyCommits) {
    sections.push(
      `This pull request has more than ${commitListLimit} commits, more than the check can list. Squash or split it.`,
    )
  }
  sections.push(
    'Co-authors named in `Co-authored-by:` trailers cannot be verified: the pull request author vouches for them. A co-author who wants to be recorded signs by posting the same comment.',
    'Comment `recheck` to run the check again.',
  )
  return sections.join('\n\n')
}

const notFound = (error) => error.status === 404

// The signatures file on its branch. `branch` is false when the branch does not
// exist, `sha` undefined when the file does not.
async function readSignatures(github, repo) {
  try {
    await github.rest.git.getRef({ ...repo, ref: `heads/${signaturesBranch}` })
  } catch (error) {
    if (notFound(error)) return { branch: false, sha: undefined, signatures: [] }
    throw error
  }
  try {
    const { data } = await github.rest.repos.getContent({
      ...repo,
      path: signaturesPath,
      ref: signaturesBranch,
    })
    const content = JSON.parse(Buffer.from(data.content, 'base64').toString())
    return { branch: true, sha: data.sha, signatures: content.signatures }
  } catch (error) {
    if (notFound(error)) return { branch: true, sha: undefined, signatures: [] }
    throw error
  }
}

// Creates the branch as a commit without parents that holds only the file.
async function createBranch(github, repo, content, message) {
  const { data: tree } = await github.rest.git.createTree({
    ...repo,
    tree: [{ path: signaturesPath, mode: '100644', type: 'blob', content }],
  })
  const { data: commit } = await github.rest.git.createCommit({
    ...repo,
    message,
    tree: tree.sha,
    parents: [],
  })
  await github.rest.git.createRef({
    ...repo,
    ref: `refs/heads/${signaturesBranch}`,
    sha: commit.sha,
  })
}

async function recordSignatures(github, repo, additions) {
  for (let attempt = 1; ; attempt++) {
    const { branch, sha, signatures } = await readSignatures(github, repo)
    const known = new Set(
      signatures.filter((s) => s.agreementVersion === agreementVersion).map((s) => s.id),
    )
    const fresh = additions.filter((s) => !known.has(s.id))
    if (fresh.length === 0) return
    const content = `${JSON.stringify({ signatures: [...signatures, ...fresh] }, null, 2)}\n`
    const message = `chore: record contributor agreement signature of ${fresh.map((s) => s.login).join(', ')}`
    try {
      if (branch) {
        await github.rest.repos.createOrUpdateFileContents({
          ...repo,
          path: signaturesPath,
          branch: signaturesBranch,
          sha,
          message,
          content: Buffer.from(content).toString('base64'),
        })
      } else {
        await createBranch(github, repo, content, message)
      }
      return
    } catch (error) {
      // Another run changed the file (409), created it (422 with no sha) or
      // created the branch (422) since it was read: read it again.
      const conflict = error.status === 409 || (error.status === 422 && sha === undefined)
      if (!conflict || attempt === writeAttempts) throw error
    }
  }
}

export async function run({ github, context, core }) {
  const repo = context.repo
  const defaultBranch = context.payload.repository.default_branch
  const ownerId = context.payload.repository.owner.id
  const number = context.payload.pull_request?.number ?? context.payload.issue.number
  const agreementUrl = `https://github.com/${repo.owner}/${repo.repo}/blob/${defaultBranch}/CLA.md`

  // The head commit this run evaluates and reports on: the commits are those
  // of this SHA, and the status goes to this SHA. A push after this read starts
  // a newer run, which reports on the newer head.
  const { data: pull } = await github.rest.pulls.get({ ...repo, pull_number: number })
  const headSha = pull.head.sha
  const { data: comparison } = await github.rest.repos.compareCommitsWithBasehead({
    ...repo,
    basehead: `${pull.base.sha}...${headSha}`,
  })
  const commits = comparison.commits
  const tooManyCommits = comparison.total_commits > commits.length

  let { signatures } = await readSignatures(github, repo)
  let result = evaluate({ pullAuthor: pull.user, commits, ownerId, signatures })

  const comments = await github.paginate(github.rest.issues.listComments, {
    ...repo,
    issue_number: number,
    per_page: 100,
  })
  if (result.missing.length > 0) {
    const signing = comments.some((c) => c.body.trim().toLowerCase() === sentence.toLowerCase())
    const agreementBlob = signing
      ? (await github.rest.repos.getContent({ ...repo, path: 'CLA.md', ref: defaultBranch })).data
          .sha
      : undefined
    const additions = newSignatures({
      comments,
      missing: result.missing,
      pullRequest: number,
      agreementBlob,
    })
    if (additions.length > 0) {
      await recordSignatures(github, repo, additions)
      signatures = [...signatures, ...additions]
      result = evaluate({ pullAuthor: pull.user, commits, ownerId, signatures })
    }
  }

  const failures = result.missing.length + result.unlinked.length + result.unverified.length
  const passed = !tooManyCommits && failures === 0
  const body = commentBody({ agreementUrl, ...result, tooManyCommits })
  const existing = comments.find((c) => c.user?.login === commenter && c.body.includes(marker))
  if (existing) {
    if (existing.body !== body) {
      await github.rest.issues.updateComment({ ...repo, comment_id: existing.id, body })
    }
  } else if (!passed) {
    await github.rest.issues.createComment({ ...repo, issue_number: number, body })
  }

  let description = 'The contributor agreement is signed for every commit'
  if (tooManyCommits) description = `More than ${commitListLimit} commits`
  else if (!passed) {
    description = `Not signed: ${result.missing.length}, unlinked commits: ${result.unlinked.length}, unverified commits: ${result.unverified.length}`
  }
  await github.rest.repos.createCommitStatus({
    ...repo,
    sha: headSha,
    context: statusContext,
    state: passed ? 'success' : 'failure',
    target_url: agreementUrl,
    description,
  })
  core.info(`${statusContext} on ${headSha}: ${passed ? 'success' : 'failure'}`)
}
