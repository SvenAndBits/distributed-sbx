# Pull requests

## Opening one

- Review the complete diff for debugging leftovers, commented-out or obsolete code, ownerless TODOs,
  swallowed errors, ineffective assertions and stale names.
- Keep the description to a few sentences about what changed and why. Avoid file-by-file summaries.
  Raise uncertainties with the operator in the session.
- Resolve incomplete work and known defects before opening the PR, or explicitly discuss them with
  the operator in the session. Do not defer them silently.
- Visual change: before/after screenshots; movement: a short video. Capture the actual running
  product. Uploading screenshots or videos of mocks to a PR is forbidden. Upload product captures
  after opening it: write `![alt](./shot.png)` in the body file and run `gh pr edit <n> --body-file
  body.md --attach ./shot.png` from the directory holding the files; gh uploads each file and
  rewrites the reference to a `user-attachments` URL (gh 2.102 or newer). The asset URL 404s to
  `curl` on a private repo; that is not a failed upload. Never publish them as artifacts of any
  kind, and never link an artifact in their place.
- Do not post PR or review-thread comments unless instructed. Address review findings in code and
  report the result in the session.

## The review

- Use a fresh agent that did not author the change and has no prior conversation context. Provide
  the branch, `AGENTS.md`, this file, relevant `.agents/` guidance and the intended outcome.
- Passing CI does not replace review. Address every finding with a fix or explain the decision to
  the operator before merging.
- Confidence out of 5. **No merge below 4/5.** Clarify, split or explain, then review again.
- The reviewer verifies claims, changes nothing, runs suites only through `make` (the core cap
  applies; the lint cache is per worktree), skips paid suites.

Findings, in order:

1. Assertions that pass for the wrong reason, races, state leaking between tests.
2. Fallbacks and hacks in disguise: a sleep, a default hiding a missing input, a catch turning
   failure into pass.
3. Leftovers of what the change replaced, in any language.
4. Guards without a documented purpose.
5. A credential reaching a log, an argument list, a process table or a CI artifact.
6. Product behaviour implemented in the test.
7. Comments that no longer match the code.
8. Documentation that promises unshipped work, parks a FIXME in the wrong place, or does not match
   the checkout. Check that Vision stays about product intent and that Architecture and guides
   describe current behavior and limits.
