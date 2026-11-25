import { describe, expect, it } from 'vitest'

import {
  back,
  began,
  canBack,
  canForward,
  crumbs,
  forward,
  here,
  pathTrouble,
  push,
} from './browsing.ts'

describe('crumbs', () => {
  it('names every ancestor, root first and the directory itself last', () => {
    expect(crumbs('/home/ada/src')).toEqual([
      { name: '/', path: '/' },
      { name: 'home', path: '/home' },
      { name: 'ada', path: '/home/ada' },
      { name: 'src', path: '/home/ada/src' },
    ])
  })

  it('is a trail of one at the filesystem root', () => {
    expect(crumbs('/')).toEqual([{ name: '/', path: '/' }])
  })

  it('does not make a crumb out of a trailing slash', () => {
    expect(crumbs('/srv/work/')).toEqual([
      { name: '/', path: '/' },
      { name: 'srv', path: '/srv' },
      { name: 'work', path: '/srv/work' },
    ])
  })
})

describe('pathTrouble', () => {
  it('takes an absolute path', () => {
    expect(pathTrouble('/srv/work')).toBeUndefined()
    expect(pathTrouble('/')).toBeUndefined()
    expect(pathTrouble('  /srv/work  ')).toBeUndefined()
  })

  it('refuses a relative one, because there is nothing for it to be relative to', () => {
    expect(pathTrouble('work/notes')).toBe('A path has to be absolute, beginning with “/”.')
  })

  it('refuses a home shortcut by name rather than sending it', () => {
    // The node would look for a directory literally called `~`, and answer
    // that no such thing exists — which reads like the home directory being
    // missing rather than like the shortcut not being one.
    expect(pathTrouble('~/src')).toBe('“~” is not expanded here — type the whole path.')
  })

  it('refuses an empty field', () => {
    expect(pathTrouble('')).toBe('A path is needed.')
    expect(pathTrouble('   ')).toBe('A path is needed.')
  })
})

describe('History', () => {
  it('starts where the tab opened, with nowhere to go', () => {
    const trail = began('/srv/work')

    expect(here(trail)).toBe('/srv/work')
    expect(canBack(trail)).toBe(false)
    expect(canForward(trail)).toBe(false)
  })

  it('walks back and forward over the places visited', () => {
    const trail = push(push(began('/a'), '/a/b'), '/a/b/c')

    expect(here(trail)).toBe('/a/b/c')
    expect(canBack(trail)).toBe(true)
    expect(canForward(trail)).toBe(false)

    const stepped = back(back(trail))
    expect(here(stepped)).toBe('/a')
    expect(canBack(stepped)).toBe(false)
    expect(canForward(stepped)).toBe(true)
    expect(here(forward(stepped))).toBe('/a/b')
    // And the trail itself is untouched by walking it: every move answers a
    // new history rather than editing the one it was given.
    expect(here(trail)).toBe('/a/b/c')
  })

  it('does nothing at either end', () => {
    const trail = began('/a')

    expect(back(trail)).toBe(trail)
    expect(forward(trail)).toBe(trail)
  })

  it('drops what was ahead when the walk goes somewhere else', () => {
    const trail = push(push(began('/a'), '/a/b'), '/a/b/c')

    const elsewhere = push(back(trail), '/tmp')

    expect(here(elsewhere)).toBe('/tmp')
    expect(canForward(elsewhere)).toBe(false)
    expect(elsewhere.places).toEqual(['/a', '/a/b', '/tmp'])
  })

  it('is not moved by going where it already is', () => {
    const trail = push(began('/a'), '/a/b')

    expect(push(trail, '/a/b')).toBe(trail)
  })
})
