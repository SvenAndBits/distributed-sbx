import { useCallback, useEffect, useMemo, useState } from 'react'
import type { MCPCatalog, MCPClient, MCPLevel, MCPOverrides, MCPTopicSettings } from '../api/mcp.ts'
import { Card } from '../ui/card.tsx'
import { Modal, Switch } from '../ui/kit.tsx'
import { poll } from '../ui/poll.ts'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Skeleton } from '../ui/skeleton.tsx'
import { PolledMCPApprovals } from './mcp-approvals.tsx'
import { MCPToolRow, MCPTools, type PermissionTool } from './mcp-tools.tsx'

export const MCP_DOCS = 'https://github.com/SvenAndBits/distributed-sbx/blob/main/docs/mcp.md'
const REFRESH = 2000

/** Writes exclude polls; older reads cannot overwrite a saved permission. */
function useMCP(api: MCPClient, topicId?: string) {
  const [catalog, setCatalog] = useState<MCPCatalog>()
  const [settings, setSettings] = useState<MCPTopicSettings>()
  const [failure, setFailure] = useState('')
  const [busy, setBusy] = useState(false)
  const scope = useMemo(
    () => ({ api, topicId, live: false, generation: 0, writing: false }),
    [api, topicId],
  )
  const refresh = useCallback(async () => {
    const generation = ++scope.generation
    try {
      const [catalog, settings] = await Promise.all([
        api.mcpCatalog(),
        topicId === undefined ? undefined : api.topicMCP(topicId),
      ])
      // Detached and superseded reads cannot replace this editor's settings.
      if (scope.live && scope.generation === generation) {
        setCatalog(catalog)
        setSettings(settings)
        setFailure('')
      }
    } catch (error) {
      if (scope.live && scope.generation === generation)
        setFailure(error instanceof Error ? error.message : String(error))
    }
  }, [api, topicId, scope])
  useEffect(() => {
    scope.live = true
    const stop = poll(async () => {
      if (!scope.writing) await refresh()
    }, REFRESH)
    return () => {
      scope.live = false
      scope.generation++
      stop()
    }
  }, [refresh, scope])
  const write = async (operation: () => Promise<void>) => {
    // Caller validation: detached editors and repeated clicks cannot start another write.
    if (!scope.live || scope.writing) return
    scope.writing = true
    scope.generation++
    setBusy(true)
    try {
      await operation()
      if (scope.live) await refresh()
    } catch (error) {
      if (scope.live) {
        await refresh()
        setFailure(error instanceof Error ? error.message : String(error))
      }
    } finally {
      scope.writing = false
      if (scope.live) setBusy(false)
    }
  }
  const tools: PermissionTool[] =
    catalog?.tools.map((tool) => ({
      ...tool,
      baseline: topicId === undefined ? tool.defaultLevel : tool.level,
      level: topicId === undefined ? tool.level : (settings?.overrides[tool.name] ?? tool.level),
      overridden: Object.hasOwn(
        topicId === undefined ? catalog.overrides : (settings?.overrides ?? {}),
        tool.name,
      ),
    })) ?? []
  const change = (changed: PermissionTool[], level: MCPLevel | undefined) =>
    void write(async () => {
      for (const tool of changed) {
        if (topicId === undefined) await api.setMCPTool(tool.name, level)
        else await api.setTopicMCPTool(topicId, tool.name, level)
      }
    })
  return { catalog, settings, tools, failure, busy, refresh, write, change }
}

export function MCPScreen({ api }: { api: MCPClient }) {
  const state = useMCP(api)
  return (
    <Scrolled className="flex-1" content="mx-auto w-full max-w-5xl space-y-6 p-6">
      <header className="flex items-center justify-between">
        <h1 className="text-lg font-medium">MCP</h1>
        <a
          href={MCP_DOCS}
          target="_blank"
          rel="noreferrer"
          className="text-xs text-link hover:underline"
        >
          Documentation
        </a>
      </header>
      {state.failure && (
        <p role="alert" className="text-xs text-bad-ink">
          {state.failure}
        </p>
      )}
      {!state.catalog ? (
        <Skeleton className="h-40 w-full" />
      ) : (
        <MCPTools tools={state.tools} disabled={state.busy} onChange={state.change} />
      )}
      <PolledMCPApprovals api={api} onDecision={state.refresh} />
    </Scrolled>
  )
}

export function TopicMCP({ api, topicId }: { api: MCPClient; topicId: string }) {
  const state = useMCP(api, topicId)
  const [open, setOpen] = useState(false)
  return (
    <Card
      name="MCP"
      className=""
      title={
        <Switch
          name="topic-mcp"
          label="Distributed MCP server"
          checked={state.settings?.enabled ?? false}
          disabled={!state.settings || state.busy}
          onChange={(enabled) => void state.write(() => api.setTopicMCP(topicId, enabled))}
        />
      }
      action={
        <button
          type="button"
          className="btn"
          disabled={!state.settings || !state.catalog || state.busy}
          onClick={() => setOpen(true)}
        >
          Manage tools
        </button>
      }
    >
      {state.failure && (
        <p role="alert" className="text-xs text-bad-ink">
          {state.failure}
        </p>
      )}
      {!state.settings ? (
        <Skeleton className="h-8 w-full" />
      ) : (
        state.tools
          .filter((tool) => tool.overridden || tool.level !== tool.baseline)
          .map((tool) => (
            <MCPToolRow
              key={tool.name}
              tool={tool}
              disabled={state.busy}
              onChange={(level) => state.change([tool], level)}
            />
          ))
      )}
      <PolledMCPApprovals api={api} topicId={topicId} onDecision={state.refresh} />
      {open && (
        <Modal
          title="MCP tools"
          wide
          onCancel={() => setOpen(false)}
          sealed={state.busy}
          footer={
            <button
              type="button"
              className="btn"
              disabled={state.busy}
              onClick={() => setOpen(false)}
            >
              Done
            </button>
          }
        >
          {state.failure && (
            <p role="alert" className="text-xs text-bad-ink">
              {state.failure}
            </p>
          )}
          <MCPTools tools={state.tools} columns disabled={state.busy} onChange={state.change} />
        </Modal>
      )}
    </Card>
  )
}

export function NewTopicMCP({
  api,
  enabled,
  overrides,
  onEnabled,
  onOverrides,
  disabled,
}: {
  api: MCPClient
  enabled: boolean
  overrides: MCPOverrides
  onEnabled: (enabled: boolean) => void
  onOverrides: (overrides: MCPOverrides) => void
  disabled: boolean
}) {
  const [open, setOpen] = useState(false)
  const [catalog, setCatalog] = useState<MCPCatalog>()
  const [failure, setFailure] = useState('')
  useEffect(() => {
    let live = true
    api
      .mcpCatalog()
      .then((answer) => {
        if (live) setCatalog(answer)
      })
      .catch((error: unknown) => {
        if (live) setFailure(error instanceof Error ? error.message : String(error))
      })
    return () => {
      live = false
    }
  }, [api])
  const tools =
    catalog?.tools.map((tool) => ({
      ...tool,
      baseline: tool.level,
      level: overrides[tool.name] ?? tool.level,
      overridden: Object.hasOwn(overrides, tool.name),
    })) ?? []
  return (
    <div className="grid gap-1">
      <Switch
        name="new-mcp"
        label="Distributed MCP server"
        checked={enabled}
        disabled={disabled}
        onChange={onEnabled}
      />
      {enabled && (
        <button
          type="button"
          className="justify-self-start pl-[2.375rem] text-2xs text-link hover:underline"
          disabled={disabled || !catalog}
          onClick={() => setOpen(true)}
        >
          Customize tools
        </button>
      )}
      {failure && (
        <p role="alert" className="text-xs text-bad-ink">
          {failure}
        </p>
      )}
      {open && (
        <Modal
          title="MCP tools"
          wide
          onCancel={() => setOpen(false)}
          footer={
            <button type="button" className="btn" onClick={() => setOpen(false)}>
              Done
            </button>
          }
        >
          <MCPTools
            tools={tools}
            columns
            disabled={disabled}
            onChange={(changed, level) => {
              const next = { ...overrides }
              for (const tool of changed) {
                if (level === undefined || level === tool.baseline) delete next[tool.name]
                else next[tool.name] = level
              }
              onOverrides(next)
            }}
          />
        </Modal>
      )}
    </div>
  )
}
