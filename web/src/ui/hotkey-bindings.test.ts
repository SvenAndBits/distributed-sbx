import { expect, it } from 'vitest'
import {
  bindingConflict,
  bindingFromEvent,
  commands,
  defaultBindings,
  formatBinding,
  parsePreferences,
  resolveBindings,
  validateBinding,
} from './hotkey-bindings.ts'

it('should expose only existing controls with valid distinct defaults', () => {
  // given
  const assigned = Object.values(defaultBindings).filter((binding) => binding !== null)
  // when
  const errors = assigned.map(validateBinding)
  // then
  expect(commands).toHaveLength(20)
  expect(defaultBindings['screen.fleet']).toBeNull()
  expect(defaultBindings['screen.mcp']).toBeNull()
  expect(commands.at(-1)).toEqual({
    id: 'theme.menu',
    label: 'Theme menu',
    group: 'Interface',
    scope: 'Outside terminal',
  })
  expect(defaultBindings['theme.menu']).toBeNull()
  expect(assigned).toEqual(['Mod+,', 'Mod+Shift+Y', 'F2', 'Mod+S'])
  expect(errors).toEqual([null, null, null, null])
  expect(new Set(assigned).size).toBe(assigned.length)
})

it('should normalize modified function keys with exact platform modifiers and retain readable labels', () => {
  // given
  const event = {
    key: 'F13',
    metaKey: false,
    ctrlKey: true,
    altKey: false,
    shiftKey: false,
    repeat: false,
    isComposing: false,
    getModifierState: () => false,
  } as unknown as KeyboardEvent
  // when / then
  expect(bindingFromEvent(event, false)).toBe('Mod+F13')
  expect(bindingFromEvent({ ...event, shiftKey: true }, false)).toBe('Mod+Shift+F13')
  expect(bindingFromEvent({ ...event, ctrlKey: false, metaKey: true }, true)).toBe('Mod+F13')
  expect(bindingFromEvent({ ...event, ctrlKey: false, metaKey: true, shiftKey: true }, true)).toBe(
    'Mod+Shift+F13',
  )
  expect(bindingFromEvent({ ...event, ctrlKey: true, metaKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, ctrlKey: false, metaKey: true }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, altKey: true }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'F1' }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'F25' }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'F02' }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'F7', ctrlKey: false }, false)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'F2', ctrlKey: false }, false)).toBe('F2')
  expect(formatBinding('Mod+Shift+F13', false)).toBe('Ctrl+Shift+F13')
  expect(formatBinding('Mod+Shift+F13', true)).toBe('⌘⇧F13')
})

it('should reserve specific native function chords without excluding unrelated Shift or higher keys', () => {
  // given
  const reserved = [
    'Mod+F3',
    'Mod+F4',
    'Mod+F5',
    'Mod+Shift+F5',
    'Mod+F6',
    'Mod+Shift+F6',
    'Mod+F12',
    'Mod+Shift+F12',
  ]
  const supported = [
    'Mod+F2',
    'Mod+Shift+F2',
    'Mod+Shift+F3',
    'Mod+Shift+F4',
    'Mod+F7',
    'Mod+F8',
    'Mod+F9',
    'Mod+F10',
    'Mod+F13',
    'Mod+F24',
    'Mod+Shift+F24',
  ]
  // when / then
  expect(reserved.map(validateBinding)).toEqual(
    reserved.map(
      () => 'This shortcut is reserved by the browser, operating system or native editing.',
    ),
  )
  expect(supported.map(validateBinding)).toEqual(supported.map(() => null))
  expect(
    ['F3', 'Shift+F2', 'Mod+F1', 'Mod+F25', 'Mod+F02', 'Mod+Alt+F7', 'Mod+Shift+Shift+F7'].filter(
      (binding) => validateBinding(binding) === null,
    ),
  ).toEqual([])
})

it('should persist distinct supported function chords for every command without undefined bindings', () => {
  // given
  const available = Array.from({ length: 23 }, (_, index) => `F${index + 2}`)
    .flatMap((key) => [`Mod+${key}`, `Mod+Shift+${key}`])
    .filter((binding) => validateBinding(binding) === null)
  expect(new Set(available).size).toBeGreaterThanOrEqual(commands.length)
  const overrides = Object.fromEntries(commands.map(({ id }, index) => [id, available[index]]))
  // when
  const parsed = parsePreferences(JSON.stringify({ version: 1, bindings: overrides }))
  const resolved = resolveBindings(parsed)
  // then
  expect(parsed).toEqual(overrides)
  expect(Object.keys(resolved)).toHaveLength(20)
  expect(new Set(Object.values(resolved)).size).toBe(20)
  expect(Object.values(resolved).some((binding) => binding === undefined)).toBe(false)
  expect(Object.values(resolved).includes(null)).toBe(false)
  expect(() => parsePreferences('{"version":1,"bindings":{"topic.stop":"Mod+F5"}}')).toThrow(
    'Invalid keyboard shortcut preference: topic.stop.',
  )
})

it('should reject text, native editing and browser or OS reserved chords', () => {
  // given
  const rejected = [
    'A',
    'Enter',
    'Escape',
    'ArrowLeft',
    'Shift+A',
    'Ctrl+S',
    'Mod+W',
    'Mod+Shift+T',
    'Mod+Shift+N',
    'Mod+Alt+Q',
    'Mod+L',
    'Mod+R',
    'Mod+P',
    'Mod+1',
    'Mod+C',
    'Mod+V',
    'Mod+Shift+V',
    'Mod+Shift+X',
    'Mod+Shift+D',
    'Mod+Shift+O',
    'Mod+Z',
    'Mod+Shift+Z',
    'Mod+Shift+J',
    'Mod+Shift+I',
    'Mod+D',
    'Mod+Shift+B',
    'Mod+E',
    'Mod+K',
    'Mod+G',
    'Mod+Shift+G',
    'Mod+Shift+K',
  ]
  // when
  const valid = rejected.filter((binding) => validateBinding(binding) === null)
  // then
  expect(valid).toEqual([])
  expect(validateBinding('Mod+Shift+Y')).toBeNull()
  expect(validateBinding('F2')).toBeNull()
})

it('should reserve chords by modifiers without rejecting safe Shift variants', () => {
  // given
  const supported = ['Mod+,', 'Mod+S', 'Mod+Shift+E', 'Mod+Shift+Y', 'Mod+Shift+M', 'Mod+;', 'F2']
  // when / then
  expect(supported.map(validateBinding)).toEqual([null, null, null, null, null, null, null])
  expect(validateBinding('Mod+E')).toBe(
    'This shortcut is reserved by the browser, operating system or native editing.',
  )
  expect(validateBinding('Mod+Y')).toBe(
    'This shortcut is reserved by the browser, operating system or native editing.',
  )
})

it('should consistently reject Option symbols and shifted punctuation without guessing physical keys', () => {
  // given
  const event = {
    key: ',',
    metaKey: true,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    repeat: false,
    isComposing: false,
    getModifierState: () => false,
  } as unknown as KeyboardEvent
  // when / then
  expect(bindingFromEvent(event, true)).toBe('Mod+,')
  expect(validateBinding('Mod+,')).toBeNull()
  expect(bindingFromEvent({ ...event, key: '<', shiftKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, key: ',', shiftKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, key: ':', shiftKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 'ß', altKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, key: 's', altKey: true }, true)).toBeNull()
  expect(validateBinding('Mod+Shift+,')).toBe(
    'Use a Ctrl/Cmd chord or F2; text and navigation keys are reserved.',
  )
  expect(validateBinding('Mod+Alt+S')).toBe(
    'Use a Ctrl/Cmd chord or F2; text and navigation keys are reserved.',
  )
  expect(() => parsePreferences('{"version":1,"bindings":{"topic.stop":"Mod+Alt+S"}}')).toThrow(
    'Invalid keyboard shortcut preference: topic.stop.',
  )
})

it('should preserve removed defaults and reject malformed or conflicting stored choices', () => {
  // given
  const preferences = '{"version":1,"bindings":{"file.save":null,"topic.stop":"Mod+Shift+M"}}'
  // when
  const resolved = resolveBindings(parsePreferences(preferences))
  // then
  expect(resolved['file.save']).toBeNull()
  expect(resolved['topic.stop']).toBe('Mod+Shift+M')
  expect(resolved['screen.settings']).toBe('Mod+,')
  expect(() => parsePreferences('{"version":2,"bindings":{}}')).toThrow(
    'Unsupported keyboard shortcut preferences.',
  )
  expect(() => parsePreferences('{"version":1,"bindings":{"palette":"Mod+K"}}')).toThrow(
    'Invalid keyboard shortcut preference: palette.',
  )
  expect(() => parsePreferences('{"version":1,"bindings":{"topic.stop":"Mod+W"}}')).toThrow(
    'Invalid keyboard shortcut preference: topic.stop.',
  )
  expect(() => parsePreferences('{"version":1,"bindings":{"topic.stop":"Mod+,"}}')).toThrow(
    'Conflicting keyboard shortcut preferences: screen.settings and topic.stop.',
  )
  expect(bindingConflict(resolved, 'topic.new', 'Mod+Shift+M')).toBe('topic.stop')
})

it('should display platform modifiers and match exactly without composing, repeat or AltGraph', () => {
  // given
  const event = {
    key: 's',
    metaKey: true,
    ctrlKey: false,
    altKey: false,
    shiftKey: false,
    repeat: false,
    isComposing: false,
    getModifierState: () => false,
  } as unknown as KeyboardEvent
  // when / then
  expect(bindingFromEvent(event, true)).toBe('Mod+S')
  expect(bindingFromEvent(event, false)).toBeNull()
  expect(bindingFromEvent({ ...event, ctrlKey: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, repeat: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, isComposing: true }, true)).toBeNull()
  expect(bindingFromEvent({ ...event, getModifierState: () => true }, true)).toBeNull()
  expect(formatBinding('Mod+Shift+Y', true)).toBe('⌘⇧Y')
  expect(formatBinding('Mod+Shift+Y', false)).toBe('Ctrl+Shift+Y')
})
