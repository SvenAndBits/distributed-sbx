import type { CatalogError, GithubPause } from '../api/types.ts'
import { when } from './format.ts'

export function activeGithubPause(pause: GithubPause): boolean {
  return Date.parse(pause.retryAt) > Date.now()
}

export function githubPauseText(pause: GithubPause): string {
  const resource = {
    core: 'REST core',
    shared: 'all GitHub requests',
    unknown: 'resource unknown',
  }[pause.resource]
  const kind = pause.kind === 'unknown' ? 'rate limit kind unknown' : `${pause.kind} rate limit`
  const deadline = pause.deadlineKnown
    ? `retry ${when(pause.retryAt)}`
    : `reset unknown · next attempt ${when(pause.retryAt)}`
  return `${resource} · ${kind} · ${deadline}`
}

export function activeCatalogErrors(errors: CatalogError[]): CatalogError[] {
  return errors.filter((error) => !error.rateLimit || activeGithubPause(error.rateLimit))
}

export function catalogErrorText(error: CatalogError): string {
  return `${error.name}: ${error.rateLimit ? githubPauseText(error.rateLimit) : error.message}`
}
