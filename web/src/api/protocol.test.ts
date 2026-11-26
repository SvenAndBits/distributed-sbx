import { readdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { describe, expect, it } from 'vitest'
import {
  isBrowserReport,
  isCleanupAck,
  isCleanupCommand,
  isDockerCacheReport,
  isEffectiveSandboxConfig,
  isEnrollRequest,
  isErrorResponse,
  isExitFrame,
  isFileDetails,
  isFileList,
  isGoldenCheck,
  isGuestSSHDAccess,
  isGuestSSHDEnsureCommand,
  isHealth,
  isInventory,
  isLifecycleCommand,
  isLifecycleCommandAccepted,
  isLifecycleIdleStopReport,
  isLifecycleInventory,
  isLifecycleProgressReport,
  isLifecycleQuery,
  isLifecycleReconcileReport,
  isNodeFileDetails,
  isNotice,
  isOperationOutputEvent,
  isOperationPhases,
  isProjectMoveCommand,
  isProjectMoveResult,
  isRelayProbeResult,
  isRelayTarget,
  isRepositorySource,
  isResizeFrame,
  isSandboxFile,
  isSandboxStorageObservation,
  isSnapshotFrame,
  isSSHEndpoint,
  isStaleFile,
  isTerminal,
  isTerminalCreationResult,
  isTerminalOpenCommand,
  isTerminalTrouble,
  isTopic,
  isTopicCreateAccepted,
  isTopicDenials,
  isTopicLifecycle,
  isTopicNetworkApplied,
  isTopicProvenance,
  isTopicResetCommand,
  isTopicStats,
} from './protocol.ts'

describe('file details', () => {
  it('validates nested image, media and archive fields', () => {
    expect(
      isFileDetails({
        kind: 'image',
        status: 'ready',
        image: { width: 3, height: 2, exif: { iso: '200' } },
      }),
    ).toBe(false)
    expect(
      isFileDetails({
        kind: 'audio',
        status: 'ready',
        media: { streams: [{ kind: 'audio', codec: 'flac', channels: '2' }] },
      }),
    ).toBe(false)
    expect(
      isFileDetails({
        kind: 'archive',
        status: 'ready',
        archive: {
          totalSize: 0,
          entries: [{ name: 'empty', size: 0, compressedSize: '0', directory: false }],
        },
      }),
    ).toBe(false)
    expect(isFileDetails({ kind: 'image', status: 'over_cap', capBytes: '32' })).toBe(false)
    expect(isFileDetails({ kind: 'spreadsheet', status: 'ready' })).toBe(false)
    expect(isFileDetails({ kind: 'document', status: 'ready', document: { version: 1.7 } })).toBe(
      false,
    )
  })
})

describe('working disk seed', () => {
  const observation = {
    at: '2026-11-04T00:00:00Z',
    root: { identity: 'root' },
    working: { identity: 'working' },
    volumes: { identity: 'volumes' },
  }
  it('accepts seeded and empty disk outcomes and absent historical metadata', () => {
    expect(isSandboxStorageObservation(observation)).toBe(true)
    expect(
      isSandboxStorageObservation({ ...observation, workingSeed: { goldenId: 'golden-id' } }),
    ).toBe(true)
    expect(
      isSandboxStorageObservation({
        ...observation,
        workingSeed: { reason: 'golden disk unavailable' },
      }),
    ).toBe(true)
    expect(isSandboxStorageObservation({ ...observation, workingSeed: { goldenId: 42 } })).toBe(
      false,
    )
    expect(isSandboxStorageObservation({ ...observation, workingSeed: { reason: false } })).toBe(
      false,
    )
  })
})

/**
 * These golden files are written by the Go test suite (protocol/golden_test.go).
 * Reading the real artefact rather than a hand-written fixture is the point: it
 * is what proves the two hand-maintained views of the protocol actually agree.
 */
const goldenDir = join(import.meta.dirname, '..', '..', '..', 'testdata', 'protocol')

const readGolden = (name: string): unknown =>
  JSON.parse(readFileSync(join(goldenDir, `${name}.json`), 'utf8'))

it('validates companion path and base64 bytes inside the effective sandbox stamp', () => {
  const stamp = readGolden('effective-sandbox-config')
  if (!isEffectiveSandboxConfig(stamp))
    throw new Error('Effective sandbox config golden is invalid')
  const { dockerfile: _companion, ...withoutCompanion } = stamp
  expect(isEffectiveSandboxConfig(withoutCompanion)).toBe(true)
  expect(
    isEffectiveSandboxConfig({
      ...stamp,
      dockerfile: { path: 'containers/dev.Dockerfile', bytes: 'RlJPTSBzY3JhdGNoCg==' },
    }),
  ).toBe(true)
  for (const dockerfile of [
    { path: 'Dockerfile' },
    { path: 'Dockerfile', bytes: [] },
    { path: 3, bytes: '' },
    { path: 'Dockerfile', bytes: '', enabled: true },
  ]) {
    expect(isEffectiveSandboxConfig({ ...stamp, dockerfile })).toBe(false)
  }
})

const cases: ReadonlyArray<[string, (v: unknown) => boolean]> = [
  ['enroll-request', isEnrollRequest],
  ['topic', isTopic],
  ['golden-check', isGoldenCheck],
  ['docker-cache-report', isDockerCacheReport],
  ['terminal', isTerminal],
  ['terminal-trouble', isTerminalTrouble],
  ['error-response', isErrorResponse],
  ['stale-file', isStaleFile],
  ['file-list', isFileList],
  ['file-details-image', isFileDetails],
  ['file-details-audio', isFileDetails],
  ['file-details-video', isFileDetails],
  ['file-details-archive', isFileDetails],
  ['file-details-document', isFileDetails],
  ['file-details-over-cap', isFileDetails],
  ['file-details-other', isFileDetails],
  ['node-file-details', isNodeFileDetails],
  ['terminal-open-command', isTerminalOpenCommand],
  ['terminal-creation-result', isTerminalCreationResult],
  ['snapshot-frame', isSnapshotFrame],
  ['exit-frame', isExitFrame],
  ['resize-frame', isResizeFrame],
  ['notice', isNotice],
  ['topic-denials', isTopicDenials],
  ['topic-provenance', isTopicProvenance],
  ['effective-sandbox-config', isEffectiveSandboxConfig],
  ['sandbox-file', isSandboxFile],
  ['topic-network-applied', isTopicNetworkApplied],
  ['topic-reset-command', isTopicResetCommand],
  ['browser-report', isBrowserReport],
  ['inventory', isInventory],
  ['health', isHealth],
  ['topic-lifecycle', isTopicLifecycle],
  ['topic-lifecycle-failed', isTopicLifecycle],
  ['topic-create-accepted', isTopicCreateAccepted],
  ['lifecycle-command', isLifecycleCommand],
  ['lifecycle-command-accepted', isLifecycleCommandAccepted],
  ['lifecycle-progress-report', isLifecycleProgressReport],
  ['lifecycle-progress-succeeded', isLifecycleProgressReport],
  ['lifecycle-reconcile-report', isLifecycleReconcileReport],
  ['lifecycle-idle-stop-report', isLifecycleIdleStopReport],
  ['lifecycle-query', isLifecycleQuery],
  ['lifecycle-inventory', isLifecycleInventory],
  ['operation-output-event', isOperationOutputEvent],
  ['operation-output-replace', isOperationOutputEvent],
  ['operation-output-reset', isOperationOutputEvent],
  ['operation-output-end', isOperationOutputEvent],
  ['cleanup-command', isCleanupCommand],
  ['project-move-command', isProjectMoveCommand],
  ['repository-source', isRepositorySource],
  ['ssh-endpoint', isSSHEndpoint],
  ['project-move-result', isProjectMoveResult],
  ['cleanup-ack', isCleanupAck],
  ['operation-phases', isOperationPhases],
  ['topic-stats', isTopicStats],
  ['relay-target', isRelayTarget],
  ['relay-probe-result', isRelayProbeResult],
  ['guest-sshd-ensure-command', isGuestSSHDEnsureCommand],
  ['guest-sshd-access', isGuestSSHDAccess],
]

describe('protocol golden files', () => {
  /**
   * Every golden the Go suite writes is either read by one of the cases above
   * or named here as one this side has no mirror for. The case list is
   * hand-maintained, so a new type mirrored in Go and forgotten here would
   * otherwise sit unchecked in the directory — which is the drift these tests
   * exist to catch.
   *
   * The exceptions are the shapes that never reach a browser: enrollment responses and the
   * sandbox diagnostics answer are a node talking to hubd over the tunnel.
   * Adding a golden means adding a case or a line here, deliberately.
   */
  const notMirrored = ['enroll-response', 'sandbox-diagnostics']

  it('covers every golden file', () => {
    const written = readdirSync(goldenDir)
      .filter((file) => file.endsWith('.json'))
      .map((file) => file.replace(/\.json$/, ''))
      .filter((name) => !notMirrored.includes(name))
      .sort()
    const covered = [...new Set(cases.map(([name]) => name))].sort()

    expect(covered).toEqual(written)
  })

  it.each(cases)('%s matches the TypeScript mirror', (name, guard) => {
    expect(guard(readGolden(name))).toBe(true)
  })

  it.each(cases)('%s rejects an unknown field', (name, guard) => {
    const withExtra = { ...(readGolden(name) as Record<string, unknown>), unexpected: 1 }
    expect(guard(withExtra)).toBe(false)
  })

  it('rejects the retired topic reset harness field', () => {
    const command = readGolden('topic-reset-command') as Record<string, unknown>
    expect(isTopicResetCommand({ ...command, harness: 'claude-code' })).toBe(false)
  })

  it('rejects the retired enrollment harness fields', () => {
    const enrollment = readGolden('enroll-request') as Record<string, unknown>
    expect(isEnrollRequest({ ...enrollment, harnesses: [] })).toBe(false)
    expect(isEnrollRequest({ ...enrollment, harnessVersions: null })).toBe(false)
  })

  it('rejects a file status that is not one of the four', () => {
    const list = readGolden('file-list') as { entries: Record<string, unknown>[] }
    const entries = list.entries.map((one, i) => (i === 0 ? { ...one, status: 'staged' } : one))
    expect(isFileList({ ...list, entries })).toBe(false)
  })

  it.each(cases)('%s rejects a missing field', (name, guard) => {
    const golden = readGolden(name) as Record<string, unknown>
    // Scalar enum goldens have no fields; absence is an undefined value.
    if (typeof golden !== 'object' || golden === null) {
      expect(guard(undefined)).toBe(false)
      return
    }
    // The effective stamp's first sorted key is its optional companion; YAML is required.
    const first = name === 'effective-sandbox-config' ? 'yaml' : Object.keys(golden)[0]
    if (first === undefined) throw new Error(`golden ${name} has no fields`)

    const { [first]: _dropped, ...withMissing } = golden
    expect(guard(withMissing)).toBe(false)
  })
})
