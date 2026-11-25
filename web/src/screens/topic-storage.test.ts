import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { createClient } from '../api/client.ts'
import type { SandboxStorageObservation, SandboxWorkingSeed } from '../api/protocol.ts'
import { chooseFormats } from '../ui/format.ts'
import { recoveryFor, stepsFor } from './operation-progress.tsx'
import { capacitiesValid, capacityFloor, capacityProblem, GIB, MIB } from './storage-controls.tsx'
import { storageBytes, TopicStorage, type TopicStorageState } from './topic-storage.tsx'

// The separators these values are written with, whatever the runner's locale.
beforeEach(() => {
  chooseFormats({ date: 'system', time: 'system', number: 'comma-dot' })
})
afterEach(() => {
  chooseFormats({ date: 'system', time: 'system', number: 'system' })
})

describe('managed storage presentation', () => {
  it('distinguishes an unavailable measurement from a measured empty disk', () => {
    expect(storageBytes(undefined)).toBe('Unknown')
    expect(storageBytes(0)).toBe('0 B')
    expect(storageBytes(1024 ** 3)).toBe('1 GiB')
    expect(storageBytes(1.5 * 1024 ** 3)).toBe('1.5 GiB')
  })

  it('does not offer destructive root recovery for failed storage operations', () => {
    for (const kind of ['suspend', 'activate', 'force-stop', 'delete-docker-data'] as const) {
      expect(recoveryFor({ status: 'failed', kind })).toBeUndefined()
      expect(recoveryFor({ status: 'archived', kind })).toBeUndefined()
      expect(stepsFor(kind)).not.toContain('creating the VM')
    }
  })
})

describe('working-disk seed reason', () => {
  const observation = (workingSeed?: SandboxWorkingSeed): SandboxStorageObservation => ({
    at: '2026-11-04T09:42:00Z',
    root: { identity: 'root-1' },
    working: { identity: 'working-1' },
    volumes: { identity: 'volumes-1' },
    ...(workingSeed ? { workingSeed } : {}),
  })
  const render = (observed?: SandboxStorageObservation) => {
    const storage: TopicStorageState = {
      api: createClient('https://hub.example'),
      topicId: 'topic',
      report: undefined,
      readError: '',
      failure: '',
      busy: false,
      unavailable: true,
      pending: false,
      operation: undefined,
      observation: observed,
      stale: false,
      nodeAway: false,
      action: undefined,
      ask: () => {},
      close: () => {},
      change: async () => {},
    }
    return renderToStaticMarkup(createElement(TopicStorage, { storage }))
  }
  it.each([
    'golden disk unavailable',
    'golden disk size 939524096 bytes exceeds working capacity 536870912 bytes',
    'clone golden disk golden-1: no space left on device',
  ])('shows the applicable reason: %s', (reason) => {
    const markup = render(observation({ reason }))
    expect(markup).toContain('Working seed')
    expect(markup).toContain(reason)
  })
  it('omits seed status after replacement, a successful clone, or before observation', () => {
    for (const observed of [
      undefined,
      observation(),
      observation({ goldenId: 'golden-2' }),
      observation({ reason: '' }),
    ]) {
      expect(render(observed)).not.toContain('Working seed')
    }
  })
})

describe('grow capacities', () => {
  const desired = { rootBytes: 8 * GIB, workingBytes: 32 * GIB, volumeBytes: 8 * GIB }

  it('floors each disk at the larger of what is saved and what is applied', () => {
    expect(capacityFloor(desired, undefined)).toEqual(desired)
    expect(capacityFloor(desired, { ...desired, workingBytes: 48 * GIB })).toEqual({
      ...desired,
      workingBytes: 48 * GIB,
    })
    expect(capacityFloor(desired, { ...desired, workingBytes: 16 * GIB })).toEqual(desired)
  })

  it('rounds a floor saved in MiB up to the next whole GiB', () => {
    expect(capacityFloor({ ...desired, rootBytes: 8 * GIB + 10 * MIB }, undefined).rootBytes).toBe(
      9 * GIB,
    )
  })

  it('says why a capacity is refused', () => {
    expect(capacityProblem(16 * GIB, 32 * GIB)).toBe('Shrinking is refused below 32 GiB')
    expect(capacityProblem(0, undefined)).toBe('Whole GiB only')
    expect(capacityProblem(0, undefined, true)).toBe('')
    expect(capacityProblem(8 * GIB + MIB, undefined)).toBe('Whole GiB only')
  })

  it('accepts whole GiB at or above the floor and nothing else', () => {
    expect(capacitiesValid(desired, desired)).toBe(true)
    expect(capacitiesValid({ ...desired, workingBytes: 48 * GIB }, desired)).toBe(true)
    expect(capacitiesValid({ ...desired, workingBytes: 16 * GIB }, desired)).toBe(false)
    expect(capacitiesValid({ ...desired, workingBytes: 32 * GIB + MIB }, desired)).toBe(false)
    expect(capacitiesValid({ ...desired, rootBytes: Number.NaN }, undefined)).toBe(false)
  })
})
