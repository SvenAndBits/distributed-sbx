import {
  createContext,
  type ReactElement,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react'
import {
  type Binding,
  type BindingOverrides,
  bindingConflict,
  bindingFromEvent,
  type CommandId,
  commands,
  formatBinding,
  HOTKEY_STORAGE_KEY,
  isMacPlatform,
  parsePreferences,
  resolveBindings,
  validateBinding,
} from './hotkey-bindings.ts'
import { Notice } from './notice.tsx'
import { Tooltip } from './tooltip.tsx'

export type HotkeyOptions = {
  element?: RefObject<HTMLElement | null>
  allowInEditable?: boolean
  /** Non-focusable file previews leave focus on body; retain their existing save ownership. */
  allowBody?: boolean
}
type Registration = {
  id: CommandId
  current: { handler: (() => void) | undefined; options: HotkeyOptions }
}
const overlays =
  '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"], [data-native-overlay], [popover][data-open]'
const editable =
  'input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="textbox"], .cm-editor'
const terminals = '.xterm, [data-hotkey-terminal]'

function hasKeyboardOverlay() {
  return [...document.querySelectorAll<HTMLElement>(overlays)].some((popup) => {
    // Defend popup ownership during exit, but not a keepMounted hidden/closed portal.
    for (let element: HTMLElement | null = popup; element; element = element.parentElement) {
      const style = getComputedStyle(element)
      if (element.hidden || style.display === 'none' || style.visibility === 'hidden') return false
    }
    return true
  })
}

function readPreferences() {
  try {
    return {
      overrides: parsePreferences(localStorage.getItem(HOTKEY_STORAGE_KEY)),
      failure: '',
      unusable: false,
    }
  } catch (error) {
    // Defend stored preferences: report bad/unreadable data and never overwrite it on load.
    return {
      overrides: {},
      failure: `Keyboard shortcuts unavailable: ${error instanceof Error ? error.message : String(error)} Use Reset all to clear these preferences.`,
      unusable: true,
    }
  }
}

function useHotkeyController() {
  const [preferences, setPreferences] = useState(readPreferences)
  const preferencesRef = useRef(preferences)
  const registrations = useRef(new Set<Registration>())
  const recording = useRef(false)
  const mac = isMacPlatform()
  const bindings = resolveBindings(preferences.overrides)
  // Defend operator choices: unusable preferences never activate substituted defaults.
  if (preferences.unusable) for (const { id } of commands) bindings[id] = null
  const updatePreferences = useCallback((next: typeof preferences) => {
    preferencesRef.current = next
    setPreferences(next)
  }, [])
  const register = useCallback((registration: Registration) => {
    registrations.current.add(registration)
    return () => {
      registrations.current.delete(registration)
    }
  }, [])
  const assign = useCallback(
    (id: CommandId, binding: Binding | null): string | null => {
      const current = preferencesRef.current
      // Defend unreadable operator data until an explicit reset succeeds.
      if (current.unusable)
        return 'Keyboard shortcut preferences are unavailable. Use Reset all before assigning shortcuts.'
      const invalid = binding === null ? null : validateBinding(binding)
      if (invalid) return invalid
      const conflict = bindingConflict(resolveBindings(current.overrides), id, binding)
      if (conflict)
        return `Already assigned to ${commands.find((command) => command.id === conflict)?.label}. Remove that binding first.`
      const overrides: BindingOverrides = { ...current.overrides, [id]: binding }
      try {
        localStorage.setItem(
          HOTKEY_STORAGE_KEY,
          JSON.stringify({ version: 1, bindings: overrides }),
        )
        updatePreferences({ overrides, failure: '', unusable: false })
        return null
      } catch (error) {
        const failure = `Could not save keyboard shortcuts: ${error instanceof Error ? error.message : String(error)}`
        updatePreferences({ ...current, failure })
        return failure
      }
    },
    [updatePreferences],
  )
  const reset = useCallback((): string | null => {
    try {
      localStorage.removeItem(HOTKEY_STORAGE_KEY)
      updatePreferences({ overrides: {}, failure: '', unusable: false })
      return null
    } catch (error) {
      const failure = `Could not reset keyboard shortcuts: ${error instanceof Error ? error.message : String(error)}`
      updatePreferences({ ...preferencesRef.current, failure })
      return failure
    }
  }, [updatePreferences])
  const setRecording = useCallback((active: boolean) => {
    recording.current = active
  }, [])

  useLayoutEffect(() => {
    const dispatch = (event: KeyboardEvent) => {
      // Defend input owners: overlays, terminal and native pages never opt in.
      if (
        preferencesRef.current.unusable ||
        recording.current ||
        event.defaultPrevented ||
        hasKeyboardOverlay()
      )
        return
      const target = event.target instanceof Element ? event.target : document.activeElement
      if (!target || target.closest(`${terminals}, iframe, [data-hotkey-native]`)) return
      const chord = bindingFromEvent(event, mac)
      if (!chord) return
      const resolved = resolveBindings(preferencesRef.current.overrides)
      const candidates = [...registrations.current].filter(({ id, current }) => {
        if (!current.handler || resolved[id] !== chord) return false
        const scope = current.options.element
        if (
          scope &&
          !scope.current?.contains(target) &&
          !(current.options.allowBody && target === document.body)
        )
          return false
        // Only a scoped file save may override an editor's native keymap.
        if (
          target.closest(editable) &&
          !(id === 'file.save' && scope && current.options.allowInEditable)
        )
          return false
        return true
      })
      // Defend the caller from ambiguous registrations; deepest explicit scope wins.
      const scoped = candidates.filter(({ current }) => current.options.element)
      const deepest = scoped.filter(
        (candidate) =>
          !scoped.some(
            (other) =>
              candidate !== other &&
              candidate.current.options.element?.current !==
                other.current.options.element?.current &&
              candidate.current.options.element?.current?.contains(
                other.current.options.element?.current ?? null,
              ),
          ),
      )
      const owners = deepest.length ? deepest : candidates
      if (owners.length !== 1) return
      event.preventDefault()
      event.stopPropagation()
      owners[0]?.current.handler?.()
    }
    const storage = (event: StorageEvent) => {
      // Defend this origin/profile from unrelated storage changes.
      if (event.key !== HOTKEY_STORAGE_KEY && event.key !== null) return
      try {
        if (event.storageArea !== localStorage) return
      } catch {
        // An inaccessible storage area is reported by the same preference boundary below.
        updatePreferences(readPreferences())
        return
      }
      updatePreferences(readPreferences())
    }
    window.addEventListener('keydown', dispatch, true)
    window.addEventListener('storage', storage)
    return () => {
      window.removeEventListener('keydown', dispatch, true)
      window.removeEventListener('storage', storage)
    }
  }, [mac, updatePreferences])
  return useMemo(
    () => ({
      bindings,
      mac,
      failure: preferences.failure,
      unusable: preferences.unusable,
      assign,
      reset,
      setRecording,
      register,
    }),
    [
      bindings,
      mac,
      preferences.failure,
      preferences.unusable,
      assign,
      reset,
      setRecording,
      register,
    ],
  )
}

const HotkeyContext = createContext<ReturnType<typeof useHotkeyController> | null>(null)

/** Preferences live in this browser profile and origin. All hub shortcuts leave terminal
 * and native page input alone; handlers expose existing controls. */
export function HotkeyProvider({ children }: { children: ReactNode }) {
  const controller = useHotkeyController()
  return (
    <HotkeyContext.Provider value={controller}>
      {controller.failure ? <Notice severity="error">{controller.failure}</Notice> : null}
      {children}
    </HotkeyContext.Provider>
  )
}

export function useHotkeys() {
  const context = useContext(HotkeyContext)
  if (!context) throw new Error('HotkeyProvider is required.')
  return context
}

/** Undefined means unavailable. A writable clean file still supplies its save handler. */
export function useHotkey(
  id: CommandId,
  handler: (() => void) | undefined,
  options: HotkeyOptions = {},
) {
  const { register } = useHotkeys()
  const registration = useRef<Registration>({ id, current: { handler, options } })
  useLayoutEffect(() => {
    registration.current.current = { handler, options }
  })
  useLayoutEffect(() => {
    registration.current.id = id
    return register(registration.current)
  }, [id, register])
}

export function ShortcutHint({ id }: { id: CommandId }) {
  const { bindings, mac } = useHotkeys()
  const binding = bindings[id]
  return binding ? (
    <kbd className="ml-auto shrink-0 pl-4 font-mono text-2xs text-faint">
      {formatBinding(binding, mac)}
    </kbd>
  ) : null
}

export function ShortcutTooltip({
  id,
  children,
  label,
}: {
  id: CommandId
  children: ReactElement
  label?: string
}) {
  return (
    <Tooltip
      content={
        <span className="flex items-center gap-2">
          {label ?? commands.find((command) => command.id === id)?.label}
          <ShortcutHint id={id} />
        </span>
      }
    >
      {children}
    </Tooltip>
  )
}
