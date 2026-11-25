import { Menu } from '@base-ui/react/menu'
import { Tabs } from '@base-ui/react/tabs'
import { yaml } from '@codemirror/lang-yaml'
import { linter, lintGutter } from '@codemirror/lint'
import { EditorView } from '@codemirror/view'
import { compileSchema, type JsonSchema } from 'json-schema-library'
import { type RefObject, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { parseDocument } from 'yaml'
import { ApiError, type HubClient } from '../api/client.ts'
import type { AdhocSandboxConfig, ProjectConfig } from '../api/types.ts'
import { CodeView } from '../ui/code-view.tsx'
import { FileIcon } from '../ui/file-icons/icon.tsx'
import { schemaAutocompletion, schemaHover, schemaLint, yamlProblems } from '../ui/json-schema.ts'
import { Modal, Switch } from '../ui/kit.tsx'
import { gravely, Surface } from '../ui/menu.tsx'
import { Notice } from '../ui/notice.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { Tooltip } from '../ui/tooltip.tsx'
import { Tab } from './tabs.tsx'

export type ConfigNavigation = { request: (action: () => void) => void }
const DOCUMENT_LIMIT = 64 * 1024
const YAML_PATH = '.distributed/sandbox.yaml'
const HARNESSES = new Set(['claude-code', 'opencode'])

function adhocConfig(config: AdhocSandboxConfig): ProjectConfig {
  return { ...config, dockerfile: '', dockerfileEnabled: false }
}

/** Read declarations from YAML nodes, including aliases, without guessing from source lines. */
export function companionDeclaration(source: string): {
  path: string
  valid: boolean
  error?: string
} {
  const document = parseDocument(source, { merge: true })
  let root: unknown
  try {
    root = document.toJS()
  } catch (error) {
    // Caller validation: unresolved or excessive aliases are invalid drafts, not render failures.
    return {
      path: 'Dockerfile',
      valid: false,
      error: error instanceof Error ? error.message : String(error),
    }
  }
  const fields = typeof root === 'object' && root !== null ? (root as Record<string, unknown>) : {}
  const build = fields.build
  const path =
    typeof build === 'object' && build !== null
      ? (build as Record<string, unknown>).dockerfile
      : undefined
  const harnesses = fields.harnesses
  const allowedPath =
    typeof path === 'string' &&
    path.trim() !== '' &&
    path.trim() === path &&
    !path.startsWith('/') &&
    !path.startsWith('~') &&
    path.split('/').every((part) => part !== '..')
  const allowedHarnesses =
    Array.isArray(harnesses) &&
    harnesses.length > 0 &&
    new Set(harnesses).size === harnesses.length &&
    harnesses.every((value: unknown) => typeof value === 'string' && HARNESSES.has(value))
  return {
    path: typeof path === 'string' ? path : 'Dockerfile',
    valid: document.errors.length === 0 && allowedPath && allowedHarnesses,
  }
}

export function ProjectConfigScreen({
  repo,
  namespace,
  api,
  onReturn,
  navigation,
  onDirty,
}: {
  repo: string
  namespace?: string
  api: HubClient
  onReturn: () => void
  navigation: RefObject<ConfigNavigation | null>
  onDirty: (dirty: boolean) => void
}) {
  const [loaded, setLoaded] = useState<{ config: ProjectConfig; schema: unknown }>()
  const [failure, setFailure] = useState('')
  useEffect(() => {
    let active = true
    void Promise.all([
      repo === '0' ? api.adhocSandboxConfig().then(adhocConfig) : api.projectConfig(repo),
      api.sandboxConfigSchema(),
    ]).then(
      ([config, schema]) => {
        if (active) setLoaded({ config, schema })
      },
      (error: Error) => {
        if (active) setFailure(error.message)
      },
    )
    return () => {
      active = false
    }
  }, [api, repo])
  if (loaded)
    return (
      <ProjectConfigEditor
        repo={repo}
        namespace={namespace}
        api={api}
        config={loaded.config}
        schema={loaded.schema}
        onReturn={onReturn}
        navigation={navigation}
        onDirty={onDirty}
      />
    )
  return (
    <section className="flex min-h-0 flex-1 flex-col bg-card">
      <header className="flex items-center gap-4 border-b border-line px-4 py-3">
        <button type="button" className="btn" onClick={onReturn}>
          {repo === '0' ? '← Projects' : '← Project'}
        </button>
        <h2 className="text-sm font-medium">
          {repo === '0' ? 'Sandbox configuration' : 'Project configuration'}
        </h2>
        <span className="font-mono text-2xs text-faint">
          {repo === '0' ? 'No project' : (namespace ?? repo)}
        </span>
      </header>
      {failure ? (
        <Notice severity="error">{failure}</Notice>
      ) : (
        <Skeleton className="m-4 h-3 w-64" />
      )}
    </section>
  )
}

export function ProjectConfigEditor({
  repo,
  namespace,
  api,
  config,
  schema,
  onReturn,
  navigation,
  onDirty,
}: {
  repo: string
  namespace?: string
  api: HubClient
  config: ProjectConfig
  schema: unknown
  onReturn: () => void
  navigation: RefObject<ConfigNavigation | null>
  onDirty: (dirty: boolean) => void
}) {
  const adhoc = repo === '0'
  const subject = adhoc ? 'No project' : (namespace ?? repo)
  const yamlPath = adhoc ? 'sandbox.yaml' : YAML_PATH
  const [baseline, setBaseline] = useState(config)
  const [draft, setDraft] = useState(config.yaml)
  const [dockerfile, setDockerfile] = useState(config.dockerfile)
  const [enabled, setEnabled] = useState(config.dockerfileEnabled)
  const [active, setActive] = useState('yaml')
  const [saving, setSaving] = useState(false)
  const [failure, setFailure] = useState('')
  const [conflict, setConflict] = useState(false)
  const [confirmation, setConfirmation] = useState<'reload' | 'delete'>()
  const [pending, setPending] = useState<{ action: () => void }>()
  const selectedTabRef = useRef<HTMLElement>(null)
  const actionsTrigger = useRef<HTMLButtonElement>(null)
  const compiled = useMemo(() => compileSchema(schema as JsonSchema), [schema])
  const problems = useMemo(() => yamlProblems(draft, compiled), [draft, compiled])
  const declaration = useMemo(() => companionDeclaration(draft), [draft])
  const yamlDirty = draft !== baseline.yaml
  const recipeDirty = dockerfile !== baseline.dockerfile || enabled !== baseline.dockerfileEnabled
  const dirty = yamlDirty || recipeDirty
  const sizeProblems = [
    ...(declaration.error ? [declaration.error] : []),
    ...(new TextEncoder().encode(draft).length > DOCUMENT_LIMIT
      ? ['sandbox.yaml exceeds 64 KiB UTF-8']
      : []),
    ...(new TextEncoder().encode(dockerfile).length > DOCUMENT_LIMIT
      ? ['Dockerfile exceeds 64 KiB UTF-8']
      : []),
    ...(enabled && !declaration.valid
      ? [
          'Hub Dockerfile requires an explicit checkout-relative build.dockerfile and a nonempty allowed harnesses list',
        ]
      : []),
    ...(enabled && dockerfile.trim() === '' ? ['Hub Dockerfile must not be empty'] : []),
  ]
  const canSave =
    dirty &&
    !saving &&
    !conflict &&
    draft.trim() !== '' &&
    problems.length === 0 &&
    sizeProblems.length === 0
  const extensions = useMemo(
    () => [
      EditorView.contentAttributes.of({
        'aria-label': adhoc
          ? 'No project sandbox configuration YAML'
          : 'Project configuration YAML',
      }),
      yaml(),
      linter(schemaLint(compiled), { delay: 150 }),
      lintGutter(),
      schemaAutocompletion(compiled),
      schemaHover(compiled),
    ],
    [compiled, adhoc],
  )
  const recipeExtensions = useMemo(
    () => [EditorView.contentAttributes.of({ 'aria-label': 'Hub Dockerfile' })],
    [],
  )

  const request = (action: () => void) => {
    // Navigation cannot interrupt an atomic bundle request or replace its pending destination.
    if (saving) return
    if (dirty) {
      // The unsaved-changes question replaces an open delete or reload question, never stacks on it.
      setConfirmation(undefined)
      setPending((previous) => previous ?? { action })
    } else action()
  }
  const proceed = () => {
    // Explicit discard or successful PUT authorizes all side effects of this one action.
    navigation.current = null
    setPending(undefined)
    pending?.action()
  }
  useLayoutEffect(() => {
    const controller = { request }
    navigation.current = controller
    return () => {
      if (navigation.current === controller) navigation.current = null
    }
  })
  useEffect(() => {
    onDirty(dirty)
    return () => onDirty(false)
  }, [dirty, onDirty])

  const report = (error: unknown) => {
    setFailure(error instanceof Error ? error.message : String(error))
    if (error instanceof ApiError && error.status === 409) setConflict(true)
  }
  const save = async (): Promise<boolean> => {
    // Caller validation: shortcuts and deferred navigation use the same bundle requirements.
    if (!canSave) return false
    const submitted = { yaml: draft, dockerfile, dockerfileEnabled: enabled }
    setSaving(true)
    setFailure('')
    try {
      const saved = adhoc
        ? adhocConfig(await api.putAdhocSandboxConfig(submitted.yaml, baseline.generation))
        : await api.putProjectConfig(
            repo,
            submitted.yaml,
            baseline.generation,
            submitted.dockerfile,
            submitted.dockerfileEnabled,
          )
      setBaseline({ ...saved, ...submitted })
      return true
    } catch (error) {
      report(error)
      return false
    } finally {
      setSaving(false)
    }
  }
  const replace = async () => {
    setSaving(true)
    setFailure('')
    try {
      const next = adhoc
        ? adhocConfig(
            await (confirmation === 'delete'
              ? api.deleteAdhocSandboxConfig(baseline.generation)
              : api.adhocSandboxConfig()),
          )
        : confirmation === 'delete'
          ? await api.deleteProjectConfig(repo, baseline.generation)
          : await api.projectConfig(repo)
      setBaseline(next)
      setDraft(next.yaml)
      setDockerfile(next.dockerfile)
      setEnabled(next.dockerfileEnabled)
      setConflict(false)
      setConfirmation(undefined)
    } catch (error) {
      report(error)
    } finally {
      setSaving(false)
    }
  }

  return (
    <section
      aria-label={adhoc ? 'No project configuration editor' : 'Project configuration editor'}
      className="flex min-h-0 flex-1 flex-col overflow-hidden bg-card"
    >
      <header className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-3 border-b border-line bg-surface px-4 py-3">
        <button type="button" className="btn" disabled={saving} onClick={() => request(onReturn)}>
          {adhoc ? '← Projects' : '← Project'}
        </button>
        <div className="grid min-w-0 gap-0.5">
          <h2 className="text-sm font-medium">
            {adhoc ? 'Sandbox configuration' : 'Project configuration'}
          </h2>
          <span className="truncate font-mono text-2xs text-faint">{subject}</span>
        </div>
        <span className="flex-1" />
        {!adhoc && (
          <Tooltip
            content={
              enabled
                ? 'Use the hub Dockerfile instead of the local Dockerfile. The checkout file is not modified.'
                : 'Use the configured local Dockerfile if it exists.'
            }
          >
            <span>
              <Switch
                name="hub-dockerfile"
                label="Use hub Dockerfile"
                checked={enabled}
                disabled={saving}
                onChange={(value) => {
                  setEnabled(value)
                  if (value) setActive('dockerfile')
                }}
              />
            </span>
          </Tooltip>
        )}
        {adhoc && !baseline.present && (
          <span className="font-mono text-2xs text-faint">Defaults</span>
        )}
        {dirty && <span className="font-mono text-2xs text-faint">Unsaved</span>}
        <button
          type="button"
          className="btn btn-primary"
          disabled={!canSave}
          onClick={() => void save()}
        >
          {saving ? 'Saving…' : 'Save'}
        </button>
        {baseline.present && (
          <Menu.Root>
            <Menu.Trigger
              ref={actionsTrigger}
              className="btn"
              disabled={saving}
              aria-label="Configuration actions"
            >
              ⋯
            </Menu.Trigger>
            <Surface width="w-56">
              <Menu.Item className={gravely} onClick={() => setConfirmation('delete')}>
                Delete configuration
              </Menu.Item>
            </Surface>
          </Menu.Root>
        )}
      </header>
      <Tabs.Root
        value={active}
        onValueChange={(value) => setActive(String(value))}
        className="flex min-h-0 flex-1 flex-col"
      >
        <div
          inert={saving}
          className="flex min-h-9 shrink-0 items-start border-b border-line bg-surface"
        >
          <Tabs.List
            aria-label={adhoc ? 'Configuration files' : 'Project configuration files'}
            className="flex min-w-0 flex-1 flex-wrap items-stretch gap-px px-1 *:min-h-[calc(--spacing(9)-1px)]"
          >
            <Tab
              value="yaml"
              selected={active === 'yaml'}
              selectedTabRef={selectedTabRef}
              onSelect={() => setActive('yaml')}
              unsaved={yamlDirty}
              tooltip={yamlPath}
              icon={<FileIcon name="sandbox.yaml" dir={false} />}
            >
              sandbox.yaml
            </Tab>
            {!adhoc && (
              <Tab
                value="dockerfile"
                selected={active === 'dockerfile'}
                selectedTabRef={selectedTabRef}
                onSelect={() => setActive('dockerfile')}
                unsaved={recipeDirty}
                tooltip={declaration.path}
                icon={<FileIcon name="Dockerfile" dir={false} />}
              >
                Dockerfile
              </Tab>
            )}
          </Tabs.List>
        </div>
        {failure && (
          <Notice severity="error" className="border-b border-line">
            <div className="flex flex-wrap items-center gap-3">
              <span>{failure}</span>
              {conflict && (
                <button
                  type="button"
                  className="btn"
                  disabled={saving}
                  onClick={() => setConfirmation('reload')}
                >
                  Reload
                </button>
              )}
            </div>
          </Notice>
        )}
        {(problems.length > 0 || sizeProblems.length > 0) && (
          <Notice severity="error" className="border-b border-line">
            <ul aria-label="Problems">
              {problems.map((problem) => (
                <li key={`${problem.from}:${problem.message}`}>
                  sandbox.yaml · line {problem.line} · {problem.message}
                </li>
              ))}
              {sizeProblems.map((problem) => (
                <li key={problem}>{problem}</li>
              ))}
            </ul>
          </Notice>
        )}
        <Tabs.Panel
          value="yaml"
          keepMounted
          className="flex min-h-0 flex-1 flex-col data-[hidden]:hidden"
        >
          <div className="flex h-8 shrink-0 items-center border-b border-line px-4 font-mono text-2xs text-faint">
            {yamlPath}
          </div>
          <div inert={saving} className="min-h-0 flex-1 overflow-hidden">
            <CodeView
              text={draft}
              editable
              onChange={setDraft}
              onSave={() => void save()}
              extensions={extensions}
            />
          </div>
        </Tabs.Panel>
        {!adhoc && (
          <Tabs.Panel
            value="dockerfile"
            keepMounted
            className="flex min-h-0 flex-1 flex-col data-[hidden]:hidden"
          >
            <div className="flex h-8 shrink-0 items-center gap-3 border-b border-line px-4 font-mono text-2xs text-faint">
              <span>{declaration.path}</span>
              <span className="flex-1" />
              <span>{enabled ? 'Hub override' : 'Not used'}</span>
            </div>
            <div inert={saving} className="min-h-0 flex-1 overflow-hidden">
              <CodeView
                text={dockerfile}
                language="dockerfile"
                editable
                onChange={setDockerfile}
                onSave={() => void save()}
                extensions={recipeExtensions}
              />
            </div>
          </Tabs.Panel>
        )}
      </Tabs.Root>
      {pending && (
        <Modal
          title={adhoc ? 'Unsaved sandbox configuration' : 'Unsaved project configuration'}
          subtitle={subject}
          insists
          sealed={saving}
          onCancel={() => setPending(undefined)}
          footer={
            <>
              <button type="button" className="btn mr-auto" disabled={saving} onClick={proceed}>
                Discard changes
              </button>
              <button
                type="button"
                className="btn"
                disabled={saving}
                onClick={() => setPending(undefined)}
              >
                Keep editing
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={!canSave}
                onClick={() => {
                  void save().then((saved) => {
                    if (saved) proceed()
                  })
                }}
              >
                Save &amp; return
              </button>
            </>
          }
        >
          {failure && <Notice severity="error">{failure}</Notice>}
        </Modal>
      )}
      {confirmation && (
        <Modal
          title={
            confirmation === 'reload'
              ? 'Discard changes and reload?'
              : adhoc
                ? 'Delete sandbox configuration?'
                : 'Delete project configuration?'
          }
          subtitle={subject}
          opener={confirmation === 'delete' ? actionsTrigger : undefined}
          insists
          sealed={saving}
          onCancel={() => setConfirmation(undefined)}
          footer={
            <>
              <button
                type="button"
                className="btn"
                disabled={saving}
                onClick={() => setConfirmation(undefined)}
              >
                Keep editing
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={saving}
                onClick={() => void replace()}
              >
                {confirmation === 'reload' ? 'Discard & reload' : 'Delete configuration'}
              </button>
            </>
          }
        >
          {failure && <Notice severity="error">{failure}</Notice>}
        </Modal>
      )}
    </section>
  )
}
