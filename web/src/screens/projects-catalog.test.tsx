import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { Catalog, GithubPause, Overview, Repository } from '../api/types.ts'
import { when } from '../ui/format.ts'
import { projectOrigin } from '../ui/projects.ts'
import { ProjectsScreen } from './projects-screen.tsx'

const project: Repository = {
  projectId: 7,
  provider: 'gitlab',
  instance: 'https://gitlab.example/deployment',
  namespace: 'acme/platform/infra',
  upstreamId: 81,
  description: '',
  defaultBranch: 'main',
  activityAt: null,
  private: true,
  webUrl: 'https://gitlab.example/deployment/acme/platform/infra',
  source: null,
}
const overview: Overview = {
  browserRequests: [],
  topics: [],
  unreachable: [],
  ending: [],
  nodeNotices: {},
}
const error = {
  provider: 'gitlab' as const,
  instance: project.instance,
  connectionId: 1,
  name: 'Work',
  message: 'Token expired',
}
function screen(catalog: Catalog, known = catalog.repositories) {
  return renderToStaticMarkup(
    <ProjectsScreen
      catalog={catalog}
      repositories={known}
      overview={overview}
      icons={[]}
      favorites={[{ projectId: 7, createdAt: '' }]}
      nodes={[]}
      api={createClient('https://hub.example')}
      onIcons={() => {}}
      onFavorite={() => {}}
      onUnfavorite={() => {}}
      onSettings={() => {}}
      onOpen={() => {}}
      moves={[]}
      moving={[]}
      onMove={() => {}}
      onRetry={() => {}}
    />,
  )
}
describe('unified project catalog', () => {
  it.each(['ready', 'no-connections', 'failed'] as const)(
    'keeps the fixed No project configuration card in %s catalogs',
    (state) => {
      const html = screen({ state, repositories: [], errors: [] })
      expect(html).toContain('data-project="0"')
      expect(html).toContain('No project')
      expect(html).toContain('Sandbox configuration')
      expect(html).not.toContain('Unfavorite No project')
    },
  )
  it.each([
    ['core', 'primary', true, 'REST core · primary rate limit'],
    ['shared', 'secondary', true, 'all GitHub requests · secondary rate limit'],
    ['unknown', 'unknown', false, 'resource unknown · rate limit kind unknown'],
  ] as const)(
    'renders %s pause facts without a retry bypass',
    (resource, kind, deadlineKnown, text) => {
      const pause: GithubPause = {
        resource,
        kind,
        deadlineKnown,
        retryAt: new Date(Date.now() + 60_000).toISOString(),
      }
      const failure = { ...error, provider: 'github' as const, rateLimit: pause }
      const html = screen({ state: 'failed', repositories: [], errors: [failure] })
      expect(html).toContain(text)
      expect(html).toContain(when(pause.retryAt))
      expect(html).not.toContain('>Retry<')
      expect(html).not.toContain('Token expired')
      const expired = screen({
        state: 'failed',
        repositories: [],
        errors: [
          { ...failure, rateLimit: { ...pause, retryAt: new Date(Date.now() - 1).toISOString() } },
        ],
      })
      expect(expired).not.toContain('rate limit')
      expect(expired).not.toContain('Token expired')
    },
  )
  it('shows a retained GitLab favorite as disconnected when there are no connections', () => {
    const html = screen({ state: 'no-connections', repositories: [], errors: [] }, [
      { ...project, webUrl: '', source: null },
    ])
    expect(html).toContain('data-project="7"')
    expect(html).toContain('disconnected')
    expect(html).toContain('Connections · 0')
    expect(html).not.toContain('No GitHub')
  })
  it('offers GitLab projects without a GitHub connection', () => {
    const html = screen({ state: 'ready', repositories: [project], errors: [] })
    expect(html).toContain('data-project="7"')
    expect(html).toContain('acme/platform')
    expect(html).not.toContain('No GitHub')
  })
  it('renders failed refreshes as errors, not successful empty catalogs', () => {
    const html = screen({ state: 'failed', repositories: [], errors: [error] })
    expect(html).toContain('role="alert"')
    expect(html).toContain('Token expired')
    expect(html).not.toContain('0 projects')
  })
  it('retains successful projects beside partial errors', () => {
    const html = screen({ state: 'partial', repositories: [project], errors: [error] })
    expect(html).toContain('data-project="7"')
    expect(html).toContain('Token expired')
  })
  it('distinguishes a genuinely empty catalog from no connections', () => {
    expect(screen({ state: 'ready', repositories: [], errors: [] })).toContain('0 projects')
    const html = screen({ state: 'no-connections', repositories: [], errors: [] })
    expect(html).toContain('Connections')
    expect(html).not.toContain('No GitHub account')
  })
  it('uses complete-catalog clashes, including separate deployment paths', () => {
    const other = { ...project, projectId: 8, instance: 'https://gitlab.example/other' }
    const catalog = [project, other]
    expect(projectOrigin(project, catalog)).toBe('GitLab · https://gitlab.example/deployment')
    expect(projectOrigin(other, catalog)).toBe('GitLab · https://gitlab.example/other')
    expect(projectOrigin(project, [project])).toBeUndefined()
  })
})
