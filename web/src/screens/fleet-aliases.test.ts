import { expect, it } from 'vitest'
import { formatFleetAliases, parseFleetAliases } from './fleet-aliases.ts'

it('parses empty and trimmed comma-separated aliases', () => {
  expect(parseFleetAliases('   ')).toEqual([])
  expect(parseFleetAliases(' builder, staging , mac mini ')).toEqual([
    'builder',
    'staging',
    'mac mini',
  ])
})

it('round-trips aliases containing commas and quotes', () => {
  const aliases = ['east, staging', 'the "builder"', 'ordinary']
  expect(formatFleetAliases(aliases)).toBe('"east, staging", "the ""builder""", ordinary')
  expect(parseFleetAliases(formatFleetAliases(aliases))).toEqual(aliases)
})

it('retains empty entries for server validation rather than silently removing them', () => {
  expect(parseFleetAliases('one,,two,')).toEqual(['one', '', 'two', ''])
  expect(parseFleetAliases('""')).toEqual([''])
})

it('accepts literal quotes inside unquoted aliases', () => {
  expect(parseFleetAliases('the "builder"')).toEqual(['the "builder"'])
})

it('refuses incomplete or ambiguous quoted aliases', () => {
  expect(() => parseFleetAliases('"east, staging')).toThrow('closing quote')
  expect(() => parseFleetAliases('"east" staging')).toThrow('followed by a comma')
})
