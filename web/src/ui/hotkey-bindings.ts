/** Only controls already present in the hub belong in this registry. */
export const commands = [
  { id: 'screen.hub', label: 'Hub', group: 'Screens', scope: 'Outside terminal' },
  { id: 'screen.projects', label: 'Projects', group: 'Screens', scope: 'Outside terminal' },
  { id: 'screen.nodes', label: 'Nodes', group: 'Screens', scope: 'Outside terminal' },
  { id: 'screen.fleet', label: 'Fleet', group: 'Screens', scope: 'Outside terminal' },
  { id: 'screen.mcp', label: 'MCP', group: 'Screens', scope: 'Outside terminal' },
  { id: 'screen.settings', label: 'Settings', group: 'Screens', scope: 'Outside terminal' },
  { id: 'topic.new', label: 'New topic', group: 'Topics', scope: 'Outside terminal' },
  { id: 'topic.rename', label: 'Rename topic', group: 'Topics', scope: 'Selected topic' },
  { id: 'topic.stop', label: 'Stop / start topic', group: 'Topics', scope: 'Selected topic' },
  {
    id: 'topic.archive',
    label: 'Archive / restore topic',
    group: 'Topics',
    scope: 'Selected topic',
  },
  { id: 'topic.restart', label: 'Restart topic', group: 'Topics', scope: 'Selected sandbox topic' },
  {
    id: 'topic.recreate',
    label: 'Destroy & recreate topic',
    group: 'Topics',
    scope: 'Selected sandbox topic',
  },
  {
    id: 'topic.changeImage',
    label: 'Change image',
    group: 'Topics',
    scope: 'Selected sandbox topic',
  },
  { id: 'topic.delete', label: 'Delete topic', group: 'Topics', scope: 'Selected topic' },
  {
    id: 'pane.newTerminal',
    label: 'New terminal',
    group: 'Panes & files',
    scope: 'Selected topic',
  },
  { id: 'pane.close', label: 'Close pane', group: 'Panes & files', scope: 'Focused pane' },
  {
    id: 'pane.browseFiles',
    label: 'Browse files',
    group: 'Panes & files',
    scope: 'Selected topic',
  },
  {
    id: 'file.save',
    label: 'Save file',
    group: 'Panes & files',
    scope: 'Writable file pane (including editor)',
  },
  {
    id: 'file.keepOpen',
    label: 'Keep file open',
    group: 'Panes & files',
    scope: 'Preview file pane',
  },
  { id: 'theme.menu', label: 'Theme menu', group: 'Interface', scope: 'Outside terminal' },
] as const

export type CommandId = (typeof commands)[number]['id']
/** Canonical chord, e.g. Mod+Shift+Y. Mod is Cmd on macOS, Ctrl elsewhere. */
export type Binding = string
export type BindingOverrides = Partial<Record<CommandId, Binding | null>>
export type Bindings = Record<CommandId, Binding | null>
export const HOTKEY_STORAGE_KEY = 'distributed.hotkeys.v1'
export const defaultBindings: Bindings = Object.fromEntries(
  commands.map(({ id }) => [id, null]),
) as Bindings
Object.assign(defaultBindings, {
  'screen.settings': 'Mod+,',
  'topic.new': 'Mod+Shift+Y',
  'topic.rename': 'F2',
  'file.save': 'Mod+S',
})

export function resolveBindings(overrides: BindingOverrides): Bindings {
  return { ...defaultBindings, ...overrides }
}

export function isMacPlatform(): boolean {
  return /Mac|iPhone|iPad/.test(navigator.platform)
}

export function formatBinding(binding: Binding, mac = isMacPlatform()): string {
  return binding
    .split('+')
    .map((part) => (part === 'Mod' ? (mac ? '⌘' : 'Ctrl') : part === 'Shift' && mac ? '⇧' : part))
    .join(mac ? '' : '+')
}

const functionKey = /^F(?:[2-9]|1[0-9]|2[0-4])$/

export function bindingFromEvent(event: KeyboardEvent, mac = isMacPlatform()): Binding | null {
  // Defend native composition, key repeat and international keyboard input.
  if (event.isComposing || event.repeat || event.altKey || event.getModifierState('AltGraph'))
    return null
  const mod = mac ? event.metaKey : event.ctrlKey
  if (mac ? event.ctrlKey : event.metaKey) return null
  const key = event.key.length === 1 ? event.key.toUpperCase() : event.key
  if (key === 'F2' && !mod && !event.altKey && !event.shiftKey) return 'F2'
  // Defend layout-produced symbols: shifted punctuation and Option chords are unsupported.
  if (
    !mod ||
    (!functionKey.test(key) && !(event.shiftKey ? /^[A-Z0-9]$/ : /^[A-Z0-9,.;/]$/).test(key))
  )
    return null
  return ['Mod', ...(event.shiftKey ? ['Shift'] : []), key].join('+')
}

// Union of native browser/OS/editing chords on supported platforms. Mod+S is
// deliberately available for the scoped file save control; Mod+, opens Settings.
const reservedChords = new Set([
  // Electron's existing inspector shortcut owns every F12 chord before the renderer receives it.
  'Mod+F12',
  'Mod+Shift+F12',
  'Mod+A',
  'Mod+B',
  'Mod+C',
  'Mod+D',
  'Mod+E',
  'Mod+F',
  'Mod+G',
  'Mod+H',
  'Mod+I',
  'Mod+J',
  'Mod+K',
  'Mod+L',
  'Mod+M',
  'Mod+N',
  'Mod+O',
  'Mod+P',
  'Mod+Q',
  'Mod+R',
  'Mod+T',
  'Mod+U',
  'Mod+V',
  'Mod+W',
  'Mod+X',
  'Mod+Y',
  'Mod+Z',
  'Mod+Shift+A',
  'Mod+Shift+B',
  'Mod+Shift+C',
  'Mod+Shift+D',
  'Mod+Shift+F',
  'Mod+Shift+G',
  'Mod+Shift+H',
  'Mod+Shift+I',
  'Mod+Shift+J',
  'Mod+Shift+K',
  'Mod+Shift+L',
  'Mod+Shift+N',
  'Mod+Shift+O',
  'Mod+Shift+P',
  'Mod+Shift+Q',
  'Mod+Shift+R',
  'Mod+Shift+S',
  'Mod+Shift+T',
  'Mod+Shift+U',
  'Mod+Shift+V',
  'Mod+Shift+W',
  'Mod+Shift+X',
  'Mod+Shift+Z',
  // Cmd+F3 shows the macOS desktop; Ctrl+F4 closes the current browser tab.
  'Mod+F3',
  'Mod+F4',
  // Ctrl+F5 and Ctrl+Shift+F5 reload without cache.
  'Mod+F5',
  'Mod+Shift+F5',
  // Ctrl+F6 / Ctrl+Shift+F6 move between browser frames and focus regions.
  'Mod+F6',
  'Mod+Shift+F6',
])

export function validateBinding(binding: Binding): string | null {
  // Defend native text/navigation and browser/OS shortcuts on both platforms.
  if (binding === 'F2') return null
  const key = binding.split('+').at(-1) ?? ''
  const supportedFunctionChord = /^Mod\+(Shift\+)?F\d+$/.test(binding) && functionKey.test(key)
  if (!supportedFunctionChord && !/^Mod\+([A-Z0-9,.;/]|Shift\+[A-Z0-9])$/.test(binding))
    return 'Use a Ctrl/Cmd chord or F2; text and navigation keys are reserved.'
  if (/^[0-9]$/.test(key) || reservedChords.has(binding))
    return 'This shortcut is reserved by the browser, operating system or native editing.'
  return null
}

export function bindingConflict(
  bindings: Bindings,
  id: CommandId,
  binding: Binding | null,
): CommandId | undefined {
  return binding === null
    ? undefined
    : commands.find((command) => command.id !== id && bindings[command.id] === binding)?.id
}

/** Reject the whole stored document rather than silently discarding an operator's choices. */
export function parsePreferences(raw: string | null): BindingOverrides {
  if (raw === null) return {}
  const value: unknown = JSON.parse(raw)
  if (typeof value !== 'object' || value === null || Array.isArray(value))
    throw new Error('Invalid keyboard shortcut preferences.')
  const record = value as Record<string, unknown>
  if (
    record.version !== 1 ||
    Object.keys(record).some((key) => key !== 'version' && key !== 'bindings') ||
    typeof record.bindings !== 'object' ||
    record.bindings === null ||
    Array.isArray(record.bindings)
  )
    throw new Error('Unsupported keyboard shortcut preferences.')
  const overrides: BindingOverrides = {}
  for (const [key, binding] of Object.entries(record.bindings)) {
    const command = commands.find(({ id }) => id === key)
    if (
      !command ||
      (binding !== null && (typeof binding !== 'string' || validateBinding(binding) !== null))
    )
      throw new Error(`Invalid keyboard shortcut preference: ${key}.`)
    overrides[command.id] = binding as Binding | null
  }
  const resolved = resolveBindings(overrides)
  for (const { id } of commands) {
    const conflict = bindingConflict(resolved, id, resolved[id])
    if (conflict)
      throw new Error(`Conflicting keyboard shortcut preferences: ${id} and ${conflict}.`)
  }
  return overrides
}
