// The contributor agreement check, run by .github/workflows/cla.yml through
// actions/github-script. The workflow loads this file from the default
// branch, never from the pull request
// (docs/idl/0117-sign-the-contributor-agreement-by-pull-request-with-a-signed-commit.md).

// The version of CLA.md, the date it takes effect and the SHA-256 of its text.
// CLA.md states the version and the date; check.test.mjs fails when CLA.md
// changes and these do not. A new text is a new version with a new date: only
// signature files of the current version count.
export const agreementVersion = 1
export const agreementEffective = '2026-12-02'
export const agreementSha256 = 'e4db9d83d473d5725af617c281428291f6a81bfccdd581309e7639cdc2d56e1e'
// The sentence of assent, as CLA.md section 7 states it.
export const assent =
  'I have read the Individual Contributor Licence Agreement of distributed-sbx and I sign it.'
// One signature file per signer, named by the lowercase login.
export const signaturesDir = '.github/cla/signatures'
export const statusContext = 'CLA'
// The branch that keeps the evidence of each signing commit; it survives the
// squash merge, which replaces the signed commit on the default branch.
export const evidenceBranch = 'cla-signatures'
export const evidencePath = 'signatures/cla.json'
// The account the workflow token comments as.
export const commenter = 'github-actions[bot]'
// The account GitHub commits as, and signs with, for commits made in its web
// interface.
export const webFlow = { login: 'web-flow', id: 19864447 }
// The compare API lists at most 250 commits without pagination and at most 300
// changed files; beyond either the check cannot see the whole pull request.
export const commitListLimit = 250
export const fileListLimit = 300
// Attempts to write the evidence file when another run changed it meanwhile.
const writeAttempts = 3
const marker = '<!-- cla-check -->'
const day = 24 * 60 * 60 * 1000

const exempt = (user, ownerId) => user.id === ownerId || user.type === 'Bot'
const isWebFlow = (user) => user?.id === webFlow.id && user.login === webFlow.login
export const signaturePath = (login) => `${signaturesDir}/${login.toLowerCase()}.md`

// The signature file, exactly as it must be.
export function signatureText({ login, id, date }) {
  return [
    '# Contributor agreement signature',
    '',
    assent,
    '',
    `- GitHub login: ${login}`,
    `- GitHub account ID: ${id}`,
    `- Agreement version: ${agreementVersion}`,
    `- Agreement SHA-256: ${agreementSha256}`,
    `- Date: ${date}`,
    '',
  ].join('\n')
}

// Why `text` is not a valid signature of the current agreement by `account`,
// or undefined when it is. Line endings are normalised and trailing blank
// space ignored; everything else must match the template. The date is a real
// day, on or after the date the version takes effect and not after `today`
// plus one day, for time zones ahead of UTC.
export function signatureProblem(text, account, today) {
  const normalised = text.replace(/\r\n/g, '\n').trimEnd()
  const field = (name) => normalised.match(new RegExp(`^- ${name}: (.*)$`, 'm'))?.[1]
  const login = field('GitHub login')
  const id = field('GitHub account ID')
  const version = field('Agreement version')
  const sha256 = field('Agreement SHA-256')
  const date = field('Date')
  if (version !== String(agreementVersion) || sha256 !== agreementSha256) {
    return `it is for agreement version ${version ?? '(none)'} with SHA-256 ${sha256 ?? '(none)'}; the current agreement is version ${agreementVersion} with SHA-256 ${agreementSha256}`
  }
  if (login?.toLowerCase() !== account.login.toLowerCase() || id !== String(account.id)) {
    return `it names ${login ?? '(no login)'} with account ID ${id ?? '(none)'}, not ${account.login} with account ID ${account.id}`
  }
  const valid = /^\d{4}-\d{2}-\d{2}$/.test(date) && new Date(date).toISOString().startsWith(date)
  if (!valid || date < agreementEffective || Date.parse(date) > Date.parse(today) + day) {
    return `its date ${date} must be a date from ${agreementEffective} to today`
  }
  if (normalised !== signatureText({ login, id, date }).trimEnd()) {
    return 'it does not match the template in CONTRIBUTING.md exactly'
  }
  return undefined
}

// The files of a pull request that are signature files.
export const signatureFiles = (files) =>
  files.filter((f) =>
    [f.filename, f.previous_filename].some((n) => n?.startsWith(`${signaturesDir}/`)),
  )

// Problems of a signing pull request: one that changes a signature file. It
// adds or replaces exactly its author's own signature file and nothing else,
// and every commit carries a signature GitHub verified for the author's own
// account. A commit made in GitHub's web editor is signed by GitHub, not by
// the author's key, and is refused here.
export function signingProblems({ pullAuthor, files, commits, signature, today }) {
  const problems = []
  const own = signaturePath(pullAuthor.login)
  const [file] = files
  if (files.length !== 1 || file.filename !== own || !['added', 'modified'].includes(file.status)) {
    problems.push(
      `A pull request that changes a signature file adds or replaces only its author's own signature file, \`${own}\`, and changes nothing else. Changed: ${files.map((f) => `\`${f.filename}\` (${f.status})`).join(', ')}.`,
    )
  } else {
    const problem = signatureProblem(signature, pullAuthor, today)
    if (problem) problems.push(`\`${own}\` is not a valid signature: ${problem}.`)
  }
  for (const commit of commits) {
    const verification = commit.commit?.verification
    if (verification?.verified !== true) {
      problems.push(
        `Commit ${commit.sha} has no signature GitHub verified (${verification?.reason ?? 'no verification'}). Sign it with an SSH or GPG key registered on your GitHub account.`,
      )
    } else if (isWebFlow(commit.committer)) {
      problems.push(
        `Commit ${commit.sha} was made in GitHub's web editor and is signed by GitHub, not by your own key. Commit the signature file locally with a signed commit.`,
      )
    } else if (commit.committer?.id !== pullAuthor.id) {
      problems.push(
        `Commit ${commit.sha} is signed for ${commit.committer?.login ?? 'no GitHub account'}, not for the pull request author ${pullAuthor.login}. The signing commit is made and signed by the signer.`,
      )
    }
  }
  return problems
}

// The account a verified commit counts for: its committer, whose key GitHub
// verified the signature against; for a commit made in GitHub's web editor,
// which GitHub signs as web-flow, the commit's author account. Such a commit
// counts only for the pull request author, the owner or a bot: the
// documentation does not say whether a commit created through the API with a
// chosen author is also signed as web-flow, so its author account is not
// proof of authorship.
const accountOf = (commit) => (isWebFlow(commit.committer) ? commit.author : commit.committer)

// The accounts whose signature files an ordinary pull request needs.
export function accountsToCheck({ pullAuthor, commits, ownerId }) {
  const accounts = new Map([[pullAuthor.id, pullAuthor]])
  for (const commit of commits) {
    const account = accountOf(commit)
    const verified = commit.commit?.verification?.verified === true
    if (verified && account && !isWebFlow(commit.committer) && !exempt(account, ownerId)) {
      accounts.set(account.id, account)
    }
  }
  return [...accounts.values()]
}

// Problems of every other pull request. Its author has signed, and each commit
// carries a signature GitHub verified for an account that has signed, the
// owner or a bot. The commit's author email decides nothing: anyone can write
// any email into a commit, while a verified signature needs the key of the
// account that owns the committer email.
export function contributionProblems({ pullAuthor, commits, ownerId, signed }) {
  const problems = []
  if (!signed.has(pullAuthor.id)) {
    problems.push(
      `${pullAuthor.login} has not signed the current contributor agreement. Sign it in a separate pull request, as described below; once it is merged, push to this pull request or edit its description to run the check again.`,
    )
  }
  for (const commit of commits) {
    const verification = commit.commit?.verification
    const account = accountOf(commit)
    if (verification?.verified !== true) {
      problems.push(
        `Commit ${commit.sha} has no signature GitHub verified (${verification?.reason ?? 'no verification'}). Rewrite it as a commit signed with an SSH or GPG key registered on your GitHub account.`,
      )
    } else if (!account) {
      problems.push(
        `Commit ${commit.sha} is not linked to a GitHub account. Commit with an email address of your GitHub account.`,
      )
    } else if (
      isWebFlow(commit.committer) &&
      account.id !== pullAuthor.id &&
      !exempt(account, ownerId)
    ) {
      problems.push(
        `Commit ${commit.sha} was made in GitHub's web editor by ${account.login}, not by the pull request author. Rewrite it as a commit signed with your own key.`,
      )
    } else if (!exempt(account, ownerId) && !signed.has(account.id)) {
      problems.push(
        `Commit ${commit.sha} is signed for ${account.login}, who has not signed the current contributor agreement. ${account.login} signs it in a separate pull request, or the commit is rewritten by a signer.`,
      )
    }
  }
  return problems
}

export function commentBody({ agreementUrl, contributingUrl, problems, template }) {
  if (problems.length === 0) {
    return `${marker}\nThe [contributor agreement](${agreementUrl}) covers this pull request.`
  }
  const sections = [
    marker,
    `This pull request is not covered by the [contributor agreement](${agreementUrl}) yet:`,
    problems.map((p) => `- ${p}`).join('\n'),
  ]
  if (template) {
    sections.push(
      [
        `To sign, open a pull request that adds only \`${template.path}\` with this content, in a commit signed with your own key ([CONTRIBUTING.md](${contributingUrl})):`,
        '',
        '```markdown',
        template.text.trimEnd(),
        '```',
      ].join('\n'),
    )
  }
  sections.push('Push to this pull request or edit its description to run the check again.')
  return sections.join('\n\n')
}

// The evidence a passed signing pull request leaves: everything needed to
// verify the signature independently of GitHub's later state.
export function evidenceRecord({ pullAuthor, pullRequest, commit, signature, agreementBlob }) {
  const v = commit.commit.verification
  return {
    login: pullAuthor.login,
    id: pullAuthor.id,
    pullRequest,
    commit: commit.sha,
    signatureFile: signature,
    signature: v.signature,
    payload: v.payload,
    ...(v.verified_at ? { verifiedAt: v.verified_at } : {}),
    agreementVersion,
    agreementSha256,
    agreementBlob,
  }
}

const notFound = (error) => error.status === 404
const decode = (data) => Buffer.from(data.content, 'base64').toString()

// A file's text at `ref`, or undefined when it does not exist.
async function readFile(github, repo, path, ref) {
  try {
    const { data } = await github.rest.repos.getContent({ ...repo, path, ref })
    return decode(data)
  } catch (error) {
    if (notFound(error)) return undefined
    throw error
  }
}

// The evidence file on its branch. `branch` is false when the branch does not
// exist, `sha` undefined when the file does not.
async function readEvidence(github, repo) {
  try {
    await github.rest.git.getRef({ ...repo, ref: `heads/${evidenceBranch}` })
  } catch (error) {
    if (notFound(error)) return { branch: false, sha: undefined, records: [] }
    throw error
  }
  try {
    const { data } = await github.rest.repos.getContent({
      ...repo,
      path: evidencePath,
      ref: evidenceBranch,
    })
    return { branch: true, sha: data.sha, records: JSON.parse(decode(data)).signatures }
  } catch (error) {
    if (notFound(error)) return { branch: true, sha: undefined, records: [] }
    throw error
  }
}

// Creates the branch as a commit without parents that holds only the file.
async function createBranch(github, repo, content, message) {
  const { data: tree } = await github.rest.git.createTree({
    ...repo,
    tree: [{ path: evidencePath, mode: '100644', type: 'blob', content }],
  })
  const { data: commit } = await github.rest.git.createCommit({
    ...repo,
    message,
    tree: tree.sha,
    parents: [],
  })
  await github.rest.git.createRef({
    ...repo,
    ref: `refs/heads/${evidenceBranch}`,
    sha: commit.sha,
  })
}

// Adds the record unless one for the same commit exists.
async function recordEvidence(github, repo, record) {
  for (let attempt = 1; ; attempt++) {
    const { branch, sha, records } = await readEvidence(github, repo)
    if (records.some((r) => r.commit === record.commit)) return
    const content = `${JSON.stringify({ signatures: [...records, record] }, null, 2)}\n`
    const message = `chore: record contributor agreement signature of ${record.login}`
    try {
      if (branch) {
        await github.rest.repos.createOrUpdateFileContents({
          ...repo,
          path: evidencePath,
          branch: evidenceBranch,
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

export async function run({ github, context, core, now = new Date() }) {
  const repo = context.repo
  const defaultBranch = context.payload.repository.default_branch
  const ownerId = context.payload.repository.owner.id
  const number = context.payload.pull_request.number
  const blob = `https://github.com/${repo.owner}/${repo.repo}/blob/${defaultBranch}`
  const agreementUrl = `${blob}/CLA.md`
  const contributingUrl = `${blob}/CONTRIBUTING.md`
  const today = now.toISOString().slice(0, 10)

  // The head commit this run evaluates and reports on: the commits and files
  // are those of this SHA, and the status goes to this SHA. A push after this
  // read starts a newer run, which reports on the newer head.
  const { data: pull } = await github.rest.pulls.get({ ...repo, pull_number: number })
  const headSha = pull.head.sha
  const pullAuthor = pull.user
  const { data: comparison } = await github.rest.repos.compareCommitsWithBasehead({
    ...repo,
    basehead: `${pull.base.sha}...${headSha}`,
  })
  const { commits } = comparison
  const files = comparison.files ?? []

  let problems
  let template
  if (comparison.total_commits > commits.length) {
    problems = [
      `This pull request has more than ${commitListLimit} commits, more than the check can list. Squash or split it.`,
    ]
  } else if (files.length >= fileListLimit) {
    problems = [
      `This pull request changes ${fileListLimit} or more files, more than the check can list. Split it.`,
    ]
  } else if (exempt(pullAuthor, ownerId)) {
    problems = []
  } else if (signatureFiles(files).length > 0) {
    // Read from the pull request's head: this is the signature it proposes,
    // which counts for other pull requests only once merged.
    const own = signaturePath(pullAuthor.login)
    const signature = (await readFile(github, repo, own, headSha)) ?? ''
    problems = signingProblems({ pullAuthor, files, commits, signature, today })
    if (problems.length === 0) {
      const { data: agreement } = await github.rest.repos.getContent({
        ...repo,
        path: 'CLA.md',
        ref: defaultBranch,
      })
      const head = commits.find((c) => c.sha === headSha)
      await recordEvidence(
        github,
        repo,
        evidenceRecord({
          pullAuthor,
          pullRequest: number,
          commit: head,
          signature,
          agreementBlob: agreement.sha,
        }),
      )
    }
  } else {
    // Signature files count only on the default branch, never from the pull
    // request.
    const signed = new Set()
    for (const account of accountsToCheck({ pullAuthor, commits, ownerId })) {
      const text = await readFile(github, repo, signaturePath(account.login), defaultBranch)
      if (text !== undefined && !signatureProblem(text, account, today)) signed.add(account.id)
    }
    problems = contributionProblems({ pullAuthor, commits, ownerId, signed })
    if (!signed.has(pullAuthor.id)) {
      template = {
        path: signaturePath(pullAuthor.login),
        text: signatureText({ login: pullAuthor.login, id: pullAuthor.id, date: today }),
      }
    }
  }

  const passed = problems.length === 0
  const body = commentBody({ agreementUrl, contributingUrl, problems, template })
  const comments = await github.paginate(github.rest.issues.listComments, {
    ...repo,
    issue_number: number,
    per_page: 100,
  })
  const existing = comments.find((c) => c.user?.login === commenter && c.body.includes(marker))
  if (existing) {
    if (existing.body !== body) {
      await github.rest.issues.updateComment({ ...repo, comment_id: existing.id, body })
    }
  } else if (!passed) {
    await github.rest.issues.createComment({ ...repo, issue_number: number, body })
  }

  await github.rest.repos.createCommitStatus({
    ...repo,
    sha: headSha,
    context: statusContext,
    state: passed ? 'success' : 'failure',
    target_url: contributingUrl,
    description: passed
      ? 'The contributor agreement covers every commit'
      : `${problems.length} problem${problems.length === 1 ? '' : 's'}: see the pull request comment`,
  })
  core.info(`${statusContext} on ${headSha}: ${passed ? 'success' : 'failure'}`)
}
