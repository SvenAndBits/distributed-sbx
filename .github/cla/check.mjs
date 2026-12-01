// The contributor agreement check, run by .github/workflows/cla.yml through
// actions/github-script. The workflow loads this file from the default
// branch, never from the pull request.

export const sentence = 'I have read the CLA Document and I hereby sign the CLA'
export const agreementVersion = 1
export const statusContext = 'CLA'
export const signaturesBranch = 'cla-signatures'
export const signaturesPath = 'signatures/cla.json'
const marker = '<!-- cla-check -->'

// Who still has to act on a pull request. `commits` are entries of the pulls
// commits API: `author` is the GitHub account linked to the commit's author
// email, or null when no account is linked. The repository owner and accounts
// of type Bot are exempt.
export function evaluate({ commits, ownerId, signatures }) {
  const signed = new Set(signatures.map((s) => s.id))
  const unlinked = []
  const missing = new Map()
  for (const commit of commits) {
    const author = commit.author
    if (!author) {
      unlinked.push(commit.sha)
      continue
    }
    if (author.id === ownerId || author.type === 'Bot' || signed.has(author.id)) continue
    missing.set(author.id, { id: author.id, login: author.login })
  }
  return { unlinked, missing: [...missing.values()] }
}

// Signatures to record: comments that are exactly the sentence (trimmed,
// case-insensitive) by an account in `missing`, the first comment per account.
export function newSignatures({ comments, missing, pullRequest, now }) {
  const wanted = new Map(missing.map((m) => [m.id, m]))
  const found = new Map()
  for (const comment of comments) {
    const id = comment.user?.id
    if (!wanted.has(id) || found.has(id)) continue
    if (comment.body.trim().toLowerCase() !== sentence.toLowerCase()) continue
    found.set(id, {
      login: comment.user.login,
      id,
      pullRequest,
      commentId: comment.id,
      signedAt: now,
      agreementVersion,
    })
  }
  return [...found.values()]
}

export function commentBody({ agreementUrl, unlinked, missing }) {
  if (unlinked.length === 0 && missing.length === 0) {
    return `${marker}\nAll commit authors have signed the [contributor agreement](${agreementUrl}).`
  }
  const lines = [marker]
  if (missing.length > 0) {
    lines.push(
      `Before this pull request can be reviewed, every commit author must sign the [contributor agreement](${agreementUrl}). To sign, post this comment, alone:`,
      '',
      '```',
      sentence,
      '```',
      '',
      `Not signed: ${missing.map((m) => `@${m.login}`).join(', ')}`,
    )
  }
  if (unlinked.length > 0) {
    if (missing.length > 0) lines.push('')
    lines.push(
      `These commits have an author email that is not linked to a GitHub account, so no signature can be matched to them: ${unlinked.join(', ')}. Add the email to your GitHub account or rewrite the commits with a linked email.`,
    )
  }
  lines.push('', 'Comment `recheck` to run the check again.')
  return lines.join('\n')
}

async function readSignatures(github, repo) {
  try {
    const { data } = await github.rest.repos.getContent({
      ...repo,
      path: signaturesPath,
      ref: signaturesBranch,
    })
    return {
      sha: data.sha,
      signatures: JSON.parse(Buffer.from(data.content, 'base64').toString()).signatures,
    }
  } catch (error) {
    // Missing file: the first signature creates it.
    if (error.status === 404) return { sha: undefined, signatures: [] }
    throw error
  }
}

async function recordSignatures(github, repo, additions) {
  for (let attempt = 0; ; attempt++) {
    const { sha, signatures } = await readSignatures(github, repo)
    const known = new Set(signatures.map((s) => s.id))
    const fresh = additions.filter((s) => !known.has(s.id))
    if (fresh.length === 0) return
    const content = `${JSON.stringify({ signatures: [...signatures, ...fresh] }, null, 2)}\n`
    try {
      await github.rest.repos.createOrUpdateFileContents({
        ...repo,
        path: signaturesPath,
        branch: signaturesBranch,
        sha,
        message: `chore: record contributor agreement signature of ${fresh.map((s) => s.login).join(', ')}`,
        content: Buffer.from(content).toString('base64'),
      })
      return
    } catch (error) {
      // 409: another run changed the file since it was read. Read it again once.
      if (error.status === 409 && attempt === 0) continue
      throw error
    }
  }
}

export async function run({ github, context, core }) {
  const repo = context.repo
  const number = context.payload.pull_request?.number ?? context.payload.issue.number
  const { data: pull } = await github.rest.pulls.get({ ...repo, pull_number: number })
  const agreementUrl = `https://github.com/${repo.owner}/${repo.repo}/blob/${context.payload.repository.default_branch}/CLA.md`

  const commits = await github.paginate(github.rest.pulls.listCommits, {
    ...repo,
    pull_number: number,
    per_page: 100,
  })
  const ownerId = context.payload.repository.owner.id
  let { signatures } = await readSignatures(github, repo)
  let result = evaluate({ commits, ownerId, signatures })

  const comments = await github.paginate(github.rest.issues.listComments, {
    ...repo,
    issue_number: number,
    per_page: 100,
  })
  const additions = newSignatures({
    comments,
    missing: result.missing,
    pullRequest: number,
    now: new Date().toISOString(),
  })
  if (additions.length > 0) {
    await recordSignatures(github, repo, additions)
    signatures = [...signatures, ...additions]
    result = evaluate({ commits, ownerId, signatures })
  }

  const passed = result.unlinked.length === 0 && result.missing.length === 0
  const body = commentBody({ agreementUrl, ...result })
  const existing = comments.find((c) => c.user?.type === 'Bot' && c.body.includes(marker))
  if (existing) {
    if (existing.body !== body)
      await github.rest.issues.updateComment({ ...repo, comment_id: existing.id, body })
  } else if (!passed) {
    await github.rest.issues.createComment({ ...repo, issue_number: number, body })
  }

  await github.rest.repos.createCommitStatus({
    ...repo,
    sha: pull.head.sha,
    context: statusContext,
    state: passed ? 'success' : 'failure',
    target_url: agreementUrl,
    description: passed
      ? 'All commit authors have signed the contributor agreement'
      : `Not signed: ${result.missing.length}, commits without a linked account: ${result.unlinked.length}`,
  })
  core.info(`${statusContext}: ${passed ? 'success' : 'failure'}`)
}
