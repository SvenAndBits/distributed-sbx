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
export const agreementSha256 = 'b4426f5b2411dd11745f50aac204580785f09da45af224aa0f01c973579b6096'
// The sentence of assent, as CLA.md section 7 states it.
export const assent =
  'I have read the Individual Contributor Licence Agreement of distributed-sbx and I sign it.'
// One signature file per signer, named by the lowercase login.
export const signaturesDir = '.github/cla/signatures'
export const statusContext = 'CLA'
// The branch that keeps the evidence of each signing commit; it survives the
// squash merge, which replaces the signed commit on the default branch.
export const evidenceBranch = 'cla-signatures'
// One evidence file per signing commit: signatures/<login>/<commit>.json.
export const evidencePath = (login, sha) => `signatures/${login.toLowerCase()}/${sha}.json`
// The largest signature and signed commit data a signing commit may carry, in
// bytes. The commit adds one small file, so its data is a few hundred bytes;
// the limit keeps the evidence branch small.
export const verificationLimit = 4096
// The repository owner, exempt from the check. A transfer of the repository to
// another account or an organisation needs this reviewed.
export const ownerId = 133885974
// Bot accounts whose own pull requests are exempt from the check, by account
// ID. Their commits in someone else's pull request do not count. Any other
// GitHub App's
// account signs like a person, or its commits fail.
export const exemptBots = new Map([
  [41898282, 'github-actions[bot]'],
  [49699333, 'dependabot[bot]'],
])
// The account the workflow token comments as.
export const commenter = 'github-actions[bot]'
// The account GitHub commits as, and signs with, for commits made in its web
// interface.
export const webFlow = { login: 'web-flow', id: 19864447 }
// The compare API lists at most 250 commits without pagination and at most 300
// changed files; beyond either the check cannot see the whole pull request.
export const commitListLimit = 250
export const fileListLimit = 300
// Attempts to write the evidence when another run changed the branch meanwhile.
const writeAttempts = 3
const marker = '<!-- cla-check -->'
const day = 24 * 60 * 60 * 1000

// A pull request author the check does not apply to.
const exemptAuthor = (user) => user.id === ownerId || exemptBots.has(user.id)
// A commit account that counts in anyone's pull request without a signature.
const exemptCommitter = (user) => user.id === ownerId
// An account GitHub linked a commit to; an object without a numeric ID counts
// as no account.
const linked = (user) => Number.isInteger(user?.id)
// Logins and SHAs come from GitHub, but the comment is markdown: anything but
// the characters they consist of is dropped before they are shown.
const shown = (text) => String(text).replace(/[^A-Za-z0-9_.[\]-]/g, '')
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
    return `it does not name the current agreement, version ${agreementVersion} with SHA-256 ${agreementSha256}`
  }
  if (login?.toLowerCase() !== account.login.toLowerCase() || id !== String(account.id)) {
    return 'it does not name your GitHub login and account ID'
  }
  const valid = /^\d{4}-\d{2}-\d{2}$/.test(date) && new Date(date).toISOString().startsWith(date)
  if (!valid || date < agreementEffective || Date.parse(date) > Date.parse(today) + day) {
    return `its date must be a date from ${agreementEffective} to today`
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
// `signature` is undefined when the path is missing or not a regular file.
// Nothing from the submitted file or its file names is repeated in a problem.
export function signingProblems({ pullAuthor, files, commits, signature, today }) {
  const problems = []
  const own = signaturePath(pullAuthor.login)
  const [file] = files
  if (files.length !== 1 || file.filename !== own || !['added', 'modified'].includes(file.status)) {
    problems.push(
      "A pull request that changes a signature file adds or replaces only its author's own signature file, shown below, and changes nothing else.",
    )
  } else if (signature === undefined) {
    problems.push('The signature file must be a regular file.')
  } else {
    const problem = signatureProblem(signature, pullAuthor, today)
    if (problem) problems.push(`The signature file is not valid: ${problem}.`)
  }
  for (const commit of commits) {
    const verification = commit.commit?.verification
    const sha = shown(commit.sha)
    if (verification?.verified !== true) {
      problems.push(
        `Commit ${sha} has no signature GitHub verified (${shown(verification?.reason ?? 'none')}). Sign it with an SSH or GPG key registered on your GitHub account.`,
      )
    } else if (isWebFlow(commit.committer)) {
      problems.push(
        `Commit ${sha} was made in GitHub's web editor and is signed by GitHub, not by your own key. Commit the signature file locally with a signed commit, and rebase locally instead of using "Update branch".`,
      )
    } else if (!linked(commit.committer) || commit.committer.id !== pullAuthor.id) {
      problems.push(
        `Commit ${sha} is not signed for the pull request author. The signing commit is made and signed by the signer.`,
      )
    } else if (
      Buffer.byteLength(verification.payload ?? '') > verificationLimit ||
      Buffer.byteLength(verification.signature ?? '') > verificationLimit
    ) {
      problems.push(
        `Commit ${sha} carries a signature or commit data larger than ${verificationLimit} bytes. Commit only the signature file, with a short message.`,
      )
    }
  }
  return problems
}

// The account a verified commit counts for: its committer, whose key GitHub
// verified the signature against; for a commit made in GitHub's web editor,
// which GitHub signs as web-flow, the commit's author account. Such a commit
// counts only for the pull request author: the documentation does not say
// whether a commit created through the API with a chosen author is also signed
// as web-flow, so its author account is not proof of authorship.
const accountOf = (commit) => (isWebFlow(commit.committer) ? commit.author : commit.committer)

// The accounts whose signature files an ordinary pull request needs.
export function accountsToCheck({ pullAuthor, commits }) {
  const accounts = new Map([[pullAuthor.id, pullAuthor]])
  for (const commit of commits) {
    const account = accountOf(commit)
    const verified = commit.commit?.verification?.verified === true
    if (verified && linked(account) && !isWebFlow(commit.committer) && !exemptCommitter(account)) {
      accounts.set(account.id, account)
    }
  }
  return [...accounts.values()]
}

// Problems of every other pull request. Its author has signed, and each commit
// carries a signature GitHub verified for an account that has signed, the
// owner. A bot's commit counts only in the bot's own pull request. The commit's author email decides nothing: anyone can write
// any email into a commit, while a verified signature needs the key of the
// account that owns the committer email.
export function contributionProblems({ pullAuthor, commits, signed }) {
  const problems = []
  if (!signed.has(pullAuthor.id)) {
    problems.push(
      `${shown(pullAuthor.login)} has not signed the current contributor agreement. Sign it in a separate pull request, as described below; once it is merged, push to this pull request or edit its description to run the check again.`,
    )
  }
  for (const commit of commits) {
    const verification = commit.commit?.verification
    const account = accountOf(commit)
    const sha = shown(commit.sha)
    if (verification?.verified !== true) {
      problems.push(
        `Commit ${sha} has no signature GitHub verified (${shown(verification?.reason ?? 'none')}). Rewrite it as a commit signed with an SSH or GPG key registered on your GitHub account.`,
      )
    } else if (!linked(account)) {
      problems.push(
        `Commit ${sha} is not linked to a GitHub account. Commit with an email address of your GitHub account.`,
      )
    } else if (isWebFlow(commit.committer) && account.id !== pullAuthor.id) {
      problems.push(
        `Commit ${sha} was made in GitHub's web editor by another account than the pull request author. Rewrite it as a commit signed with your own key.`,
      )
    } else if (!exemptCommitter(account) && !signed.has(account.id)) {
      const login = shown(account.login)
      problems.push(
        `Commit ${sha} is signed for ${login}, who has not signed the current contributor agreement. ${login} signs it in a separate pull request, or the commit is rewritten by a signer.`,
      )
    }
  }
  return problems
}

// `signer` is the pull request author the comment shows the signature file
// for, built from the authenticated account, or undefined.
export function commentBody({ agreementUrl, contributingUrl, problems, signer, today }) {
  if (problems.length === 0) {
    return `${marker}\nThe [contributor agreement](${agreementUrl}) covers this pull request.`
  }
  const sections = [
    marker,
    `This pull request is not covered by the [contributor agreement](${agreementUrl}) yet:`,
    problems.map((p) => `- ${p}`).join('\n'),
  ]
  if (signer) {
    const login = shown(signer.login)
    const text = signatureText({ login, id: Number(signer.id), date: today })
    sections.push(
      [
        `To sign, open a pull request that adds only \`${signaturePath(login)}\` with this content, in a commit signed with your own key ([CONTRIBUTING.md](${contributingUrl})):`,
        '',
        '```markdown',
        text.trimEnd(),
        '```',
      ].join('\n'),
    )
  }
  sections.push('Push to this pull request or edit its description to run the check again.')
  return sections.join('\n\n')
}

// The evidence a merged signing pull request leaves: everything needed to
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

// Whether `record` is the evidence of `text` as the current agreement's
// signature by `account`.
export const evidenceMatches = (record, account, text) =>
  record?.id === account.id &&
  record.agreementVersion === agreementVersion &&
  record.agreementSha256 === agreementSha256 &&
  record.signatureFile === text

const notFound = (error) => error.status === 404
const decode = (data) => Buffer.from(data.content, 'base64').toString()

// A regular file's text at `ref`, or undefined when the path does not exist or
// is not a regular file. The contents API answers a directory with a list, a
// submodule or a symlink to a directory with its type, and a symlink to a file
// with the target's content under the target's path.
async function readFile(github, repo, path, ref) {
  try {
    const { data } = await github.rest.repos.getContent({ ...repo, path, ref })
    if (Array.isArray(data) || data.type !== 'file' || data.path !== path) return undefined
    return decode(data)
  } catch (error) {
    if (notFound(error)) return undefined
    throw error
  }
}

// Whether the evidence branch holds a record that matches the signature file
// `text` of `account`. A signature file on the default branch counts only with
// its evidence: one merged without it signs nothing.
async function hasEvidence(github, repo, account, text) {
  let listing
  try {
    const dir = `signatures/${account.login.toLowerCase()}`
    listing = (await github.rest.repos.getContent({ ...repo, path: dir, ref: evidenceBranch })).data
  } catch (error) {
    if (notFound(error)) return false
    throw error
  }
  if (!Array.isArray(listing)) return false
  for (const entry of listing) {
    if (entry.type !== 'file' || !entry.path.endsWith('.json')) continue
    const content = await readFile(github, repo, entry.path, evidenceBranch)
    let record
    try {
      record = JSON.parse(content ?? 'null')
    } catch {
      // A file the workflow did not write: it is no evidence.
      continue
    }
    if (evidenceMatches(record, account, text)) return true
  }
  return false
}

const branchExists = async (github, repo) => {
  try {
    await github.rest.git.getRef({ ...repo, ref: `heads/${evidenceBranch}` })
    return true
  } catch (error) {
    if (notFound(error)) return false
    throw error
  }
}

// Writes the record to its own file on the evidence branch unless the file
// exists, creating the branch as a commit without parents when it is missing.
async function recordEvidence(github, repo, record) {
  const path = evidencePath(record.login, record.commit)
  const content = `${JSON.stringify(record, null, 2)}\n`
  const message = `chore: record contributor agreement signature of ${shown(record.login)}`
  for (let attempt = 1; ; attempt++) {
    const branch = await branchExists(github, repo)
    if (branch && (await readFile(github, repo, path, evidenceBranch)) !== undefined) return
    try {
      if (branch) {
        await github.rest.repos.createOrUpdateFileContents({
          ...repo,
          path,
          branch: evidenceBranch,
          message,
          content: Buffer.from(content).toString('base64'),
        })
      } else {
        const { data: tree } = await github.rest.git.createTree({
          ...repo,
          tree: [{ path, mode: '100644', type: 'blob', content }],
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
      return
    } catch (error) {
      // Another run moved the branch (409), wrote the file or created the
      // branch (422) since it was read: read it again.
      const conflict = error.status === 409 || error.status === 422
      if (!conflict || attempt === writeAttempts) throw error
    }
  }
}

// Updates the workflow account's comment on the pull request, or creates one
// when `create` is set.
async function upsertComment(github, repo, number, body, create) {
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
  } else if (create) {
    await github.rest.issues.createComment({ ...repo, issue_number: number, body })
  }
}

// What keeps the pull request at `headSha` from passing, and for a signing
// pull request the signature and head commit it proposes.
async function evaluate({ github, repo, pull, headSha, defaultBranch, today }) {
  const pullAuthor = pull.user
  const { data: comparison } = await github.rest.repos.compareCommitsWithBasehead({
    ...repo,
    basehead: `${pull.base.sha}...${headSha}`,
  })
  const { commits } = comparison
  const files = comparison.files ?? []
  if (comparison.total_commits > commits.length) {
    return {
      problems: [
        `This pull request has more than ${commitListLimit} commits, more than the check can list. Squash or split it.`,
      ],
    }
  }
  if (files.length >= fileListLimit) {
    return {
      problems: [
        `This pull request changes ${fileListLimit} or more files, more than the check can list. Split it.`,
      ],
    }
  }
  if (exemptAuthor(pullAuthor)) return { problems: [] }
  if (signatureFiles(files).length > 0) {
    // Read from the pull request's head: this is the signature it proposes,
    // which counts for other pull requests only once merged.
    const signature = await readFile(github, repo, signaturePath(pullAuthor.login), headSha)
    const problems = signingProblems({ pullAuthor, files, commits, signature, today })
    const head = commits.find((c) => c.sha === headSha)
    return { problems, signer: pullAuthor, signing: { signature, head } }
  }
  // Signature files count only on the default branch, never from the pull
  // request.
  const signed = new Set()
  for (const account of accountsToCheck({ pullAuthor, commits })) {
    const text = await readFile(github, repo, signaturePath(account.login), defaultBranch)
    if (
      text !== undefined &&
      !signatureProblem(text, account, today) &&
      (await hasEvidence(github, repo, account, text))
    ) {
      signed.add(account.id)
    }
  }
  const problems = contributionProblems({ pullAuthor, commits, signed })
  return { problems, signer: signed.has(pullAuthor.id) ? undefined : pullAuthor }
}

export async function run({ github, context, core, now = new Date() }) {
  const repo = context.repo
  const defaultBranch = context.payload.repository.default_branch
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
  const result = await evaluate({ github, repo, pull, headSha, defaultBranch, today })

  // A merged signing pull request leaves its evidence; the merge accepted the
  // signature. Nothing is stored before that, so unmerged pull requests cannot
  // fill the evidence branch.
  if (context.payload.action === 'closed') {
    if (!pull.merged || !result.signing) return
    if (result.problems.length > 0) {
      const body = [
        marker,
        'This signing pull request was merged, but its signature is not recorded and does not count:',
        result.problems.map((p) => `- ${p}`).join('\n'),
        `Open a new signing pull request that replaces the signature file, as [CONTRIBUTING.md](${contributingUrl}) describes.`,
      ].join('\n\n')
      await upsertComment(github, repo, number, body, true)
      core.setFailed(`Signing pull request #${number} was merged with problems; no evidence stored`)
      return
    }
    const { data: agreement } = await github.rest.repos.getContent({
      ...repo,
      path: 'CLA.md',
      ref: defaultBranch,
    })
    await recordEvidence(
      github,
      repo,
      evidenceRecord({
        pullAuthor: pull.user,
        pullRequest: number,
        commit: result.signing.head,
        signature: result.signing.signature,
        agreementBlob: agreement.sha,
      }),
    )
    core.info(`Recorded the signature of ${shown(pull.user.login)} from ${headSha}`)
    return
  }

  const { problems, signer } = result
  const passed = problems.length === 0
  const body = commentBody({ agreementUrl, contributingUrl, problems, signer, today })
  await upsertComment(github, repo, number, body, !passed)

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
