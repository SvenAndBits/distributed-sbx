import { describe, expect, it } from 'vitest'

import { normalise } from './hub-url.ts'

/**
 * What the operator types is the one piece of configuration this app has, and
 * the only one it can check before anything depends on it.
 */

describe('a hub address', () => {
  it('is taken as given when it is already one', () => {
    expect(normalise('https://hub.example')).toBe('https://hub.example')
  })

  it('keeps the port, because a hub on a laptop always has one', () => {
    expect(normalise('http://localhost:8080')).toBe('http://localhost:8080')
  })

  // Copying an address out of a browser is how most of these will arrive, and
  // browsers hide the scheme.
  it('assumes https when no scheme was typed', () => {
    expect(normalise('hub.example')).toBe('https://hub.example')
  })

  it('keeps the path a proxy mounts the hub under', () => {
    expect(normalise('https://example.com/hub')).toBe('https://example.com/hub')
  })

  // Every path the client builds starts with one, so a second would be in
  // every URL the app ever asks for.
  it('drops a trailing slash', () => {
    expect(normalise('https://example.com/hub/')).toBe('https://example.com/hub')
    expect(normalise('https://hub.example/')).toBe('https://hub.example')
  })

  it('drops a query and a fragment, which were copied by accident', () => {
    expect(normalise('https://hub.example/?tab=nodes#top')).toBe('https://hub.example')
  })

  it('is refused when it is empty', () => {
    expect(() => normalise('   ')).toThrow('Enter a hub address')
  })

  it('is refused when it is not http', () => {
    expect(() => normalise('ws://hub.example')).toThrow('HTTP or HTTPS')
  })

  it('is refused when it names no host', () => {
    expect(() => normalise('https://')).toThrow('not an address')
  })
})
