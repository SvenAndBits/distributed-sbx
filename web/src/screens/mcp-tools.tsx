import { Collapsible } from '@base-ui/react/collapsible'
import { Radio } from '@base-ui/react/radio'
import { RadioGroup } from '@base-ui/react/radio-group'
import { Tabs } from '@base-ui/react/tabs'
import { Toggle } from '@base-ui/react/toggle'
import { ToggleGroup } from '@base-ui/react/toggle-group'
import type { MCPLevel, MCPTool } from '../api/mcp.ts'
import { ChevronRightIcon, CompleteIcon, DeniedIcon, ResetIcon, WarningIcon } from '../ui/icons.tsx'
import { Details, IconButton } from '../ui/kit.tsx'
import { Scrolled } from '../ui/scroll-area.tsx'
import { Tooltip } from '../ui/tooltip.tsx'

const levels = [
  { value: 'allow', label: 'Allow', group: 'Allow all', Icon: CompleteIcon },
  { value: 'approval', label: 'Needs approval', group: 'Approval for all', Icon: WarningIcon },
  { value: 'blocked', label: 'Blocked', group: 'Block all', Icon: DeniedIcon },
] as const

export type PermissionTool = MCPTool & { baseline: MCPLevel; overridden: boolean }

export function MCPToolRow({
  tool,
  disabled,
  onChange,
}: {
  tool: PermissionTool
  disabled: boolean
  onChange: (level: MCPLevel | undefined) => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-2 border-b border-line py-3 last:border-0">
      <span className="min-w-0 flex-1 text-xs">{tool.title}</span>
      {tool.info && (
        <Details about={tool.title} title={tool.title}>
          {tool.info}
        </Details>
      )}
      <ToggleGroup
        multiple={false}
        value={[tool.level]}
        disabled={disabled}
        aria-label={`${tool.title} access`}
        className="flex rounded-md border border-line p-0.5"
        onValueChange={(values) => {
          // Caller validation: deselecting the active toggle cannot clear a tool's level.
          if (values.length) onChange(values[0] as MCPLevel)
        }}
      >
        {levels.map((level) => (
          <Tooltip key={level.value} content={level.label}>
            <Toggle
              value={level.value}
              aria-label={`${tool.title}: ${level.label}`}
              className="flex size-7 items-center justify-center rounded text-dim hover:bg-wash data-pressed:bg-wash-2 data-pressed:text-ink"
            >
              <level.Icon />
            </Toggle>
          </Tooltip>
        ))}
      </ToggleGroup>
      {(tool.overridden || tool.level !== tool.baseline) && (
        <IconButton
          label={`Reset ${tool.title}`}
          disabled={disabled}
          onClick={() => onChange(undefined)}
        >
          <ResetIcon />
        </IconButton>
      )}
    </div>
  )
}

function GroupTools({
  group,
  tools,
  disabled,
  onChange,
}: {
  group: string
  tools: PermissionTool[]
  disabled: boolean
  onChange: (tools: PermissionTool[], level: MCPLevel | undefined) => void
}) {
  const chosen = new Set(tools.map((tool) => tool.level))
  const uniform = chosen.size === 1 ? [...chosen][0] : 'custom'
  return (
    <>
      <div className="flex flex-wrap items-center gap-2 border-b border-line pb-3">
        <RadioGroup
          aria-label={`${group} access`}
          value={uniform}
          disabled={disabled}
          onValueChange={(value) => onChange(tools, value as MCPLevel)}
          className="flex flex-wrap gap-1"
        >
          {levels.map((level) => (
            <Radio.Root
              key={level.value}
              value={level.value}
              className="btn gap-1 data-checked:border-accent data-checked:text-accent"
            >
              <level.Icon />
              {level.group}
            </Radio.Root>
          ))}
          <Radio.Root
            value="custom"
            disabled
            className="btn data-checked:border-accent data-checked:text-accent"
          >
            Custom
          </Radio.Root>
        </RadioGroup>
        {tools.some((tool) => tool.overridden || tool.level !== tool.baseline) && (
          <IconButton
            label={`Reset ${group}`}
            disabled={disabled}
            onClick={() => onChange(tools, undefined)}
          >
            <ResetIcon />
          </IconButton>
        )}
      </div>
      {tools.map((tool) => (
        <MCPToolRow
          key={tool.name}
          tool={tool}
          disabled={disabled}
          onChange={(level) => onChange([tool], level)}
        />
      ))}
    </>
  )
}

/** Rows shared by the hub page and both topic editors; only dialogs use vertical tabs. */
export function MCPTools({
  tools,
  columns = false,
  disabled = false,
  onChange,
}: {
  tools: PermissionTool[]
  columns?: boolean
  disabled?: boolean
  onChange: (tools: PermissionTool[], level: MCPLevel | undefined) => void
}) {
  const groups = [...new Set(tools.map((tool) => tool.group))]
  const grouped = (group: string) => tools.filter((tool) => tool.group === group)
  if (columns)
    return (
      <Tabs.Root
        defaultValue={groups[0]}
        orientation="vertical"
        className="grid h-[28rem] grid-cols-[12rem_minmax(0,1fr)] gap-5"
      >
        <Scrolled>
          <Tabs.List aria-label="Tool groups" className="grid gap-1">
            {groups.map((group) => {
              const rows = grouped(group)
              const chosen = new Set(rows.map((tool) => tool.level))
              return (
                <Tabs.Tab
                  key={group}
                  value={group}
                  className="rounded-md px-3 py-2 text-left hover:bg-wash data-active:bg-wash-2"
                >
                  <span className="flex justify-between gap-2 text-xs">
                    {group}
                    <span className="text-dim">{rows.length}</span>
                  </span>
                  <span className="text-2xs text-dim">
                    {chosen.size === 1
                      ? levels.find((level) => chosen.has(level.value))?.label
                      : 'Custom'}
                  </span>
                </Tabs.Tab>
              )
            })}
          </Tabs.List>
        </Scrolled>
        {groups.map((group) => (
          <Tabs.Panel key={group} value={group} className="min-h-0 min-w-0">
            <Scrolled className="h-full">
              <GroupTools
                group={group}
                tools={grouped(group)}
                disabled={disabled}
                onChange={onChange}
              />
            </Scrolled>
          </Tabs.Panel>
        ))}
      </Tabs.Root>
    )
  return (
    <div className="divide-y divide-line rounded-xl border border-line bg-card">
      {groups.map((group) => (
        <Collapsible.Root key={group} defaultOpen className="p-4">
          <Collapsible.Trigger className="group mb-3 flex w-full items-center gap-2 text-sm font-medium">
            <span className="group-data-panel-open:rotate-90">
              <ChevronRightIcon />
            </span>
            {group}
            <span className="ml-auto text-xs text-dim">{grouped(group).length}</span>
          </Collapsible.Trigger>
          <Collapsible.Panel>
            <GroupTools
              group={group}
              tools={grouped(group)}
              disabled={disabled}
              onChange={onChange}
            />
          </Collapsible.Panel>
        </Collapsible.Root>
      ))}
    </div>
  )
}
