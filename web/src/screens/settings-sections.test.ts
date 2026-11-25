import { existsSync } from 'node:fs'
import { expect, it } from 'vitest'
import { settingSections } from './settings-sections.tsx'

it('links every settings section to a documentation page that exists', () => {
  const missing = settingSections
    .flatMap((section) => ('docs' in section.about ? [section.about.docs] : []))
    .filter((page) => !existsSync(new URL(`../../../docs/${page}`, import.meta.url)))
  expect(missing).toEqual([])
})

it('keeps Fleet keys in Account after GitLab and sandbox SSH separate', () => {
  const index = settingSections.findIndex((section) => section.id === 'fleet-key-settings')
  expect(settingSections[index - 1]?.id).toBe('gitlab-settings')
  expect(settingSections[index]).toEqual({
    id: 'fleet-key-settings',
    label: 'SSH keys',
    group: 'Account',
    reach: { sandbox: 'Sandboxed topics' },
    about: {
      docs: 'fleet.md',
      text: 'Encrypted SSH keys for Fleet machine access. Private keys remain in hubd.',
    },
  })
  expect(settingSections.find((section) => section.id === 'ssh-settings')).toMatchObject({
    label: 'SSH keys and signing',
    group: 'Sandbox',
    reach: { sandbox: 'Sandboxed topics' },
  })
})
