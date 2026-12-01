/**
 * The part of the node protocol a browser sees.
 *
 * This is the TypeScript mirror of protocol/protocol.go. The two are maintained
 * by hand and must change in the same commit; protocol.test.ts validates these
 * guards against golden JSON emitted by the Go test suite, so a divergence fails
 * the build rather than surfacing at runtime.
 *
 * Enrollment is mirrored for contract checks only. Its API token stays on the
 * node-to-hubd socket and must never enter an operator API response.
 */

/** Every coding agent a sandbox image may provide. */
export const HARNESSES = ['claude-code', 'opencode'] as const
export type Harness = (typeof HARNESSES)[number]

/** One piece of work: a project checkout or an ad-hoc sandbox. */
export interface Topic {
  id: string
  name: string
  /**
   * The GitHub repository this topic is about, as `owner/name`, or empty for
   * an ad-hoc one. It is kept by the hub with the name, because both are
   * answers only a person cares about — and it is not a path: where a
   * repository lives is the node's answer to a name.
   */
  repo: string
  /**
   * Where this topic's work starts on its node: a checkout under the node's
   * project directory, or its home for a topic about no project.
   *
   * A starting point and nothing more: nothing reconciles it with where the
   * topic's terminals work, and a topic whose work has moved to another
   * checkout has not gone wrong.
   */
  dir: string
  createdAt: string
}

/**
 * The whole of what a node knows about one topic's blocked egress: which
 * destinations the sandbox's firewall denied, and how hard. The node sums the
 * runtime's deny events per destination and reports the running total, so this
 * replaces the last picture rather than adding to it.
 */
export interface TopicDenials {
  topicId: string
  hosts: DeniedHost[]
  /** Present when the runtime could not identify every denied destination. */
  saturation?: DenialSaturation
}

/**
 * One thing a node wants the operator told about that failed no operation of
 * its own. Scoped to the topic when the node knows one, else to the node
 * itself when the topic id is absent. The same key from the same scope
 * replaces the last report; `cleared` closes it.
 */
export interface Notice {
  source: string
  key: string
  topicId?: string
  title: string
  detail?: string
  at: string
  cleared?: boolean
}

/** Denied packets the runtime's bounded destination limiter could not name. */
export interface DenialSaturation {
  count: number
  lastSeen: string
}

/** The selected hub recipe and its build-context destination. */
export interface SandboxDockerfile {
  path: string
  /** Go []byte, base64 encoded. */
  bytes: string
}

/** Hub-composed canonical config stamped on sandbox commands. Go []byte is base64 in JSON. */
export interface EffectiveSandboxConfig {
  yaml: string
  runtimeConfigHash: string
  fileHash: string
  hubGeneration: number
  hubAllow: string[]
  dockerfile?: SandboxDockerfile
}

/** Raw node checkout file and HEAD; the hub interprets and hashes the bytes. */
export interface SandboxFile {
  present: boolean
  bytes: string
  headCommit: string
  locallyModified: boolean
}

/** The hub-stamped configuration the node applied at sandbox preparation. */
export interface TopicProvenance {
  topicId: string
  runtimeConfigHash: string
  hostCommit: string
}

/** The hub allow set applied by a successful Sandbox preparation. */
export interface TopicNetworkApplied {
  topicId: string
  environmentGeneration: number
  generation: number
  appliedAt: string
  allow: string[]
  fleetAllow: string[] | null
}

/**
 * The hub's instruction to rebuild a sandboxed topic's VM. The node answers it
 * accepted or refused at once; completion is observed through the topic's
 * preparation, the same phased state machine a first creation runs. "hard"
 * destroys the VM and its disk, then prepares afresh from image, clone and
 * setup; "soft" snapshot-replaces the VM with the project's current
 * configuration, the disk and its conversations intact.
 */
export interface TopicResetCommand {
  project: ProjectDescriptor
  source?: RepositorySource
  relay?: RelayAuthority
  relayTls?: RelayGuestTLS
  topicId: string
  /** The lifecycle generation this reset prepares. */
  generation: number
  /** The reset the operator asked for: "hard" or "soft". */
  mode: string
  /** The topic's host checkout directory, from the hub's topic row. */
  dir: string
  effectiveSandboxConfig?: EffectiveSandboxConfig
  /** Exact old-generation resources a hard reset removes first; every category empty for soft. */
  cleanup: TopicResources
  /**
   * The combined default image version the rebuilt VM boots, from the hub's
   * topic row. A soft reset carries none: it boots the snapshot of the disk it
   * kept, from the image that disk was built from.
   */
  imageTag?: string
  /** The topic's MCP setting; the rebuilt guest registers the hub MCP server when true. */
  mcp: boolean
  /** The topic's Claude Desktop switch; the rebuilt VM opens the catalog's claude-desktop hosts when true. */
  claudeDesktop: boolean
}

/**
 * One destination a topic's sandbox was blocked from reaching, with the total
 * number of packets denied toward it and when the last was seen.
 */
export interface DeniedHost {
  /** The traffic direction the policy denied, such as egress. */
  direction: string
  /** The network protocol the runtime observed, such as tcp. */
  protocol: string
  /** How the runtime identified the peer, such as address or domain. */
  peerKind: string
  /** The destination as the firewall saw it: a hostname, or an IP literal. */
  peer: string
  /** The destination port, as a string; empty for a portless (ICMP) denial. */
  port: string
  /** The DNS name associated with an address, when the runtime proved one. */
  hostname: string
  /** Total denied packets toward this destination, summed — not a line count. */
  count: number
  /** When the node last observed a denial toward this destination. */
  lastSeen: string
}

/** A guest's request to open one URL, identified across retries. */
export interface BrowserRequest {
  id: string
  url: string
}

/** A node's report of one browser request, attributed to the topic whose Vault bearer sent it. */
export interface BrowserReport {
  topicId: string
  request: BrowserRequest
}

/**
 * An operator's login shell inside a topic's sandbox.
 *
 * It lives exactly as long as its PTY: closing its tab ends
 * it, and so do Stop, Restart, Destroy & recreate, deleting its topic and
 * stopping the node.
 */
export interface Terminal {
  id: string
  /** The topic whose sandbox the shell runs in. */
  topicId: string
  /**
   * What the program inside it last called itself, through OSC 0 or OSC 2 —
   * the sequence that names a tab in any other terminal.
   *
   * Reported, never invented. Empty until the shell says: a bare `sh` sets no
   * title at all, and the tab shows the shell's own name until something does.
   */
  title: string
  createdAt: string
}

/** One shell candidate, tried in order. Once executable, its args are exact. */
export interface ShellCommand {
  executable: string
  args: string[]
}

/**
 * One entry of the hub's terminal shell list. A predefined kind is a bare
 * program name resolved on the PATH of whoever opens the terminal and run
 * with -l; `custom` carries its own paths, tried in order, and one argument
 * list.
 */
export type ShellKind = 'bash' | 'zsh' | 'fish' | 'nu' | 'sh' | 'custom'

export interface ShellEntry {
  kind: ShellKind
  enabled: boolean
  paths?: string[]
  args?: string[]
}

/** The ordered list; the first enabled entry that resolves runs. sh is last and always on. */
export interface ShellList {
  entries: ShellEntry[]
}

/** The Hub's complete command to open an ephemeral terminal. */
export interface TerminalOpenCommand {
  topicId: string
  shells: ShellList
  /** The hub-owned guest environment: the relay addresses. */
  guestEnv?: Record<string, string>
}

export interface TerminalCreationResult {
  id: string
  topicId: string
  createdAt: string
  launch: {
    shell: ShellCommand
    path: string
  }
}

/**
 * One process running under a terminal's shell.
 *
 * Reported only when the answer to a question is a list of them — what closing
 * a terminal would kill, or what outlived the attempt. Nothing polls it:
 * reading it costs the node a walk of its whole process table.
 */
export interface TerminalProcess {
  pid: number
  /**
   * What it descends from. Every process in a tree but the root names another
   * process in the same list, which is what lets the app draw it as a tree.
   */
  ppid: number
  /**
   * The command line, cut by the node. `node` names nothing an operator can act
   * on; `node .../vite --host` names the dev server they meant to leave running.
   */
  command: string
}

/** Why closing a terminal did not simply happen. */
export const TERMINAL_TROUBLE_KINDS = ['busy', 'unsignalled', 'survivors'] as const
export type TerminalTroubleKind = (typeof TERMINAL_TROUBLE_KINDS)[number]

/**
 * The body of a close that stopped short.
 *
 * `busy` arrives as a 409 and is the guard: the shell has these processes under
 * it, and nothing was signalled. The other two are 500s and are not the same
 * failure — `unsignalled` means the node could not read its process table, so
 * nothing was killed and the tree is still running normally, while `survivors`
 * means the kill ran and these outlived it, no longer attached to anything on
 * that machine.
 */
export interface TerminalTrouble {
  /** What went wrong, in words. The field every failed request carries. */
  error: string
  kind: TerminalTroubleKind
  /** What would have been killed, or what survived. Empty for `unsignalled`. */
  processes: TerminalProcess[]
}

/**
 * What a node has on it, asked rather than remembered.
 *
 * Every answer here can change while the daemon runs, which is why it is a
 * question and not something the hub wrote down at enrollment.
 */
export interface Inventory {
  gitlabCheckout: CheckoutTool
  checkout: CheckoutTool
  /** The node's directory containing per-sandbox runtime logs; empty without sandbox support. */
  sandboxLogRoot: string
  /** The node's directory containing per-sandbox instrumentation samples; empty when it cannot sample. */
  sandboxDiagnosticsRoot: string
}

/** Diagnostic detail written by a sandbox runtime. Empty/off is represented explicitly. */
export type SandboxLogLevel = 'off' | 'error' | 'warn' | 'info' | 'debug' | 'trace'

/** The program a node fetches repositories with. */
export interface CheckoutTool {
  /** The argv the operator configured, joined for reading. Empty if it fetches nothing. */
  command: string
  /** Whether that program is on the PATH, and there is a directory to put a project in. */
  present: boolean
}

/**
 * Whether a node can do the job it exists for, as opposed to whether it
 * answers.
 */
export interface Health {
  /** Where it keeps checked-out repositories. Empty means nobody told it. */
  projectDir: string
  /** Whether a file could actually be created there, just now. */
  writable: boolean
  /** What went wrong when it could not, in a sentence for whoever has to fix it. */
  trouble: string
  /** What is left on that filesystem, or zero when there was nothing to ask about. */
  freeBytes: number
  startedAt: string
  /** Whether this node could sandbox a topic, checked now like everything else here. */
  sandbox: SandboxCapability
  /** What its sandbox storage weighs, beside the free space above. */
  sandboxDisk: SandboxDisk
}

/**
 * A node's sandbox storage accounting, in integer bytes. Known false is a node
 * with no sandbox storage to report; trouble non-empty is a collection failure,
 * rendered as unknown rather than as zero usage.
 */
export interface SandboxDisk {
  known: boolean
  trouble: string
  snapshotBytes: number
  volumeBytes: number
}

/**
 * One node's answer to "could a topic be sandboxed here". Supported is about
 * the build and the platform; healthy is about the machine right now; reason
 * says why healthy is false, and is empty when it is true. There is no
 * reduced mode: an unhealthy node refuses Sandbox placement with the reason.
 */
export interface SandboxCapability {
  supported: boolean
  healthy: boolean
  reason: string
}

/**
 * Mirrors protocol.FileStatus: what git says about one entry of a listing.
 * Staged and unstaged are deliberately collapsed and a rename reads as a
 * change — the file browser observes git, it does not stage or commit.
 */
export const FILE_STATUSES = ['modified', 'added', 'untracked', 'conflicted'] as const
export type FileStatus = (typeof FILE_STATUSES)[number]

/** Mirrors protocol.FileEntry: one name in a directory, as GET /files lists it. */
export interface FileEntry {
  name: string
  /**
   * Whether descending into this entry would find a directory. For a symlink
   * it is answered about the target, so a linked directory can be expanded
   * like a real one; a broken link is not a directory.
   */
  dir: boolean
  /** The entry's own — a symlink's, not its target's. */
  size: number
  modTime: string
  symlink: boolean
  /**
   * Whether git ignores this entry, so the tree can grey it out. Always
   * false outside a git work tree, and false again when git cannot answer —
   * a listing never fails over its decoration.
   */
  ignored: boolean
  /**
   * What git says about this entry, absent when it is clean, when the entry
   * is outside a work tree, and again when git cannot answer — which is what
   * `omitempty` means on the Go side. A directory carries the strongest
   * status in its subtree, so a change buried deep shows on the folder that
   * holds it.
   */
  status?: FileStatus
}

/**
 * Mirrors protocol.FileList: one directory, sorted by name.
 *
 * `truncated` says the directory holds more entries than the listing cap, and
 * what is here is only the first of them — something the UI says on screen
 * rather than presenting a slice as everything there is.
 */
export interface FileList {
  entries: FileEntry[]
  truncated: boolean
}

/**
 * The body of every failed request. The status code says what kind of failure
 * it was; this says what actually went wrong, in words meant for the operator
 * reading them in the hub.
 */
export interface ErrorResponse {
  error: string
}

/**
 * The body of a 412 from the file routes: a save that named the version of the
 * file it meant to replace, and named one that is no longer there.
 *
 * It carries ErrorResponse's field as well as its own, so a client that only
 * knows how to read the sentence still reads it. `etag` is what the file
 * carries now — empty when nothing is there at all — quoted exactly as the
 * ETag header on a read spells it, so the two places a client can learn a
 * version from are one value it hands back verbatim.
 */
export interface StaleFile {
  error: string
  etag: string
}

/* ----------------------------------------------------------- attach frames -- */

/**
 * The attach WebSocket mixes two kinds of message, chosen by WebSocket opcode
 * rather than by an envelope field:
 *
 * - Binary messages are raw terminal bytes. Server to client they are PTY
 *   output; client to server they are keystrokes. Terminal traffic is the hot
 *   path, so it pays no encoding overhead at all.
 * - Text messages are JSON control frames, defined below. They are rare.
 */
const FRAME_TYPES = ['snapshot', 'exit', 'resize'] as const
type FrameType = (typeof FRAME_TYPES)[number]

/**
 * Sent by the server as the first frame after attach. Carries the authoritative
 * screen as an ANSI reconstruction, so a client never renders a blank terminal
 * while waiting for the program to redraw.
 */
export interface SnapshotFrame {
  type: FrameType
  data: string
  cols: number
  rows: number
}

/** Sent by the server when the terminal's process ends. */
export interface ExitFrame {
  type: FrameType
  code: number
}

/**
 * Sent first by the client. The server broadcasts every applied size in order
 * with terminal output, including after each opening snapshot. A server frame
 * carries an authoritative repaint after reflow because xterm crops rows when
 * resized. The last viewer to send one wins because there is one screen.
 */
export interface ResizeFrame {
  type: FrameType
  cols: number
  rows: number
  data: string
}

/* ---------------------------------------------------------------- guards -- */

type Shape = Record<string, (v: unknown) => boolean>

const isString = (v: unknown): v is string => typeof v === 'string'
const isInteger = (v: unknown): v is number => typeof v === 'number' && Number.isInteger(v)
const isBoolean = (v: unknown): v is boolean => typeof v === 'boolean'
// A number that need not be whole: a percentage, which is what the stats
// stream's cpu figures are and what nothing else on this wire carries.
const isNumber = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v)
const isStringArray = (v: unknown): v is string[] => Array.isArray(v) && v.every(isString)
const isStringRecord = (v: unknown): v is Record<string, string> =>
  typeof v === 'object' && v !== null && !Array.isArray(v) && Object.values(v).every(isString)
export const isEffectiveSandboxConfig = (v: unknown): v is EffectiveSandboxConfig =>
  matchesShape(v, effectiveSandboxConfigShape)
const isOneOf =
  <T extends readonly string[]>(allowed: T) =>
  (v: unknown): boolean =>
    isString(v) && (allowed as readonly string[]).includes(v)

/**
 * Checks that `value` has exactly the keys in `shape` — no more, no fewer — and
 * that each passes its predicate.
 *
 * Exactness matters: a field added on the Go side and forgotten here should
 * fail, not be silently ignored.
 */
/**
 * A field that may be absent altogether, which is what `omitempty` means on the
 * Go side of this contract.
 *
 * Marked rather than merely permissive: a predicate that accepted `undefined`
 * would still fail the key comparison below, and loosening that comparison for
 * every field would mean a renamed field no longer fails anything.
 */
const sometimes = new WeakSet<(v: unknown) => boolean>()

const optional = (predicate: (v: unknown) => boolean): ((v: unknown) => boolean) => {
  const maybe = (v: unknown): boolean => v === undefined || predicate(v)
  sometimes.add(maybe)

  return maybe
}

export const isSandboxDockerfile = (v: unknown): v is SandboxDockerfile =>
  matchesShape(v, { path: isString, bytes: isString })
const effectiveSandboxConfigShape: Shape = {
  yaml: isString,
  runtimeConfigHash: isString,
  fileHash: isString,
  hubGeneration: isInteger,
  hubAllow: isStringArray,
  dockerfile: optional(isSandboxDockerfile),
}

function matchesShape(value: unknown, shape: Shape): boolean {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) return false

  const actual = Object.keys(value)
  const known = Object.keys(shape)
  // Nothing unknown, and nothing required missing. A renamed field fails both
  // ways round, which is the point of checking the keys at all.
  if (actual.some((key) => !known.includes(key))) return false
  const required = Object.entries(shape).filter(([, predicate]) => !sometimes.has(predicate))
  if (required.some(([key]) => !actual.includes(key))) return false

  const record = value as Record<string, unknown>
  return Object.entries(shape).every(([key, predicate]) => predicate(record[key]))
}

const topicShape: Shape = {
  id: isString,
  name: isString,
  repo: isString,
  dir: isString,
  createdAt: isString,
}

const deniedHostShape: Shape = {
  direction: isString,
  protocol: isString,
  peerKind: isString,
  peer: isString,
  port: isString,
  hostname: isString,
  count: isInteger,
  lastSeen: isString,
}

const topicDenialsShape: Shape = {
  topicId: isString,
  hosts: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, deniedHostShape)),
  saturation: optional((v: unknown): boolean =>
    matchesShape(v, { count: isInteger, lastSeen: isString }),
  ),
}

const noticeShape: Shape = {
  source: isString,
  key: isString,
  topicId: optional(isString),
  title: isString,
  detail: optional(isString),
  at: isString,
  cleared: optional(isBoolean),
}

const topicProvenanceShape: Shape = {
  topicId: isString,
  runtimeConfigHash: isString,
  hostCommit: isString,
}

const topicNetworkAppliedShape: Shape = {
  topicId: isString,
  environmentGeneration: isInteger,
  generation: isInteger,
  appliedAt: isString,
  allow: isStringArray,
  fleetAllow: (v: unknown) => v === null || isStringArray(v),
}

const topicResetCommandShape: Shape = {
  project: (v) => matchesShape(v, projectDescriptorShape),
  source: optional((v) => matchesShape(v, repositorySourceShape)),
  topicId: isString,
  generation: isInteger,
  mode: isString,
  dir: isString,
  effectiveSandboxConfig: optional(isEffectiveSandboxConfig),
  cleanup: isTopicResources,
  imageTag: optional(isString),
  mcp: isBoolean,
  claudeDesktop: isBoolean,
}

const browserReportShape: Shape = {
  topicId: isString,
  request: (v: unknown): boolean => matchesShape(v, { id: isString, url: isString }),
}

const terminalShape: Shape = {
  id: isString,
  topicId: isString,
  title: isString,
  createdAt: isString,
}

const shellCommandShape: Shape = {
  executable: isString,
  args: isStringArray,
}

const shellKinds: readonly string[] = ['bash', 'zsh', 'fish', 'nu', 'sh', 'custom']

const shellEntryShape: Shape = {
  kind: (v: unknown): boolean => typeof v === 'string' && shellKinds.includes(v),
  enabled: (v: unknown): boolean => typeof v === 'boolean',
  paths: optional(isStringArray),
  args: optional(isStringArray),
}

const shellListShape: Shape = {
  entries: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, shellEntryShape)),
}

const terminalOpenCommandShape: Shape = {
  topicId: isString,
  shells: (v: unknown): boolean => matchesShape(v, shellListShape),
  guestEnv: optional(isStringRecord),
}

const terminalCreationResultShape: Shape = {
  id: isString,
  topicId: isString,
  createdAt: isString,
  launch: (v: unknown): boolean =>
    matchesShape(v, {
      shell: (shell: unknown): boolean => matchesShape(shell, shellCommandShape),
      path: isString,
    }),
}

const terminalProcessShape: Shape = {
  pid: isInteger,
  ppid: isInteger,
  command: isString,
}

const terminalTroubleShape: Shape = {
  error: isString,
  kind: isOneOf(TERMINAL_TROUBLE_KINDS),
  processes: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, terminalProcessShape)),
}

const fileEntryShape: Shape = {
  name: isString,
  dir: isBoolean,
  size: isInteger,
  modTime: isString,
  symlink: isBoolean,
  ignored: isBoolean,
  status: optional(isOneOf(FILE_STATUSES)),
}

const fileListShape: Shape = {
  entries: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, fileEntryShape)),
  truncated: isBoolean,
}

const errorResponseShape: Shape = {
  error: isString,
}

const staleFileShape: Shape = {
  error: isString,
  etag: isString,
}

const snapshotFrameShape: Shape = {
  type: isOneOf(FRAME_TYPES),
  data: isString,
  cols: isInteger,
  rows: isInteger,
}

const exitFrameShape: Shape = {
  type: isOneOf(FRAME_TYPES),
  code: isInteger,
}

const resizeFrameShape: Shape = {
  type: isOneOf(FRAME_TYPES),
  cols: isInteger,
  rows: isInteger,
  data: isString,
}

const checkoutToolShape: Shape = {
  command: isString,
  present: isBoolean,
}

/** Node-to-hubd handshake, not an operator API response. */
export interface EnrollRequest {
  instanceId: string
  name: string
  platform: string
  version: string
  projectDir: string
  home: string
  canCheckout: boolean
  token: string
}

export const isEnrollRequest = (v: unknown): v is EnrollRequest =>
  matchesShape(v, {
    instanceId: isString,
    name: isString,
    platform: isString,
    version: isString,
    projectDir: isString,
    home: isString,
    canCheckout: isBoolean,
    token: isString,
  })

const inventoryShape: Shape = {
  gitlabCheckout: (v) => matchesShape(v, checkoutToolShape),
  checkout: (v: unknown): boolean => matchesShape(v, checkoutToolShape),
  sandboxLogRoot: isString,
  sandboxDiagnosticsRoot: isString,
}

const sandboxCapabilityShape: Shape = {
  supported: isBoolean,
  healthy: isBoolean,
  reason: isString,
}

const sandboxDiskShape: Shape = {
  known: isBoolean,
  trouble: isString,
  snapshotBytes: isInteger,
  volumeBytes: isInteger,
}

const healthShape: Shape = {
  projectDir: isString,
  writable: isBoolean,
  trouble: isString,
  freeBytes: isInteger,
  startedAt: isString,
  sandbox: (v: unknown): boolean => matchesShape(v, sandboxCapabilityShape),
  sandboxDisk: (v: unknown): boolean => matchesShape(v, sandboxDiskShape),
}

export const isTopic = (v: unknown): v is Topic => matchesShape(v, topicShape)
export const isTerminal = (v: unknown): v is Terminal => matchesShape(v, terminalShape)
export const isTerminalOpenCommand = (v: unknown): v is TerminalOpenCommand =>
  matchesShape(v, terminalOpenCommandShape)
export const isTerminalCreationResult = (v: unknown): v is TerminalCreationResult =>
  matchesShape(v, terminalCreationResultShape)
export const isTerminalTrouble = (v: unknown): v is TerminalTrouble =>
  matchesShape(v, terminalTroubleShape)
export const isFileList = (v: unknown): v is FileList => matchesShape(v, fileListShape)

export type FileKind = 'other' | 'image' | 'audio' | 'video' | 'archive' | 'document'
export type FileDetailsStatus = 'ready' | 'over_cap'

/** Durations: seconds; bitrates: bits/s; sample rates: Hz; sizes: bytes. */
export interface NodeFileDetails {
  size: number
  details: FileDetails
}

export interface FileDetails {
  kind: FileKind
  status: FileDetailsStatus
  format?: string
  mimeType?: string
  capBytes?: number
  image?: FileImageDetails
  media?: FileMediaDetails
  archive?: FileArchiveDetails
  document?: FileDocumentDetails
}

/** The version from a document's header, such as `1.7` for a PDF. */
export interface FileDocumentDetails {
  version?: string
}

export interface FileImageDetails {
  width: number
  height: number
  colorModel?: string
  /** Bits per color sample, not per pixel. */
  bitDepth?: number
  exif?: FileEXIF
}

export interface FileEXIF {
  make?: string
  model?: string
  lensModel?: string
  software?: string
  dateTime?: string
  orientation?: number
  exposureTime?: number
  fNumber?: number
  iso?: number
  focalLength?: number
  latitude?: number
  longitude?: number
}

export interface FileMediaDetails {
  duration?: number
  bitRate?: number
  streams: FileMediaStream[]
}

export interface FileMediaStream {
  kind: FileKind
  codec: string
  duration?: number
  bitRate?: number
  sampleRate?: number
  channels?: number
  bitDepth?: number
  width?: number
  height?: number
  frameRate?: number
}

export interface FileArchiveDetails {
  entries: FileArchiveEntry[]
  totalSize: number
  compressedSize?: number
}

export interface FileArchiveEntry {
  name: string
  size: number
  compressedSize?: number
  modifiedAt?: string
  mode?: string
  directory: boolean
}

const fileEXIFShape: Shape = {
  make: optional(isString),
  model: optional(isString),
  lensModel: optional(isString),
  software: optional(isString),
  dateTime: optional(isString),
  orientation: optional(isInteger),
  exposureTime: optional(isNumber),
  fNumber: optional(isNumber),
  iso: optional(isInteger),
  focalLength: optional(isNumber),
  latitude: optional(isNumber),
  longitude: optional(isNumber),
}
const fileImageShape: Shape = {
  width: isInteger,
  height: isInteger,
  colorModel: optional(isString),
  bitDepth: optional(isInteger),
  exif: optional((v) => matchesShape(v, fileEXIFShape)),
}
const fileStreamShape: Shape = {
  kind: isOneOf(['audio', 'video']),
  codec: isString,
  duration: optional(isNumber),
  bitRate: optional(isInteger),
  sampleRate: optional(isInteger),
  channels: optional(isInteger),
  bitDepth: optional(isInteger),
  width: optional(isInteger),
  height: optional(isInteger),
  frameRate: optional(isNumber),
}
const fileMediaShape: Shape = {
  duration: optional(isNumber),
  bitRate: optional(isInteger),
  streams: (v) => Array.isArray(v) && v.every((s) => matchesShape(s, fileStreamShape)),
}
const fileArchiveEntryShape: Shape = {
  name: isString,
  size: isInteger,
  compressedSize: optional(isInteger),
  modifiedAt: optional(isString),
  mode: optional(isString),
  directory: isBoolean,
}
const fileArchiveShape: Shape = {
  entries: (v) => Array.isArray(v) && v.every((e) => matchesShape(e, fileArchiveEntryShape)),
  totalSize: isInteger,
  compressedSize: optional(isInteger),
}
export const isFileDetails = (v: unknown): v is FileDetails =>
  matchesShape(v, {
    kind: isOneOf(['other', 'image', 'audio', 'video', 'archive', 'document']),
    status: isOneOf(['ready', 'over_cap']),
    format: optional(isString),
    mimeType: optional(isString),
    capBytes: optional(isInteger),
    image: optional((i) => matchesShape(i, fileImageShape)),
    media: optional((m) => matchesShape(m, fileMediaShape)),
    archive: optional((a) => matchesShape(a, fileArchiveShape)),
    document: optional((d) => matchesShape(d, { version: optional(isString) })),
  })
export const isNodeFileDetails = (v: unknown): v is NodeFileDetails =>
  matchesShape(v, { size: isInteger, details: isFileDetails })
export const isErrorResponse = (v: unknown): v is ErrorResponse =>
  matchesShape(v, errorResponseShape)
export const isStaleFile = (v: unknown): v is StaleFile => matchesShape(v, staleFileShape)
export const isSnapshotFrame = (v: unknown): v is SnapshotFrame =>
  matchesShape(v, snapshotFrameShape)
export const isExitFrame = (v: unknown): v is ExitFrame => matchesShape(v, exitFrameShape)
export const isResizeFrame = (v: unknown): v is ResizeFrame => matchesShape(v, resizeFrameShape)
export const isInventory = (v: unknown): v is Inventory => matchesShape(v, inventoryShape)
export const isHealth = (v: unknown): v is Health => matchesShape(v, healthShape)
export const isDeniedHost = (v: unknown): v is DeniedHost => matchesShape(v, deniedHostShape)
export const isTopicDenials = (v: unknown): v is TopicDenials => matchesShape(v, topicDenialsShape)
export const isNotice = (v: unknown): v is Notice => matchesShape(v, noticeShape)
export const isTopicProvenance = (v: unknown): v is TopicProvenance =>
  matchesShape(v, topicProvenanceShape)
export const isSandboxFile = (v: unknown): v is SandboxFile =>
  matchesShape(v, {
    present: isBoolean,
    bytes: isString,
    headCommit: isString,
    locallyModified: isBoolean,
  })
export const isTopicNetworkApplied = (v: unknown): v is TopicNetworkApplied =>
  matchesShape(v, topicNetworkAppliedShape)
export const isTopicResetCommand = (v: unknown): v is TopicResetCommand =>
  matchesShape(v, topicResetCommandShape)
export const isBrowserReport = (v: unknown): v is BrowserReport =>
  matchesShape(v, browserReportShape)

/*
 * --- Topic lifecycle ---
 *
 * The durable-lifecycle wire contract (ARCHITECTURE.md, "Topic
 * lifecycle"). The Go structs in protocol/protocol.go are the other
 * hand-maintained view; the golden files prove the two agree.
 */

export interface SandboxStorageCapacities {
  rootBytes: number
  workingBytes: number
  volumeBytes: number
}

function isSandboxStorageCapacities(v: unknown): v is SandboxStorageCapacities {
  return matchesShape(v, { rootBytes: isInteger, workingBytes: isInteger, volumeBytes: isInteger })
}

export function isSandboxDockerSettings(v: unknown): v is SandboxDockerSettings {
  return matchesShape(v, { enabled: isBoolean, capacities: isSandboxStorageCapacities })
}

export function isSandboxStorageCommand(v: unknown): v is SandboxStorageCommand {
  return matchesShape(v, {
    settings: isSandboxDockerSettings,
    workingIdentity: isString,
    volumeIdentity: isString,
    volumeIncarnation: isInteger,
    volumeExpected: isBoolean,
    hostReserveBytes: isInteger,
  })
}

function isSandboxDiskObservation(v: unknown): v is SandboxDiskObservation {
  return matchesShape(v, {
    identity: isString,
    capacityBytes: optional(isInteger),
    guestUsedBytes: optional(isInteger),
    hostAllocatedBytes: optional(isInteger),
    reclaimableBytes: optional(isInteger),
    measuredAt: optional(isString),
    needsRecovery: optional(isBoolean),
    unavailable: optional(isString),
  })
}

export function isSandboxStorageObservation(v: unknown): v is SandboxStorageObservation {
  return matchesShape(v, {
    at: isString,
    root: isSandboxDiskObservation,
    working: isSandboxDiskObservation,
    volumes: isSandboxDiskObservation,
    workingSeed: optional((s) =>
      matchesShape(s, { goldenId: optional(isString), reason: optional(isString) }),
    ),
    uncleanShutdown: optional(isBoolean),
    nothingRunning: optional(isBoolean),
    docker: optional((d) =>
      matchesShape(d, {
        applied: isSandboxDockerSettings,
        health: isString,
        reason: optional(isString),
        at: isString,
      }),
    ),
  })
}

export interface SandboxDockerSettings {
  enabled: boolean
  capacities: SandboxStorageCapacities
}

export interface SandboxStorageCommand {
  settings: SandboxDockerSettings
  workingIdentity: string
  volumeIdentity: string
  volumeIncarnation: number
  volumeExpected: boolean
  hostReserveBytes: number
}

export interface SandboxDiskObservation {
  identity: string
  capacityBytes?: number
  guestUsedBytes?: number
  hostAllocatedBytes?: number
  reclaimableBytes?: number
  measuredAt?: string
  needsRecovery?: boolean
  unavailable?: string
}

export interface SandboxDockerObservation {
  applied: SandboxDockerSettings
  health: string
  /** The engine probe's own failure, at most 1 KiB, beside an unhealthy health. */
  reason?: string
  at: string
}

export interface SandboxStorageObservation {
  at: string
  root: SandboxDiskObservation
  working: SandboxDiskObservation
  volumes: SandboxDiskObservation
  workingSeed?: SandboxWorkingSeed
  docker?: SandboxDockerObservation
  uncleanShutdown?: boolean
  nothingRunning?: boolean
}

export interface SandboxWorkingSeed {
  goldenId?: string
  reason?: string
}

export interface SandboxStorageReport {
  topicId: string
  operationId: string
  generation: number
  daemon: string
  seq: number
  observation: SandboxStorageObservation
}

export interface TopicSandboxStorage {
  topicId: string
  revision: number
  desired: SandboxDockerSettings
  applied?: SandboxDockerSettings
  observation?: SandboxStorageObservation
  restartRequired: boolean
  stale: boolean
  workingIdentity: string
  volumeIdentity: string
  volumeIncarnation: number
  purgedAt?: string
  uncleanShutdownAt?: string
}

export interface NodeSandboxStorage {
  hostReserveBytes: number
}

export const LIFECYCLE_STATES = ['preparing', 'ready', 'stopped', 'failed'] as const
export type LifecycleState = (typeof LIFECYCLE_STATES)[number]

export const OPERATION_KINDS = [
  'prepare',
  'restart',
  'recreate',
  'suspend',
  'activate',
  'delete-docker-data',
  'force-stop',
  'rearm-relay',
] as const
export type OperationKind = (typeof OPERATION_KINDS)[number]

export const OPERATION_STATUSES = ['accepted', 'running', 'succeeded', 'failed'] as const
export type OperationStatus = (typeof OPERATION_STATUSES)[number]

/**
 * The four categories a terminal record stores. Transport keeps intent
 * pending and conflict refuses an intent, so neither travels here.
 */
export const FAILURE_CATEGORIES = [
  'validation',
  'placement',
  'configuration',
  'infrastructure',
] as const
export type FailureCategory = (typeof FAILURE_CATEGORIES)[number]

/**
 * Terminal evidence: why an operation or a reconciliation ended badly.
 * Structured facts to derive actions from — never UI prose, never output
 * bytes.
 */
export interface LifecycleFailure {
  category: FailureCategory
  code: string
  message: string
  phase?: string
  retryable: boolean
  at: string
  /** Pin the failure to the work it is about, across recreates. */
  generation: number
  reportSeq?: number
}

/**
 * The coarse step list an operation of each kind walks, in the order it walks
 * them. A recreate walks a prepare's: it builds the same environment from
 * nothing. Not a message anybody sends — the vocabulary the node reports its
 * phases in and the app draws its steps from, carried here so its golden fails
 * when one side renames a step alone.
 */
export interface OperationPhases {
  prepare: string[]
  restart: string[]
}

/**
 * The retained current-or-latest operation. There is no history route: a
 * terminal record is replaced when the next legal intent is accepted.
 */
export interface LifecycleOperation {
  id: string
  kind: OperationKind
  /** The state the operation left. Absent on the initial prepare. */
  origin?: LifecycleState
  status: OperationStatus
  generation: number
  phase?: string
  failure?: LifecycleFailure
  /**
   * What the operation is proceeding despite, for whoever has to fix the
   * project. Never a failure, and never a value a source held.
   */
  warnings?: string[]
}

/**
 * Which combined default image versions a topic may be pinned to: every plain
 * `X.Y.Z` tag of the private `ghcr.io/svenandbits/distributed-sandbox` repository at or
 * above the contract floor, newest first, and which of them `latest` currently
 * resolves to. The repository and the floor are hubd's (`protocol` in Go);
 * nothing here composes a reference.
 */
export interface SandboxImages {
  /** The version whose manifest digest equals the `latest` tag's. */
  current: string
  /** Every selectable version, sorted descending by semver. */
  versions: string[]
}

/**
 * What a sandboxed topic runs in. `harnesses` is what the project image
 * declares it installs; omitted means none. `image` carries the evaluated
 * reference; `dockerfile` is the build recipe path. Expressions never cross
 * the wire.
 */
export interface ExecutionProfile {
  image?: string
  dockerfile?: string
  harnesses?: Harness[]
}

/**
 * One topic's durable lifecycle as every client reads it — Overview summary
 * and detail route serve the same shape. Order snapshots by `revision` and
 * nothing else.
 */
export interface TopicLifecycle {
  topicId: string
  state: LifecycleState
  generation: number
  revision: number
  /** Resolved image digest of the last Sandbox preparation. */
  digest?: string
  /**
   * The exact combined-default-image version this topic is pinned to. Every
   * topic carries one from creation.
   * It is what boots when the project declares no image and no build, and the
   * pin a Destroy & recreate keeps.
   */
  imageTag?: string
  /**
   * The guest's own distributed-sbx base version, from
   * `/etc/distributed-sandbox/base-version`, read at the last preparation.
   * Absent when the boot ran no managed contract — the script that reads it —
   * or when no preparation has reported one. "Last preparation" is exact
   * rather than stale: the image cannot change without one, which is why a
   * reconnect report carries no base version even though it carries a digest.
   */
  baseVersion?: string
  profile: ExecutionProfile
  operation?: LifecycleOperation
  /** Operation-free evidence from reconciliation or autonomous reports. */
  failure?: LifecycleFailure
}

/**
 * The public 202 for a project-backed create: the durable topic and its
 * lifecycle at revision 1, initial prepare accepted. Node delivery is
 * detached and cannot delay or change this body.
 */
export interface TopicCreateAccepted {
  topic: Topic
  lifecycle: TopicLifecycle
}

/**
 * The hub's internal POST to a node: do this operation, with hub-assigned
 * identity. Idempotent on the node by topic and operation id.
 */
export interface RelayAuthority {
  authority: string
  scheme: string
}

export interface RelayLeaseDeclaration {
  key: string
  subdomain: string
  port: number
  address?: string
  env?: string[]
}

export interface RelayLeaseBoot {
  key: string
  subdomain: string
  port: number
  address?: string
}

/** Delivery-only credentials; only expiry becomes durable armed evidence. */
export interface RelayGuestTLS {
  ca: string
  certificate: string
  privateKey: string
  expiresAt: string
}

export interface RelayProxyStatus {
  observedAt?: string
  up: boolean
  port?: number
  error?: string
}

export interface SandboxHealthIssue {
  key: string
  source: string
  severity: string
  message: string
}

export interface SandboxHealth {
  status: string
  issues: SandboxHealthIssue[]
  revision: number
  relayRetryable: boolean
  relayWorking: boolean
}

export interface RepositorySource {
  sshCloneUrl: string
  httpsCloneUrl: string
}

export interface ProjectDescriptor {
  provider: 'github' | 'gitlab'
  instance: string
  namespace: string
  upstreamId: number | null
}

export interface SSHEndpoint {
  host: string
  user: string
  port: number
}

export interface LifecycleCommand {
  project: ProjectDescriptor
  /** Transient delivery material; never persisted in command pins or custody. */
  relayTls?: RelayGuestTLS
  revision: number
  sandboxStorage?: SandboxStorageCommand
  topicId: string
  operationId: string
  kind: OperationKind
  generation: number
  effectiveSandboxConfig?: EffectiveSandboxConfig
  profile: ExecutionProfile
  relay?: RelayAuthority
  relayLeases?: RelayLeaseBoot[]
  /** The owner/name identity the checkout must belong to. */
  repo: string
  /** The project checkout this operation prepares. */
  dir: string
  source?: RepositorySource
  /** Pins the project/profile the command was issued against. */
  profileHash: string
  /** Exact older-generation resources a recreate must remove first; every category empty otherwise. */
  cleanup: TopicResources
  /**
   * The combined default image version this topic is pinned to, from the hub's
   * topic row. The node composes the reference from it when the project
   * declares no image and no build; every command carries it, and an empty one is refused.
   */
  imageTag?: string
  /**
   * The topic's MCP setting, stamped on a sandboxed prepare, restart and
   * recreate. The node registers the hub MCP server in the guest-wide harness
   * configuration when true and removes it when false.
   */
  mcp: boolean
  /**
   * The topic's Claude Desktop switch, stamped on a sandboxed prepare, restart
   * and recreate. The node opens the catalog's claude-desktop hosts in the VM's
   * network policy when true, as ordinary egress with no credential.
   */
  claudeDesktop: boolean
}

/** The node's own 202: the command is durably held. */
export interface LifecycleCommandAccepted {
  topicId: string
  operationId: string
}

/**
 * The node pushing progress on the active operation: durable phase and status
 * facts, never output bytes. `seq` strictly increases per operation.
 */
export interface LifecycleProgressReport {
  relayProxy?: RelayProxyStatus
  relayLeafExpiresAt?: string
  sandboxStorage?: SandboxStorageObservation
  topicId: string
  operationId: string
  generation: number
  daemon: string
  seq: number
  status: OperationStatus
  phase?: string
  failure?: LifecycleFailure
  /** A failed restart's evidence of what provably survived. */
  retained?: LifecycleState
  /** The resolved image digest, on the report that resolved it. */
  digest?: string
  /**
   * The guest's own base version, from `/etc/distributed-sandbox/base-version`,
   * printed by the managed contract script this boot ran. Absent — a boot with
   * no managed storage runs no contract script — leaves the hub's record alone.
   */
  baseVersion?: string
  /** The declared execution profile, on the success report only. */
  profile?: ExecutionProfile
  /** Operation-bound proof that recreate cleanup completed. */
  cleanup?: CleanupAck
  /**
   * Durable operator-facing facts the operation is finishing despite. Not
   * failures: they never change a status. Each is one sentence, naming what
   * the node did not do, never a value a source held.
   */
  warnings?: string[]
}

/** What a reconnect inventory snapshot proved about a topic's environment. */
export const LIFECYCLE_EVIDENCE = ['ready', 'stopped', 'contradictory', 'none', 'legacy'] as const
export type LifecycleEvidence = (typeof LIFECYCLE_EVIDENCE)[number]

/**
 * The hub-requested inventory snapshot a node answers on reconnect. It may
 * complete an operation interrupted by daemon loss, establish state for a
 * topic with no record, or contradict established state — never create work.
 */
export interface LifecycleReconcileReport {
  relayProxy?: RelayProxyStatus
  relayLeafExpiresAt?: string
  sandboxStorage?: SandboxStorageObservation
  topicId: string
  daemon: string
  seq: number
  /** The node's persisted acceptance or last-applied operation id, when either exists. */
  operationId?: string
  outcome?: OperationStatus
  failure?: LifecycleFailure
  retained?: LifecycleState
  digest?: string
  cleanup?: CleanupAck
  evidence: LifecycleEvidence
  generation: number
}

/**
 * The hub's reconnect question: the project-backed topics it holds on a node,
 * each with what the node needs in hand to look.
 */
export interface LifecycleQuery {
  topics: LifecycleTopicQuery[]
}

export interface LifecycleTopicQuery {
  project: ProjectDescriptor
  source?: RepositorySource
  inspectRelayProxy?: boolean
  topicId: string
  generation: number
  effectiveSandboxConfig?: EffectiveSandboxConfig
  expectedBootOperationId?: string
  repo?: string
  dir?: string
}

/**
 * The node's answer: one snapshot per topic it can say something about. A
 * topic in flight under this very daemon is deliberately absent — progress
 * reports own it.
 */
export interface LifecycleInventory {
  reports: LifecycleReconcileReport[]
}

/**
 * Autonomous evidence that the idle sweep stopped a topic's VM: moves only a
 * Sandbox ready to stopped, ordered by the daemon's own state sequence and
 * bound to the terminal operation whose ready environment was observed.
 */
export interface LifecycleIdleStopReport {
  topicId: string
  daemon: string
  seq: number
  generation: number
  observedOperationId: string
}

/**
 * One SSE event on the operation-output stream. "line" carries one committed
 * logical line (replacing the transient line a preceding replace left, when
 * there is one); "replace" upserts the one transient current line — a
 * carriage-return redraw; "reset" says the retained tail no longer reaches
 * the client's Last-Event-ID, carries the view's bearings, and is followed
 * by the complete retained view; "end" says the operation has ended and the
 * stream is complete, so a client tells that from a dropped connection. seq
 * is per operation and absent on the two control events.
 */
export const OUTPUT_EVENT_KINDS = ['line', 'replace', 'reset', 'end'] as const
export type OutputEventKind = (typeof OUTPUT_EVENT_KINDS)[number]

export interface OperationOutputEvent {
  operationId: string
  seq?: number
  kind: OutputEventKind
  line?: string
  truncated?: boolean
  earliest?: number
  highWater?: number
}

/**
 * Mirrors protocol.TopicStats: one reading of what a topic is doing, sent as
 * one `stats` event every couple of seconds on the topic's stats stream. A
 * snapshot replaces its predecessor — nothing is cumulative, and a client that
 * missed one has missed a moment and nothing else.
 *
 * The topic is its whole VM.
 */
export interface TopicStats {
  at: string
  /** Percent of the guest VM. */
  cpu: number
  memory: TopicMemory
  processes: TopicProcess[]
  /** Listening sockets only; an established connection is not a place to point a browser. */
  ports: TopicPort[]
}

/** Mirrors protocol.TopicMemory: a topic's memory in bytes. */
export interface TopicMemory {
  /**
   * The sum of the processes' resident set sizes. It overcounts — a shared
   * page is counted once per process holding it — so what is displayed says
   * "resident" rather than "used".
   */
  resident: number
  /** The machine's physical memory, so the sum can be read as a share. */
  total: number
}

/** Mirrors protocol.TopicProcess: one of a topic's processes. */
export interface TopicProcess {
  pid: number
  ppid: number
  cpu: number
  resident: number
  /** Seconds since the process started. */
  elapsed: number
  /**
   * The command line, arguments included. A ruling rather than an oversight:
   * anyone who can read this can already attach the topic's terminal and run
   * `ps`, so the arguments expose nothing topic access did not already give —
   * and without them a row saying `node` says nothing about which node it is.
   */
  command: string
}

/** Mirrors protocol.TopicPort: one TCP socket a topic is listening on. */
export interface TopicPort {
  port: number
  /** "tcp" or "tcp6" — the address family, not a different transport. */
  protocol: string
  /** The address as bound: "0.0.0.0", "::", "127.0.0.1", or one interface's. */
  address: string
  pid: number
  /** Empty when the holding process was gone by the time it was looked up. */
  command: string
  /**
   * The holder's working directory: relative to the topic's directory when
   * inside it ("." for the directory itself), absolute otherwise, empty when
   * unreadable.
   */
  cwd: string
  /** The compose service or container a sandboxed docker-proxy forwards to; empty otherwise. */
  container: string
}

/**
 * Exact resource identities by cleanup category — what an operation intends
 * to create, and what cleanup is told to delete. Never a topic prefix.
 */
export interface TopicResources {
  dockerWorking?: string[]
  dockerVolumes?: string[]
  /** A topic's terminals; the hub fills this only with leftovers a node reported. */
  terminals?: string[]
  vms?: string[]
  snapshots?: string[]
  prepared?: string[]
  output?: string[]
  signing?: string[]
  sentinels?: string[]
  minted?: string[]
}

/**
 * Asks a node to remove a deleted topic's exact resources. Accepting it first
 * persists a generation-bearing deletion fence.
 */
export interface CleanupCommand {
  topicId: string
  operationId: string
  generation: number
  resources: TopicResources
}

/**
 * The hub telling a node that GitHub moved a repository, so that its checkout
 * answers to the new name. The node repoints origin only when it names `from`.
 */
export interface ProjectMoveCommand {
  dirs: string[] | null
  fromProject: ProjectDescriptor
  toProject: ProjectDescriptor
  source: RepositorySource
}

export const PROJECT_MOVE_OUTCOMES = ['moved', 'absent', 'kept'] as const
export type ProjectMoveOutcome = (typeof PROJECT_MOVE_OUTCOMES)[number]

/** A node's answer: what it did with its checkout. */
export interface ProjectMoveResult {
  outcome: ProjectMoveOutcome
}

export const CLEANUP_OUTCOMES = ['removed', 'absent', 'failed'] as const
export type CleanupOutcome = (typeof CLEANUP_OUTCOMES)[number]

/** What happened to one category; a failure names what is left. */
export interface CleanupResult {
  outcome: CleanupOutcome
  code?: string
  message?: string
  leftovers?: string[]
}

/**
 * The node's acknowledgement, one typed result per category. Cleanup is
 * complete only when every category is removed or absent; an old-generation
 * acknowledgement completes nothing.
 */
export interface CleanupAck {
  dockerWorking: CleanupResult
  dockerVolumes: CleanupResult
  topicId: string
  operationId: string
  generation: number
  completedAt: string
  terminals: CleanupResult
  vms: CleanupResult
  snapshots: CleanupResult
  prepared: CleanupResult
  output: CleanupResult
  signing: CleanupResult
  sentinels: CleanupResult
  minted: CleanupResult
}

const lifecycleFailureShape: Shape = {
  category: isOneOf(FAILURE_CATEGORIES),
  code: isString,
  message: isString,
  phase: optional(isString),
  retryable: isBoolean,
  at: isString,
  generation: isInteger,
  reportSeq: optional(isInteger),
}

function isTopicResources(v: unknown): boolean {
  return matchesShape(v, topicResourcesShape)
}

function isCleanupAckShape(v: unknown): boolean {
  return matchesShape(v, cleanupAckShape)
}

const lifecycleOperationShape: Shape = {
  id: isString,
  kind: isOneOf(OPERATION_KINDS),
  origin: optional(isOneOf(LIFECYCLE_STATES)),
  status: isOneOf(OPERATION_STATUSES),
  generation: isInteger,
  phase: optional(isString),
  failure: optional((v: unknown): boolean => matchesShape(v, lifecycleFailureShape)),
  warnings: optional(isStringArray),
}

const executionProfileShape: Shape = {
  image: optional(isString),
  dockerfile: optional(isString),
  harnesses: optional((v: unknown): boolean => Array.isArray(v) && v.every(isOneOf(HARNESSES))),
}

const relayAuthorityShape: Shape = { authority: isString, scheme: isString }
const repositorySourceShape: Shape = { sshCloneUrl: isString, httpsCloneUrl: isString }
const projectDescriptorShape: Shape = {
  provider: (v) => v === 'github' || v === 'gitlab',
  instance: isString,
  namespace: isString,
  upstreamId: (v) => v === null || isInteger(v),
}
const sshEndpointShape: Shape = { host: isString, user: isString, port: isInteger }

export const isRepositorySource = (v: unknown): v is RepositorySource =>
  matchesShape(v, repositorySourceShape)
export const isSSHEndpoint = (v: unknown): v is SSHEndpoint => matchesShape(v, sshEndpointShape)
const relayLeaseBootShape: Shape = {
  key: isString,
  subdomain: isString,
  port: isInteger,
  address: optional(isString),
}

const topicLifecycleShape: Shape = {
  topicId: isString,
  state: isOneOf(LIFECYCLE_STATES),
  generation: isInteger,
  revision: isInteger,
  digest: optional(isString),
  imageTag: optional(isString),
  baseVersion: optional(isString),
  profile: (v: unknown): boolean => matchesShape(v, executionProfileShape),
  operation: optional((v: unknown): boolean => matchesShape(v, lifecycleOperationShape)),
  failure: optional((v: unknown): boolean => matchesShape(v, lifecycleFailureShape)),
}

const topicCreateAcceptedShape: Shape = {
  topic: (v: unknown): boolean => matchesShape(v, topicShape),
  lifecycle: (v: unknown): boolean => matchesShape(v, topicLifecycleShape),
}

const lifecycleCommandShape: Shape = {
  project: (v) => matchesShape(v, projectDescriptorShape),
  source: optional((v: unknown): boolean => matchesShape(v, repositorySourceShape)),
  revision: isInteger,
  sandboxStorage: optional(isSandboxStorageCommand),
  topicId: isString,
  operationId: isString,
  kind: isOneOf(OPERATION_KINDS),
  generation: isInteger,
  effectiveSandboxConfig: optional(isEffectiveSandboxConfig),
  profile: (v: unknown): boolean => matchesShape(v, executionProfileShape),
  relay: optional((v: unknown): boolean => matchesShape(v, relayAuthorityShape)),
  relayLeases: optional(
    (v: unknown): boolean =>
      Array.isArray(v) && v.every((lease) => matchesShape(lease, relayLeaseBootShape)),
  ),
  repo: isString,
  dir: isString,
  profileHash: isString,
  cleanup: isTopicResources,
  imageTag: optional(isString),
  mcp: isBoolean,
  claudeDesktop: isBoolean,
}

const lifecycleCommandAcceptedShape: Shape = {
  topicId: isString,
  operationId: isString,
}

const lifecycleProgressReportShape: Shape = {
  sandboxStorage: optional(isSandboxStorageObservation),
  topicId: isString,
  operationId: isString,
  generation: isInteger,
  daemon: isString,
  seq: isInteger,
  status: isOneOf(OPERATION_STATUSES),
  phase: optional(isString),
  failure: optional((v: unknown): boolean => matchesShape(v, lifecycleFailureShape)),
  retained: optional(isOneOf(LIFECYCLE_STATES)),
  digest: optional(isString),
  baseVersion: optional(isString),
  profile: optional((v: unknown): boolean => matchesShape(v, executionProfileShape)),
  cleanup: optional(isCleanupAckShape),
  warnings: optional(isStringArray),
}

const lifecycleReconcileReportShape: Shape = {
  sandboxStorage: optional(isSandboxStorageObservation),
  topicId: isString,
  daemon: isString,
  seq: isInteger,
  operationId: optional(isString),
  outcome: optional(isOneOf(OPERATION_STATUSES)),
  failure: optional((v: unknown): boolean => matchesShape(v, lifecycleFailureShape)),
  retained: optional(isOneOf(LIFECYCLE_STATES)),
  digest: optional(isString),
  cleanup: optional(isCleanupAckShape),
  evidence: isOneOf(LIFECYCLE_EVIDENCE),
  generation: isInteger,
}

const lifecycleTopicQueryShape: Shape = {
  project: (v) => matchesShape(v, projectDescriptorShape),
  source: optional((v: unknown): boolean => matchesShape(v, repositorySourceShape)),
  topicId: isString,
  generation: isInteger,
  effectiveSandboxConfig: optional(isEffectiveSandboxConfig),
  expectedBootOperationId: optional(isString),
  repo: optional(isString),
  dir: optional(isString),
}

const lifecycleQueryShape: Shape = {
  topics: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, lifecycleTopicQueryShape)),
}

const lifecycleInventoryShape: Shape = {
  reports: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, lifecycleReconcileReportShape)),
}

const lifecycleIdleStopReportShape: Shape = {
  topicId: isString,
  daemon: isString,
  seq: isInteger,
  generation: isInteger,
  observedOperationId: isString,
}

const operationOutputEventShape: Shape = {
  operationId: isString,
  seq: optional(isInteger),
  kind: isOneOf(OUTPUT_EVENT_KINDS),
  line: optional(isString),
  truncated: optional(isBoolean),
  earliest: optional(isInteger),
  highWater: optional(isInteger),
}

const topicMemoryShape: Shape = {
  resident: isInteger,
  total: isInteger,
}

const topicProcessShape: Shape = {
  pid: isInteger,
  ppid: isInteger,
  cpu: isNumber,
  resident: isInteger,
  elapsed: isInteger,
  command: isString,
}

const topicPortShape: Shape = {
  port: isInteger,
  protocol: isString,
  address: isString,
  pid: isInteger,
  command: isString,
  cwd: isString,
  container: isString,
}

const topicStatsShape: Shape = {
  at: isString,
  cpu: isNumber,
  memory: (v: unknown): boolean => matchesShape(v, topicMemoryShape),
  processes: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, topicProcessShape)),
  ports: (v: unknown): boolean =>
    Array.isArray(v) && v.every((one) => matchesShape(one, topicPortShape)),
}

const topicResourcesShape: Shape = {
  dockerWorking: optional(isStringArray),
  dockerVolumes: optional(isStringArray),
  terminals: optional(isStringArray),
  vms: optional(isStringArray),
  snapshots: optional(isStringArray),
  prepared: optional(isStringArray),
  output: optional(isStringArray),
  signing: optional(isStringArray),
  sentinels: optional(isStringArray),
  minted: optional(isStringArray),
}

const cleanupCommandShape: Shape = {
  topicId: isString,
  operationId: isString,
  generation: isInteger,
  resources: (v: unknown): boolean => matchesShape(v, topicResourcesShape),
}

const projectMoveCommandShape: Shape = {
  dirs: (v) => v === null || isStringArray(v),
  fromProject: (v) => matchesShape(v, projectDescriptorShape),
  toProject: (v) => matchesShape(v, projectDescriptorShape),
  source: (v: unknown): boolean => matchesShape(v, repositorySourceShape),
}

const projectMoveResultShape: Shape = {
  outcome: isOneOf(PROJECT_MOVE_OUTCOMES),
}

const cleanupResultShape: Shape = {
  outcome: isOneOf(CLEANUP_OUTCOMES),
  code: optional(isString),
  message: optional(isString),
  leftovers: optional(isStringArray),
}

const isCleanupResult = (v: unknown): boolean => matchesShape(v, cleanupResultShape)

const cleanupAckShape: Shape = {
  dockerWorking: isCleanupResult,
  dockerVolumes: isCleanupResult,
  topicId: isString,
  operationId: isString,
  generation: isInteger,
  completedAt: isString,
  terminals: isCleanupResult,
  vms: isCleanupResult,
  snapshots: isCleanupResult,
  prepared: isCleanupResult,
  output: isCleanupResult,
  signing: isCleanupResult,
  sentinels: isCleanupResult,
  minted: isCleanupResult,
}

const operationPhasesShape: Shape = {
  prepare: isStringArray,
  restart: isStringArray,
}

export const isTopicLifecycle = (v: unknown): v is TopicLifecycle =>
  matchesShape(v, topicLifecycleShape)
export const isTopicCreateAccepted = (v: unknown): v is TopicCreateAccepted =>
  matchesShape(v, topicCreateAcceptedShape)
export const isLifecycleCommand = (v: unknown): v is LifecycleCommand =>
  matchesShape(v, lifecycleCommandShape)
export const isLifecycleCommandAccepted = (v: unknown): v is LifecycleCommandAccepted =>
  matchesShape(v, lifecycleCommandAcceptedShape)
export const isLifecycleProgressReport = (v: unknown): v is LifecycleProgressReport =>
  matchesShape(v, lifecycleProgressReportShape)
export const isLifecycleReconcileReport = (v: unknown): v is LifecycleReconcileReport =>
  matchesShape(v, lifecycleReconcileReportShape)
export const isLifecycleIdleStopReport = (v: unknown): v is LifecycleIdleStopReport =>
  matchesShape(v, lifecycleIdleStopReportShape)
export const isLifecycleQuery = (v: unknown): v is LifecycleQuery =>
  matchesShape(v, lifecycleQueryShape)
export const isLifecycleInventory = (v: unknown): v is LifecycleInventory =>
  matchesShape(v, lifecycleInventoryShape)
export const isOperationOutputEvent = (v: unknown): v is OperationOutputEvent =>
  matchesShape(v, operationOutputEventShape)
export const isCleanupCommand = (v: unknown): v is CleanupCommand =>
  matchesShape(v, cleanupCommandShape)
export const isProjectMoveCommand = (v: unknown): v is ProjectMoveCommand =>
  matchesShape(v, projectMoveCommandShape)
export const isProjectMoveResult = (v: unknown): v is ProjectMoveResult =>
  matchesShape(v, projectMoveResultShape)
export const isCleanupAck = (v: unknown): v is CleanupAck => matchesShape(v, cleanupAckShape)
export const isTopicStats = (v: unknown): v is TopicStats => matchesShape(v, topicStatsShape)

export interface RelayTarget {
  topicId: string
  port: number
  scheme?: 'http' | 'https' | ''
  publicHost: string
  rewriteHost: boolean
}

export interface RelayProbeResult {
  scheme: 'http' | 'https'
}

export const isRelayTarget = (v: unknown): v is RelayTarget =>
  matchesShape(v, {
    topicId: isString,
    port: isInteger,
    scheme: optional(isOneOf(['', 'http', 'https'])),
    publicHost: isString,
    rewriteHost: isBoolean,
  })

export const isRelayProbeResult = (v: unknown): v is RelayProbeResult =>
  matchesShape(v, { scheme: isOneOf(['http', 'https']) })

/** hubd's command to the node: authorise a key and start the topic's guest sshd. */
export interface GuestSSHDEnsureCommand {
  topicId: string
  authorizedKey: string
  guestEnv?: Record<string, string>
}

/** The login user and host keys of a topic's guest sshd. */
export interface GuestSSHDAccess {
  user: string
  hostKeys: string[]
}

export const isGuestSSHDEnsureCommand = (v: unknown): v is GuestSSHDEnsureCommand =>
  matchesShape(v, {
    topicId: isString,
    authorizedKey: isString,
    guestEnv: optional(isStringRecord),
  })

export const isGuestSSHDAccess = (v: unknown): v is GuestSSHDAccess =>
  matchesShape(v, { user: isString, hostKeys: isStringArray })
export const isOperationPhases = (v: unknown): v is OperationPhases =>
  matchesShape(v, operationPhasesShape)

export interface GoldenImage {
  digest: string
  declaredImage: string
  imageTag: string
}

export interface GoldenCheck {
  project: ProjectDescriptor
  projectId: number
  repositorySource: RepositorySource | null
  dir: string
  hubLayerYAML: string | null
  workingBytes: number
  guestRegistries: string[] | null
  image: GoldenImage
  action: 'check' | 'force' | 'remove'
}

export interface DockerCacheReport {
  project: number
  node: string
  goldenId: string
  refs: string[] | null
  builtAt: string | null
  sizeBytes: number
  allocatedBytes: number
  state: 'current' | 'stale' | 'building' | 'deferred' | 'failed'
  skipped: string[] | null
  failure: string
}

export const isGoldenCheck = (v: unknown): v is GoldenCheck =>
  matchesShape(v, {
    project: (p) => matchesShape(p, projectDescriptorShape),
    projectId: isInteger,
    repositorySource: (s) => s === null || isRepositorySource(s),
    dir: isString,
    hubLayerYAML: (s) => s === null || isString(s),
    workingBytes: isInteger,
    guestRegistries: (s) => s === null || isStringArray(s),
    image: (i) =>
      matchesShape(i, { digest: isString, declaredImage: isString, imageTag: isString }),
    action: (a) => a === 'check' || a === 'force' || a === 'remove',
  })

export const isDockerCacheReport = (v: unknown): v is DockerCacheReport =>
  matchesShape(v, {
    project: isInteger,
    node: isString,
    goldenId: isString,
    refs: (r) => r === null || isStringArray(r),
    builtAt: (t) => t === null || isString(t),
    sizeBytes: isInteger,
    allocatedBytes: isInteger,
    state: (s) =>
      s === 'current' || s === 'stale' || s === 'building' || s === 'deferred' || s === 'failed',
    skipped: (r) => r === null || isStringArray(r),
    failure: isString,
  })
