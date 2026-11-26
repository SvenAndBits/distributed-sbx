import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'

import {
  isOperationPhases,
  isTopicLifecycle,
  type OperationKind,
  type OperationPhases,
  type TopicLifecycle,
} from '../api/protocol.ts'
import {
  coarseOf,
  lifecycleSubtitle,
  locationOf,
  operationShown,
  outputAssembler,
  PREP_STEPS,
  preparationOf,
  RECREATE_CONSEQUENCE,
  RESTART_CONSEQUENCE,
  RESTART_STEPS,
  recoveryFor,
  recreateConsequence,
  stepsFor,
} from './operation-progress.tsx'

/**
 * A lifecycle shaped by the guard the client itself uses, so a snapshot this
 * test folds is one the hub could have sent.
 */
function operating(kind: OperationKind, phase: string): TopicLifecycle {
  const lifecycle: TopicLifecycle = {
    topicId: 'tpc_1',
    state: 'preparing',
    generation: 1,
    revision: 5,
    profile: {},
    operation: { id: 'opn_1', kind, status: 'running', generation: 1, phase },
  }
  if (!isTopicLifecycle(lifecycle)) throw new Error('the snapshot is malformed')

  return lifecycle
}

/**
 * A lifecycle as the hub actually encodes it — the Go suite writes these
 * files, so the values the dialog branches on are the values the hub sends
 * rather than ones this test made up.
 */
function golden(name: string): TopicLifecycle {
  const parsed: unknown = JSON.parse(
    readFileSync(join(import.meta.dirname, '..', '..', '..', 'testdata', 'protocol', name), 'utf8'),
  )
  if (!isTopicLifecycle(parsed)) throw new Error(`${name} is not a TopicLifecycle`)

  return parsed
}

/**
 * The daemon's own step vocabulary, written by `protocol.CoarsePhases` through
 * `make golden`. Read here rather than retyped: this file's constants are the
 * screen's copy of it, and only reading the artefact proves they still agree.
 */
function phaseGolden(): OperationPhases {
  const path = join(import.meta.dirname, '..', '..', '..', 'testdata', 'protocol')
  const parsed: unknown = JSON.parse(readFileSync(join(path, 'operation-phases.json'), 'utf8'))
  if (!isOperationPhases(parsed)) throw new Error('the phase golden is malformed')

  return parsed
}

describe('the steps an operation walks', () => {
  it('walks the daemon’s own phases, in the daemon’s own words', () => {
    // The bind SBX-07.23 asks for. A rename on either side alone — the node's
    // constants or this screen's — lands here rather than in an operator's
    // dialog, where a step the node never reports leaves every operation drawn
    // at the step before it for its whole run.
    const golden = phaseGolden()
    expect([...PREP_STEPS]).toEqual(golden.prepare)
    expect([...RESTART_STEPS]).toEqual(golden.restart)
  })

  it('gives a restart its own three and a preparation four', () => {
    expect(stepsFor('restart')).toEqual(RESTART_STEPS)
    expect(stepsFor('recreate')).toEqual(PREP_STEPS)
    expect(stepsFor('prepare')).toEqual(PREP_STEPS)
    // No operation on the record yet: the screen still has to draw a list, and
    // a preparation's is the one a create is about to walk.
    expect(stepsFor(undefined)).toEqual(PREP_STEPS)
  })

  it('folds the image work onto the image step, and the boot’s check onto the boot', () => {
    // The node reports the pull and the build as fine phases; both are the
    // image being got ready, which is the step most of a first topic's wait is.
    expect(coarseOf('pulling ghcr.io/svenandbits/distributed-sandbox:2.1.0')).toBe(
      'preparing the image',
    )
    expect(coarseOf('building the image')).toBe('preparing the image')
    // A record read before the first phase report still shows step one.
    expect(coarseOf('')).toBe('preparing the image')
    // The image check runs inside the booted VM, so it is the boot's detail.
    expect(coarseOf('checking the image')).toBe('creating the VM')
    expect(coarseOf('configuring SSH access and signing')).toBe('cloning')
    expect(coarseOf('installing the harness')).toBe('running setup')
    expect(coarseOf('cloning')).toBe('cloning')
  })

  it('folds a restart’s fine phases onto its last step, not onto setup', () => {
    // The node's own words for the VM work (daemon/sandbox/vm/progress.go).
    for (const fine of ['stopping the VM', 'snapshotting the disk', 'booting from the snapshot']) {
      expect(coarseOf(fine, 'restart')).toBe('restarting the VM')
    }
    // The restart's own steps are already coarse and stay themselves.
    for (const step of RESTART_STEPS) expect(coarseOf(step, 'restart')).toBe(step)
    // A record read before the first phase report still shows step one.
    expect(coarseOf('', 'restart')).toBe('updating the checkout')
    // The same string under a preparation is not a restart step: the fold is
    // per kind, and a preparation has no VM step to land on.
    expect(coarseOf('stopping the VM', 'prepare')).toBe('running setup')
  })
})

describe('the dialog’s view of a durable lifecycle', () => {
  it('folds the fine durable phase into the steps and keeps it as detail', () => {
    expect(preparationOf(operating('prepare', 'setup 2/5: pnpm install'))).toMatchObject({
      status: 'preparing',
      phase: 'running setup',
      detail: 'setup 2/5: pnpm install',
      operationId: 'opn_1',
    })
    // A coarse phase is its own step, with nothing to repeat beneath it.
    expect(preparationOf(operating('prepare', 'cloning')).detail).toBe('')
  })

  it('reads the failure from the operation first and the reconciled evidence second', () => {
    const failed = preparationOf(golden('topic-lifecycle-failed.json'))
    expect(failed.status).toBe('failed')
    expect(failed.failure).toBe('git clone: repository not found')

    const ready = preparationOf(golden('topic-lifecycle.json'))
    expect(ready.status).toBe('ready')
    expect(ready.operationId).toBe('opn_01HZ')

    // The failed golden carries the phase the node's failure report wrote —
    // the operation keeps where the work died, and the dialog places the
    // failed step from it rather than resetting to step one.
    expect(failed.phase).toBe('cloning')
  })

  it('carries a restart’s kind, coarse step and fine phase', () => {
    expect(preparationOf(operating('restart', 'snapshotting the disk'))).toMatchObject({
      kind: 'restart',
      status: 'preparing',
      phase: 'restarting the VM',
      detail: 'snapshotting the disk',
      operationId: 'opn_1',
      revision: 5,
    })
    expect(preparationOf(operating('restart', 'updating the checkout')).detail).toBe('')
  })
})

describe('a failed operation on an environment that survived it', () => {
  it('reads as failed on the screen reporting the operation, whatever the state', () => {
    // SBX-18.9: a restart that dies before the stop keeps a ready topic, and
    // one that dies after the snapshot keeps a stopped one. The state is what
    // the toolbar reads; the screen reporting the operation has to say it
    // failed, or the cause has nowhere to appear.
    for (const state of ['ready', 'stopped'] as const) {
      const lifecycle: TopicLifecycle = {
        topicId: 'tpc_1',
        state,
        generation: 1,
        revision: 9,
        profile: {},
        operation: {
          id: 'opn_1',
          kind: 'restart',
          status: 'failed',
          generation: 1,
          phase: 'updating the checkout',
          failure: {
            category: 'infrastructure',
            code: 'preparation_failed',
            message: 'could not fetch the host clone',
            retryable: false,
            at: '2026-09-01T09:00:00Z',
            generation: 1,
          },
        },
      }
      if (!isTopicLifecycle(lifecycle)) throw new Error('the snapshot is malformed')
      expect(preparationOf(lifecycle)).toMatchObject({
        status: 'failed',
        failure: 'could not fetch the host clone',
      })
    }
  })

  it('leaves a settled operation reading as the state it left behind', () => {
    const lifecycle: TopicLifecycle = {
      topicId: 'tpc_1',
      state: 'stopped',
      generation: 1,
      revision: 9,
      profile: {},
      operation: { id: 'opn_1', kind: 'restart', status: 'succeeded', generation: 1 },
    }
    if (!isTopicLifecycle(lifecycle)) throw new Error('the snapshot is malformed')
    expect(preparationOf(lifecycle)).toMatchObject({ status: 'archived' })
  })
})

describe('an operation the hub has not settled', () => {
  const suspending = (status: 'accepted' | 'running'): TopicLifecycle => ({
    topicId: 'tpc_1',
    state: 'ready',
    generation: 1,
    revision: 4,
    profile: {},
    operation: { id: 'opn_1', kind: 'suspend', status, generation: 1 },
  })

  it('is a preparation whatever the state says', () => {
    // A reset moves the state to `preparing` and this agrees with it anyway.
    // A storage operation does not: a suspend runs against a `ready` topic,
    // and reading the state would draw its one step as already walked.
    expect(preparationOf(suspending('accepted'))).toMatchObject({
      status: 'preparing',
      phase: 'Suspend and reclaim',
    })
    expect(preparationOf(suspending('running')).status).toBe('preparing')
  })

  it('is what it settled into once the hub has settled it', () => {
    const done: TopicLifecycle = {
      ...suspending('running'),
      state: 'stopped',
      operation: { id: 'opn_1', kind: 'suspend', status: 'succeeded', generation: 1 },
    }
    expect(preparationOf(done).status).toBe('archived')
  })
})

describe('the one recovery the transition table allows', () => {
  it('tries a failed preparation or rebuild again, plainly', () => {
    // The VM a failed preparation leaves never became anybody's, and a
    // recreate had already thrown the old disk away: the hard reset that
    // recovers either destroys nothing the operator had.
    expect(recoveryFor({ status: 'failed', kind: 'prepare' })).toBe('try-again')
    expect(recoveryFor({ status: 'failed', kind: 'recreate' })).toBe('try-again')
    expect(recoveryFor({ status: 'failed', kind: undefined })).toBe('try-again')
  })

  it('asks before rebuilding after a failed restart, whose VM survived it', () => {
    expect(recoveryFor({ status: 'failed', kind: 'restart' })).toBe('recreate')
  })

  it('offers nothing about an environment that did not fail', () => {
    // A stopped topic included: the Start its menu and its dashboard carry
    // runs it again, and a second control for it here would be a second
    // place to keep it right.
    expect(recoveryFor({ status: 'archived', kind: undefined })).toBeUndefined()
    expect(recoveryFor({ status: 'preparing', kind: 'prepare' })).toBeUndefined()
    expect(recoveryFor({ status: 'ready', kind: 'prepare' })).toBeUndefined()
  })
})

describe('the line under the topic’s name', () => {
  it('says where the topic runs', () => {
    expect(locationOf({ repo: 'acme/widgets', nodeName: 'MS-A1' })).toBe(
      'Sandbox on MS-A1 · acme/widgets',
    )
    expect(locationOf({ repo: '', nodeName: 'MS-A1' })).toBe('Sandbox on MS-A1')
  })
})

describe('assembling the live output tail', () => {
  it('follows the stream’s discipline: lines append, replace upserts, reset redraws', () => {
    const tail = outputAssembler()
    expect(tail.apply({ operationId: 'opn_1', seq: 1, kind: 'line', line: 'one' })).toBe('one')
    expect(tail.apply({ operationId: 'opn_1', seq: 2, kind: 'replace', line: '10%' })).toBe(
      'one\n10%',
    )
    expect(tail.apply({ operationId: 'opn_1', seq: 3, kind: 'replace', line: '90%' })).toBe(
      'one\n90%',
    )
    // The newline commits the redraw as a line, not a second row.
    expect(tail.apply({ operationId: 'opn_1', seq: 4, kind: 'line', line: '90%' })).toBe('one\n90%')
    expect(tail.apply({ operationId: 'opn_1', kind: 'reset', earliest: 4, highWater: 4 })).toBe('')
    expect(tail.apply({ operationId: 'opn_1', seq: 4, kind: 'line', line: 'after' })).toBe('after')
  })

  it('keeps the newest lines when the tail outgrows its cap', () => {
    const tail = outputAssembler(10)
    tail.apply({ operationId: 'opn_1', seq: 1, kind: 'line', line: 'aaaaaaaa' })
    expect(tail.apply({ operationId: 'opn_1', seq: 2, kind: 'line', line: 'bbbb' })).toBe('bbbb')
  })
})

describe('what a rebuild that moves the image version says it is doing', () => {
  const record = { state: 'ready' as const, revision: 7 }

  it('names the move in the line under the title and in the sentence', () => {
    const move = { from: '2.1.0', to: '2.0.0' }
    expect(lifecycleSubtitle('distributed', record, move)).toBe(
      'distributed · ready · revision 7 · image 2.1.0 → 2.0.0',
    )
    expect(recreateConsequence(move)).toContain('rebuilt from image 2.0.0, clone, and setup')
  })

  it('says nothing about an image when the rebuild moves none', () => {
    expect(lifecycleSubtitle('distributed', record)).toBe('distributed · ready · revision 7')
    expect(recreateConsequence()).toContain('rebuilt from image, clone, and setup')
    expect(recreateConsequence()).not.toContain('image 2')
  })

  it('is the topic’s name alone until the record has been read', () => {
    expect(lifecycleSubtitle('distributed', undefined, { from: '2.1.0', to: '2.0.0' })).toBe(
      'distributed',
    )
  })
})

describe('what the screen is about', () => {
  const at = (
    state: TopicLifecycle['state'],
    status?: 'accepted' | 'running' | 'succeeded' | 'failed',
  ) => ({
    state,
    ...(status === undefined
      ? {}
      : { operation: { id: 'opn_1', kind: 'prepare' as const, status, generation: 1 } }),
  })

  it('is the operation while the hub has one moving', () => {
    expect(operationShown(at('preparing', 'accepted'))).toBe('running')
    expect(operationShown(at('preparing', 'running'))).toBe('running')
    // Whatever the environment was before it: a restart out of ready is still
    // the restart, because what is being done is the newer fact.
    expect(operationShown(at('ready', 'running'))).toBe('running')
    expect(operationShown(at('stopped', 'accepted'))).toBe('running')
  })

  it('is the failure when the environment is the thing that failed', () => {
    expect(operationShown(at('failed', 'failed'))).toBe('failed')
    expect(operationShown(at('failed'))).toBe('failed')
  })

  it('is neither for a usable environment, whatever its last operation did', () => {
    // SBX-18.9: a restart that died before the stop leaves a ready topic. Its
    // status card carries the cause; the topic is not a preparation screen.
    expect(operationShown(at('ready', 'failed'))).toBeUndefined()
    expect(operationShown(at('stopped', 'failed'))).toBeUndefined()
    expect(operationShown(at('ready', 'succeeded'))).toBeUndefined()
    expect(operationShown(at('ready'))).toBeUndefined()
    // An ad-hoc topic has no record at all, and absence is not a state.
    expect(operationShown(undefined)).toBeUndefined()
  })
})

describe('restart and recreate consequences', () => {
  it('name terminals and the guest disk, not agents or conversations of removed features', () => {
    expect(RESTART_CONSEQUENCE).toContain('Terminals, their processes and screens end.')
    expect(RESTART_CONSEQUENCE).not.toMatch(/agents|conversations/i)
    expect(RECREATE_CONSEQUENCE).toContain('Claude Code and OpenCode on the guest disk')
    expect(RECREATE_CONSEQUENCE).not.toMatch(/agents|guest-only/i)
  })
})
