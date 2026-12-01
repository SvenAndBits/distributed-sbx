import type { MCPApproval, MCPCatalog, MCPClient, MCPOverrides, MCPTopicSettings } from './mcp.ts'
import {
  browserStream,
  type OperationOutputHandlers,
  type OperationOutputWatch,
  type StreamTransport,
  watchOperationOutput,
} from './output.ts'
import {
  type DockerCacheReport,
  type ErrorResponse,
  type FileList,
  type Health,
  isStaleFile,
  isTopicLifecycle,
  type NodeFileDetails,
  type SandboxDockerSettings,
  type SandboxImages,
  type SandboxLogLevel,
  type ShellList,
  type Terminal,
  type Topic,
  type TopicCreateAccepted,
  type TopicLifecycle,
} from './protocol.ts'
import { type TopicStatsHandlers, type TopicStatsWatch, watchTopicStats } from './stats.ts'
import type {
  AdhocSandboxConfig,
  AuthSession,
  AuthState,
  BrowsedTopic,
  BrowserRequest,
  Catalog,
  DevicePoll,
  DeviceStart,
  EnrollmentToken,
  FleetDecision,
  FleetInventory,
  FleetMachineSettings,
  FleetPolicy,
  FleetRequests,
  GithubState,
  GitlabState,
  GoogleAuthorization,
  GoogleCredentialCheck,
  GoogleStatus,
  Hub,
  HubSettingsStatus,
  IssuedToken,
  MediaLinkRequest,
  MediaLinkResponse,
  MoveProjectResponse,
  NetworkSilenceRules,
  NodeIcon,
  NodeView,
  NoticesReport,
  Overview,
  Project,
  ProjectConfig,
  ProjectCredentialStatus,
  ProjectDenials,
  ProjectFavorite,
  ProjectIcon,
  ProjectMovesReport,
  ProjectNode,
  RegistryCredentialStatus,
  RelayLeaseRequest,
  RelayLeaseResult,
  RelaySettingsStatus,
  SandboxProbe,
  SSHHostScan,
  SSHKeyImport,
  SSHSettings,
  Ticket,
  TokenGrant,
  TopicConfigDrift,
  TopicDenialsReport,
  TopicFleetShares,
  TopicSandboxStorage,
  TopicViewPatch,
  TopicViewState,
  VaultSelection,
  VaultStatus,
} from './types.ts'

/**
 * The app's view of the hub daemon.
 *
 * Every call the app makes goes through here, so no screen builds a URL or reads
 * a status code. Two things are different from a page served by the thing it
 * talks to, and both are deliberate:
 *
 * The hub's address is given, not assumed. This bundle is a static file that may
 * be opened from disk, from a desktop shell, or from a static host that has
 * never heard of the hub — `window.location` says nothing about where the
 * daemon is.
 *
 * The credential is a bearer token rather than a cookie. Cross-origin cookies
 * are a fight with three browsers' rules, and a token the app holds and sends
 * explicitly is both simpler and never attached to a request the app did not
 * make — which is CSRF gone rather than defended against.
 *
 * A node's own API is reached through `/api/nodes/:id/`, so those paths are the
 * daemon's paths with a prefix. That is the whole of the hub's involvement: it
 * adds the node's credential, and nothing here knows about it.
 */

export class ApiError extends Error {
  readonly status: number

  /**
   * The failure's own body, for the routes that answer with more than a
   * sentence.
   *
   * Unknown rather than typed, because most routes have nothing more to say and
   * the ones that do say different things. A caller that expects a shape
   * narrows it with that shape's guard from `protocol.ts`, and one that does
   * not still has `message`.
   */
  readonly detail: unknown

  constructor(status: number, message: string, detail?: unknown) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.detail = detail
  }
}

/**
 * What `headFile` answers: the committed bytes, or the node's own sentence
 * about there being none.
 *
 * A union rather than a thrown error, because "nothing is committed under
 * this name" is one of the two ordinary answers to the question the Changes
 * face asks, and a caller that had to catch it would be reading a status code
 * to decide whether it was looking at a failure.
 */
export type CommittedFile = { tracked: true; blob: Blob } | { tracked: false; why: string }

/** A file as it was read, and the version those exact bytes carry. */
export interface FileContent {
  bytes: Blob
  /**
   * The `ETag` the read answered, quoted the way the header spells it and
   * handed back verbatim as a save's precondition — the node strips the
   * quotes itself, so nothing here has to know how a token is spelled.
   */
  etag: string
}

/** What a caller is willing to replace. See `writeFile`. */
export interface SaveTerms {
  /** Replace whatever is at the path. What an upload agrees to. */
  overwrite?: boolean
  /** The version being replaced. What an editor names. */
  etag?: string
}

/**
 * What a write did. A precondition the file no longer meets is an answer and
 * not a failure — the caller has a question to put to the operator, and the
 * version the file carries now is what it needs to ask it — so it comes back
 * as a result rather than as an error to catch and re-read.
 */
export type Written =
  /** The bytes landed. `etag` is the uploaded bytes' content validator. */
  | { kind: 'written'; etag: string }
  /** Refused: the file moved on. `etag` is what it carries now, empty when nothing is there. */
  | { kind: 'stale'; etag: string; message: string }

function fileVersion(response: Response): string {
  const etag = response.headers.get('etag')
  // A malformed node response must not turn an editor's next save into an
  // upload with no precondition. Successful reads and writes always name bytes.
  if (etag === null || etag === '')
    throw new Error('file response is missing its content validator')

  return etag
}

/** Returns the authoritative lifecycle carried by a stale mutation refusal. */
export function lifecycleFromConflict(error: unknown): TopicLifecycle | undefined {
  if (!(error instanceof ApiError) || error.status !== 409) return undefined
  if (isTopicLifecycle(error.detail)) return error.detail
  if (typeof error.detail !== 'object' || error.detail === null || Array.isArray(error.detail)) {
    return undefined
  }

  // Error responses add their sentence beside the route-specific detail. Keep
  // the strict lifecycle guard strict by removing only that envelope field.
  const lifecycle: Record<string, unknown> = { ...error.detail }
  delete lifecycle.error
  if (isTopicLifecycle(lifecycle)) return lifecycle

  return undefined
}

/**
 * Where the login token is kept between reloads.
 *
 * A seam rather than `localStorage` outright, because the same client runs in a
 * test with no browser around it, and because a desktop shell may one day have
 * somewhere better to put it.
 */
export interface TokenStore {
  read(): string | undefined
  write(token: string | undefined): void
}

/** A store that forgets when the process does. */
export function memoryTokens(): TokenStore {
  let held: string | undefined

  return {
    read: () => held,
    write(token) {
      held = token
    },
  }
}

/**
 * What came back when a node was asked a question, on purpose, just now.
 *
 * `connected` on the nodes list says the tunnel is up, which is a claim about a
 * socket rather than about the machine: a node can hold its end of the tunnel
 * open while the daemon behind it has stopped answering. This is the other
 * question — ask it something and see — and it is asked by a click rather than
 * polled, because it costs a round trip to every machine.
 */
export type Probe =
  /** `ms` is how long the answer took, which is the other half of "is it healthy". */
  | { ok: true; ms: number }
  /** `detail` is why nothing came back, in the fewest words that are true. */
  | { ok: false; ms: number; detail: string }

/** A topic's Claude Desktop switch, and whether its running sandbox still owes the restart that applies it. */
export interface TopicClaudeDesktop {
  enabled: boolean
  restartPending: boolean
}

/**
 * What creating a topic takes. An object rather than a parameter list: the
 * facts a create carries are not ordered, and several of them are optional.
 */
export interface CreateTopic {
  mcp?: boolean
  mcpOverrides?: MCPOverrides
  nodeId: string
  name: string
  projectId: number
  dir?: string
  requestId?: string
  vault?: VaultSelection
  /** Selected Fleet machines start with Require approval; omitted or empty denies all. */
  fleet?: string[]
  /**
   * Whether the topic runs the managed Docker engine. Left out where
   * the operator did not choose, and then the hub's own default applies — the
   * one the storage settings screen owns.
   */
  docker?: boolean
  /**
   * Whether the topic opens the destinations Claude Desktop's own Claude Code
   * reaches. Absent is on.
   */
  claudeDesktop?: boolean
  /**
   * The combined default sandbox image version to pin this topic to, for the
   * whole of its life. Absent takes the current version, which the hub
   * resolves from the registry.
   */
  imageTag?: string
}

export interface HubClient extends MCPClient {
  /** Where this client is pointed, as the operator gave it. */
  readonly origin: string
  /** Whether a token is held. Not whether the hub still honours it. */
  loggedIn(): boolean
  /** What this hub is, and where a node enrols with it. */
  hub(): Promise<Hub>
  /** Whether this token is still one the hub honours. */
  authState(): Promise<AuthState>
  /** Logs in with the password the hub printed on its first run. */
  logIn(password: string): Promise<void>
  logOut(): Promise<void>
  nodes(): Promise<NodeView[]>
  /** Renames a machine, or clears the operator's name with an empty string. */
  renameNode(nodeId: string, displayName: string): Promise<void>
  /** Every node icon the operator has set. All at once, for the whole app. */
  nodeIcons(): Promise<NodeIcon[]>
  /** Gives a machine a picture, as a data URI, or fails saying why. */
  setNodeIcon(nodeId: string, icon: string): Promise<NodeIcon>
  /** Takes a machine's picture away. Unsetting one it does not have is fine. */
  clearNodeIcon(nodeId: string): Promise<void>
  /** Every topic on every reachable node, newest first, stopped and archived after. */
  overview(): Promise<Overview>
  browserRequests(): Promise<BrowserRequest[]>
  handleBrowserRequest(requestId: string): Promise<void>
  /**
  /** Named GitHub connections and device-flow availability. */
  github(): Promise<GithubState>
  gitlab(): Promise<GitlabState>
  linkGitlab(instance: string, token: string, name: string): Promise<GitlabState>
  renameGitlab(id: number, name: string): Promise<GitlabState>
  replaceGitlab(id: number, token: string): Promise<GitlabState>
  checkGitlab(id: number): Promise<{ id: number; username: string }>
  unlinkGitlab(id: number): Promise<void>
  /** Links an account from a token the operator pasted, or fails saying why. */
  linkGithub(token: string, name?: string): Promise<GithubState>
  renameGithub(id: number, name: string): Promise<GithubState>
  replaceGithub(id: number, token: string): Promise<GithubState>
  checkGithub(id: number): Promise<{ login: string }>
  cancelDeviceFlow(): Promise<void>
  /**
   * Begins authorizing this hub's OAuth app, and returns the code to type into
   * GitHub. Fails on a hub that has no app configured.
   */
  startDeviceFlow(options?: { id?: number; name?: string }): Promise<DeviceStart>
  /**
   * Asks whether the authorization has finished. The hub paces this against
   * GitHub, so polling it eagerly is merely wasteful rather than harmful.
   */
  pollDeviceFlow(): Promise<DevicePoll>
  unlinkGithub(id: number): Promise<void>
  /**
   * The hub's settings: GitHub, signing and DHI registry status — never a
   * secret — plus the launch policy the hub applies (secret environment
   * values are names only).
   */
  settings(): Promise<HubSettingsStatus>
  nodeFileDetails(
    nodeId: string,
    root: string,
    path: string,
    topic: BrowsedTopic,
  ): Promise<NodeFileDetails>
  mediaLink(request: MediaLinkRequest): Promise<MediaLinkResponse>
  setPreviewCap(cap: number): Promise<{ cap: number }>
  clearPreviewCap(): Promise<void>
  /** This client's successful SSH writes and newer observed public revisions. */
  onSSHSettingsChanged(listener: () => void): () => void
  google(): Promise<GoogleStatus>
  configureGoogle(clientId: string, clientSecret: string): Promise<GoogleStatus>
  disconnectGoogle(): Promise<GoogleStatus>
  startGoogle(redirectUri: string, signal?: AbortSignal): Promise<GoogleAuthorization>
  completeGoogle(state: string, code: string): Promise<GoogleStatus>
  checkGoogle(serviceAccount?: string): Promise<GoogleCredentialCheck>
  setRelaySettings(rewriteHost: boolean): Promise<RelaySettingsStatus>
  openRelayLease(topicId: string, request: RelayLeaseRequest): Promise<RelayLeaseResult>
  setSandboxLogLevel(level: Exclude<SandboxLogLevel, 'off'>): Promise<SandboxLogLevel>
  clearSandboxLogLevel(): Promise<void>
  setSandboxInstrumentation(enabled: boolean): Promise<boolean>
  /** Imports a private key without changing authentication or signing selections. */
  importSSHKey(request: SSHKeyImport): Promise<void>
  /** Selected defaults must be cleared or replaced before deleting their key. */
  deleteSSHKey(id: string, revision: number): Promise<void>
  setSSHSettings(revision: number, settings: SSHSettings): Promise<void>
  /** Dials a host (port 22) or host:port from the hub and lists its host keys. */
  scanSSHHost(host: string): Promise<SSHHostScan>
  fleet(): Promise<FleetInventory>
  fleetRequests(): Promise<FleetRequests>
  decideFleetRequest(requestId: string, decision: FleetDecision): Promise<void>
  importFleetCredential(request: SSHKeyImport): Promise<FleetInventory>
  generateFleetCredential(request: { revision: number; label: string }): Promise<FleetInventory>
  deleteFleetCredential(id: string, revision: number): Promise<FleetInventory>
  renameFleetCredential(
    id: string,
    request: { revision: number; label: string },
  ): Promise<FleetInventory>
  saveFleetMachine(
    id: string | undefined,
    revision: number,
    machine: FleetMachineSettings,
  ): Promise<FleetInventory>
  deleteFleetMachine(id: string, revision: number): Promise<FleetInventory>
  topicFleet(topicId: string): Promise<TopicFleetShares>
  shareFleetMachine(
    topicId: string,
    machineId: string,
    revision: number,
    policy: FleetPolicy,
  ): Promise<TopicFleetShares>
  /** Validates and atomically replaces the Docker username and write-only DHI PAT. */
  setRegistryCredential(
    host: string,
    username: string,
    token: string,
  ): Promise<RegistryCredentialStatus>
  /** Forgets both members of the DHI registry credential. */
  clearRegistryCredential(host: string): Promise<void>
  /** What validating a repository's stored token last found, or absent. */
  projectCredential(repo: string): Promise<ProjectCredentialStatus>
  projectConfig(repo: string): Promise<ProjectConfig>
  dockerCache(projectId: string): Promise<DockerCacheReport[]>
  rebuildDockerCache(projectId: string, nodeId: string): Promise<void>
  deleteDockerCache(projectId: string, nodeId: string): Promise<void>
  putProjectConfig(
    repo: string,
    yaml: string,
    generation: number,
    dockerfile: string,
    dockerfileEnabled: boolean,
  ): Promise<ProjectConfig>
  deleteProjectConfig(repo: string, generation: number): Promise<ProjectConfig>
  appendProjectAllow(repo: string, hosts: string[]): Promise<ProjectConfig>
  adhocSandboxConfig(): Promise<AdhocSandboxConfig>
  putAdhocSandboxConfig(yaml: string, generation: number): Promise<AdhocSandboxConfig>
  deleteAdhocSandboxConfig(generation: number): Promise<AdhocSandboxConfig>
  appendAdhocSandboxAllow(hosts: string[]): Promise<AdhocSandboxConfig>
  sandboxConfigSchema(): Promise<unknown>
  /**
   * Validates a repository's token against GitHub and keeps it if GitHub
   * accepts it. A token GitHub refuses fails saying so and is not stored;
   * the status that comes back says what the accepted token can do.
   */
  setProjectCredential(repo: string, token: string): Promise<ProjectCredentialStatus>
  /** Forgets a repository's token. Removing one that is not there is fine. */
  clearProjectCredential(repo: string): Promise<void>
  /** What the linked account can offer as projects, newest push first. */
  repositories(): Promise<Catalog>
  projects(): Promise<{ projects: Project[] }>
  /** The repositories GitHub moved that the hub found, and how far each move got. */
  projectMoves(): Promise<ProjectMovesReport>
  /**
   * Moves a project to the name GitHub has for it now. Answers once every
   * connected node has taken its part.
   */
  moveProject(from: string): Promise<MoveProjectResponse>
  /** Asks GitHub again about a refused move, and answers the moves as they are after. */
  recheckProjectMove(from: string): Promise<ProjectMovesReport>
  /** Which node each project was last worked on, which defaults the node. */
  projectNodes(): Promise<ProjectNode[]>
  /** Remembers a project's node, so the next topic in it does not ask. */
  rememberProjectNode(repo: string, nodeId: string): Promise<void>
  /**
   * Every icon the operator has set. All of them at once, because a list of
   * projects and a sidebar of topics both want the whole set.
   */
  projectIcons(): Promise<ProjectIcon[]>
  /** Gives a project a picture, as a data URI, or fails saying why. */
  setProjectIcon(repo: string, icon: string): Promise<ProjectIcon>
  /** Takes a project's picture away. Unsetting one it does not have is fine. */
  clearProjectIcon(repo: string): Promise<void>
  /**
   * Every project the operator marked, by name. All of them at once, for the
   * reason projectIcons is: a screen of projects wants the whole set.
   */
  projectFavorites(): Promise<ProjectFavorite[]>
  /** Marks a project. Marking one already marked keeps the mark it has. */
  setProjectFavorite(repo: string): Promise<ProjectFavorite>
  /** Unmarks a project. Unmarking one that is not marked is fine. */
  clearProjectFavorite(repo: string): Promise<void>
  /**
   * What this project's topics were blocked from reaching, summed over all of
   * them on every node they run on, freshest first.
   */
  projectDenials(repo: string): Promise<ProjectDenials>
  networkSilence(): Promise<{ rules: string[] }>
  addNetworkSilence(rule: string): Promise<{ rules: string[] }>
  removeNetworkSilence(rule: string): Promise<{ rules: string[] }>
  projectNetworkSilence(repo: string): Promise<NetworkSilenceRules>
  onNetworkSilenceChanged(listener: () => void): () => void
  /**
   * Asks a node, fresh, whether a topic for this project could be sandboxed
   * there: the checkout comes first — cloned when absent only if `clone` says
   * so — then the project's config and the node's own capability answer.
   * Nothing is cached on any side; the create dialog probes again every time
   * it opens, because nodes and their local state differ between openings.
   *
   * `clone` is the create dialog's yes: the operator is about to work in that
   * checkout. A screen that merely reports what nodes could do says no, and
   * reads an empty `dir` as "not checked out there".
   */
  probeSandbox(nodeId: string, repo: string, clone: boolean): Promise<SandboxProbe>
  /** Drops a node's record and its credential; it would have to enrol again. */
  forgetNode(nodeId: string): Promise<void>
  issueEnrollmentToken(grant?: TokenGrant): Promise<IssuedToken>
  enrollmentTokens(): Promise<EnrollmentToken[]>
  /** Replaces the whole terminal shell list; a fresh hub already has one, so there is no clear. */
  setShells(shells: ShellList): Promise<ShellList>
  /** Asks a node what it is running and times the answer. Never throws: a refusal is the answer. */
  probeNode(nodeId: string): Promise<Probe>
  /**
   * Creates a topic on a node, about a project or about nothing. The hub keeps
   * it: a topic is a piece of work somebody is paying attention to, and the
   * machine has nothing to record until there is a process to run.
   */
  createTopic(topic: CreateTopic): Promise<Topic>
  /**
   * Which versions of the combined default sandbox image a topic may be pinned
   * to, newest first, and which of them is current. Read from the hub, which
   * asks the registry with the operator's stored ghcr.io credential; without
   * one it refuses, and there is no list to fall back on.
   */
  sandboxImages(): Promise<SandboxImages>
  topicVault(topicId: string): Promise<VaultStatus>
  setTopicVault(topicId: string, revision: number, selection: VaultSelection): Promise<VaultStatus>
  /** Renames a topic. Nothing is asked of the node: the name is the hub's. */
  renameTopic(topicId: string, name: string): Promise<void>
  /**
   * Deletes a topic and ends the work under it.
   *
   * The deletion happens whether or not its machine is reachable — a laptop
   * that is shut is not a reason an operator cannot remove a row — and the
   * machine is told to end the topic's processes when it next connects.
   */
  deleteTopic(topicId: string): Promise<void>
  /**
   * Takes down the line about work this hub gave up on ending, for one machine.
   *
   * The only thing left to do about it: the topics are deleted, the machine was
   * never told, and the hub has stopped asking. What is dismissed is the
   * telling, not the deletion.
   */
  acknowledgeEnding(nodeId: string): Promise<void>
  /**
   * Archives, unarchives, stops or starts a topic. The view is the hub's own —
   * the node has no opinion about it — but filing a sandboxed topic suspends
   * its sandbox, and starting one restarts it.
   */
  setTopicView(nodeId: string, topicId: string, patch: TopicViewPatch): Promise<TopicViewState>
  /**
   * A topic's durable lifecycle from the hub's own store: state, generation,
   * the active operation with its phase, and the recorded failure. Undefined
   * is the route's 404: a topic without a lifecycle is a refusal at the
   * caller's readiness fence.
   */
  topicLifecycle(topicId: string): Promise<TopicLifecycle | undefined>
  topicSandboxStorage(topicId: string): Promise<TopicSandboxStorage>
  /** The topic's Claude Desktop switch; a running sandbox applies a change at its next restart. */
  topicClaudeDesktop(topicId: string): Promise<TopicClaudeDesktop>
  setTopicClaudeDesktop(topicId: string, enabled: boolean): Promise<void>

  retryGuestRelay(topicId: string, expectedRevision: number): Promise<TopicLifecycle>
  setTopicSandboxStorage(
    topicId: string,
    patch: {
      expectedRevision: number
      enabled?: boolean
      capacities?: SandboxDockerSettings['capacities']
    },
  ): Promise<TopicSandboxStorage>
  sandboxStorageDefaults(): Promise<SandboxDockerSettings>
  setSandboxStorageDefaults(settings: SandboxDockerSettings): Promise<SandboxDockerSettings>
  nodeStorageReserve(nodeId: string): Promise<{ hostReserveBytes: number }>
  setNodeStorageReserve(
    nodeId: string,
    hostReserveBytes: number,
  ): Promise<{ hostReserveBytes: number }>
  deleteDockerData(topicId: string, expectedRevision: number): Promise<TopicLifecycle>
  forceStopSandbox(topicId: string, expectedRevision: number): Promise<TopicLifecycle>
  suspendSandbox(topicId: string, expectedRevision: number): Promise<TopicLifecycle>
  /**
   * Asks the hub to reset a sandboxed topic. "hard" destroys its VM,
   * snapshots and disk, then prepares afresh from image, clone and setup;
   * "soft" snapshot-replaces the VM with the current configuration, the disk
   * and its conversations intact. Resolves when the node has accepted the
   * reset; completion is watched through the topic's durable lifecycle, the
   * same state machine a first creation shows. The caller also sends the
   * revision of the snapshot it acted on, so a stale confirmation starts no
   * work. The combined default image retired the reset's harness word.
   */
  /**
   * Restarts or rebuilds a sandboxed topic's environment. `imageTag` moves the
   * topic's combined default image version, which only a hard reset can do and
   * only for a topic that boots that image; absent keeps the version it is
   * pinned to.
   */
  resetTopic(
    topicId: string,
    mode: 'hard' | 'soft',
    expectedRevision: number,
    imageTag?: string,
  ): Promise<void>
  /**
   * Whether a sandboxed topic's repository or sandbox config moved since its
   * VM was built — the `config changed` badge's one question, compared on the
   * hub between the stored build provenance and the node's current checkout
   * state. Never triggers a reload; the badge only points at the resets.
   */
  topicConfigDrift(topicId: string): Promise<TopicConfigDrift>
  /**
   * A sandboxed topic's denied destinations as the hub durably aggregated
   * them, freshest first (SBX-14). Read from the hub alone, so it answers
   * after the node forgot its own totals — and while the node is away.
   */
  topicDenials(topicId: string): Promise<TopicDenialsReport>
  /**
   * What an operator looking at this topic should be told: the topic's own
   * notices and the node-level ones of the node it runs on,
   * freshest first. Read from the hub alone.
   */
  topicNotices(topicId: string): Promise<NoticesReport>
  /** The node-level notices of one node. */
  nodeNotices(nodeId: string): Promise<NoticesReport>
  /** The operator has seen this one. Per hub: dismissed for everyone. */
  dismissNotice(noticeId: string): Promise<void>
  /**
   * Watches one operation's preparation and build output, live: the retained
   * tail replays, then each line as it happens, resuming across cuts on its
   * own. The hub relays and keeps nothing; the events are the node's.
   */
  operationOutput(
    topicId: string,
    operationId: string,
    handlers: OperationOutputHandlers,
  ): OperationOutputWatch
  /**
   * Watches one topic's live resources: a whole snapshot of its processes, its
   * listening ports, its cpu and its memory every couple of seconds, for as
   * long as the watch is held.
   *
   * Nothing durable is behind this — the hub stores no readings and the node
   * keeps no history — so a watch that is refused is refused for a reason the
   * caller shows, and one whose node goes away keeps asking until it is closed.
   */
  topicStats(topicId: string, handlers: TopicStatsHandlers): TopicStatsWatch
  /**
   * Opens a login shell in a topic's ready sandbox, in its clone.
   *
   * Nothing to pass: where it runs comes from the topic, and the hub sends the
   * node the configured shell candidates.
   */
  openTerminal(topicId: string): Promise<Terminal>
  /**
   * Ends a terminal and forgets it, which is what closing its tab does.
   *
   * Unforced, a shell with anything running under it is refused: the node
   * answers 409 with what it would have killed, having killed nothing, and this
   * throws an ApiError whose `detail` is that list. `force` is the operator
   * having read it. Asking and closing are one call rather than two so that the
   * list cannot go stale between them.
   */
  closeTerminal(topicId: string, terminalId: string, force?: boolean): Promise<void>
  /** Where to attach to a terminal, as a ticketed ws:// URL good once. */
  terminalAttachUrl(nodeId: string, terminalId: string): Promise<string>
  /**
   * One directory on a node, confined to `root`. Both paths are absolute: the
   * root is a fact about what the operator is looking at — the selected
   * topic's directory — and the node checks the confinement rather
   * than choosing the root.
   *
   * `topic` is the topic whose workspace is being browsed, sent on every file
   * request: the node answers from that topic's VM, and refuses a topic it has
   * no VM for.
   */
  listFiles(nodeId: string, root: string, path: string, topic?: BrowsedTopic): Promise<FileList>
  /**
   * A file's raw bytes and the version they carry. Fetched through the client
   * rather than linked, because the request needs the credential and an
   * `href` cannot carry one.
   */
  readFile(nodeId: string, root: string, path: string, topic?: BrowsedTopic): Promise<FileContent>
  /**
   * A file's content as it is committed at HEAD — what the file tab's Changes
   * face diffs the working copy against.
   *
   * A 404 is an answer here rather than a failure: there is nothing committed
   * under that name, and the node's sentence says which of the ways that
   * happened it was — the file is untracked, or the directory is in no
   * repository at all. The pane shows the sentence, so the two are told apart
   * without this client parsing prose. Every other status still throws.
   */
  headFile(nodeId: string, root: string, path: string, topic?: BrowsedTopic): Promise<CommittedFile>
  /**
   * Lands a file on the node.
   *
   * `save.overwrite` is a drop agreeing to replace whatever is there: without
   * it an existing file answers 409, which is what lets an upload ask first.
   * `save.etag` is an editor naming the version it read and means to replace,
   * and it stands in for `overwrite` rather than adding to it — the node
   * refuses a save whose version moved on even when both are sent.
   */
  writeFile(
    nodeId: string,
    root: string,
    path: string,
    body: Blob,
    save: SaveTerms,
    topic?: BrowsedTopic,
  ): Promise<Written>
  /** Creates a private clipboard copy in the topic's /tmp and returns its path. */
  writeClipboardImage(nodeId: string, topic: BrowsedTopic, image: Blob): Promise<string>
  /** Removes a file, an empty directory, or — recursively — a tree. */
  deleteFile(
    nodeId: string,
    root: string,
    path: string,
    recursive: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
  /**
   * Renames an entry, or moves it into another directory under the same root.
   * Both paths are absolute and both are confined to `root`, so a move never
   * leaves the tree the browser is rooted in.
   *
   * Without `overwrite` something already at `to` answers 409, which is what
   * lets a rename ask before it replaces anything; a directory at `to` is 409
   * whatever `overwrite` says.
   */
  moveFile(
    nodeId: string,
    root: string,
    path: string,
    to: string,
    overwrite: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
  /** Claims an empty file or folder, creating missing parents without replacing the final name. */
  createEntry(
    nodeId: string,
    root: string,
    path: string,
    dir: boolean,
    topic?: BrowsedTopic,
  ): Promise<void>
}

export interface ClientOptions {
  /** Where the login token lives. Defaults to this browser's. */
  tokens?: TokenStore
  /** How requests are made. A seam for tests; `fetch` everywhere else. */
  send?: typeof fetch
  /**
   * How streams are read. The browser reads its own fetch as it arrives; the
   * desktop shell substitutes a main-process bridge, because its request
   * bridge buffers complete responses and a stream never completes while it
   * is being watched.
   */
  stream?: StreamTransport
}

/**
 * Builds a client pointed at one hub.
 *
 * `origin` is the daemon's base URL — scheme, host, port and any path a proxy
 * mounts it under. It is required: there is no same-origin default to fall back
 * on, and inventing one would produce an app that half works on one deployment
 * and fails confusingly on the rest.
 */
export function createClient(origin: string, options: ClientOptions = {}): HubClient {
  const base = origin.replace(/\/+$/, '')
  // In memory by default, and empty in a browser: there the session is the
  // cookie. A caller with no cookie jar — a suite, a shell — passes its own
  // store and gets the token back from a login.
  const tokens = options.tokens ?? memoryTokens()
  const send = options.send ?? fetch
  const sshListeners = new Set<() => void>()
  const silenceListeners = new Set<() => void>()
  let observedSSHRevision: number | undefined
  const notifySSHSettingsChanged = () => {
    for (const listener of sshListeners) listener()
  }
  const observeSSHRevision = (revision: number) => {
    // Older in-flight reads cannot move this client's observation backwards.
    if (observedSSHRevision !== undefined && revision <= observedSSHRevision) return
    const alreadyObserved = observedSSHRevision !== undefined
    observedSSHRevision = revision
    if (alreadyObserved) notifySSHSettingsChanged()
  }

  /** One request with the credential on it, checked but not yet read. */
  async function ask(path: string, init?: RequestInit): Promise<Response> {
    const token = tokens.read()
    const response = await send(`${base}/api${path}`, {
      ...init,
      // The session is a cookie the hub set and this code cannot read, so it
      // has to be asked for explicitly: cross-origin requests send no cookies
      // by default, and the app is on another origin by design.
      credentials: 'include',
      headers: {
        ...init?.headers,
        // Only for a caller with no cookie jar — a test, or a shell. A browser
        // has one, and the cookie is the better half of this pair because a
        // script cannot read it back out.
        ...(token === undefined ? {} : { authorization: `Bearer ${token}` }),
      },
    })

    // A token the hub will not accept is a token worth forgetting: it expired,
    // or the hub was reinstalled, and keeping it means every later call fails
    // the same way while the app still believes it is logged in.
    if (response.status === 401) tokens.write(undefined)

    if (!response.ok) {
      const failure = await trouble(response)
      throw new ApiError(response.status, failure.message, failure.detail)
    }

    return response
  }

  async function call<T>(path: string, init?: RequestInit): Promise<T> {
    const response = await ask(path, init)
    if (response.status === 204) return undefined as T

    return (await response.json()) as T
  }

  function post<T>(path: string, body: unknown, signal?: AbortSignal): Promise<T> {
    return call<T>(path, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(body),
      signal,
    })
  }

  /**
   * The streaming transport with this client's 401 discipline on it, which is
   * ask()'s: a token the hub will not accept is forgotten, so the app
   * converges on logged-out instead of a watch that merely says "gone" while
   * every later call fails the same way.
   */
  function streaming(): StreamTransport {
    const chosen = options.stream ?? browserStream(send)

    return (request, sink) =>
      chosen(request, {
        ...sink,
        status(code, body) {
          if (code === 401) tokens.write(undefined)
          sink.status(code, body)
        },
      })
  }

  /** What a stream carries as its credential, for a caller with no cookie jar. */
  function streamHeaders(): Record<string, string> {
    const token = tokens.read()

    return token === undefined ? {} : { authorization: `Bearer ${token}` }
  }

  function operationOutput(
    topicId: string,
    operationId: string,
    handlers: OperationOutputHandlers,
  ): OperationOutputWatch {
    return watchOperationOutput(
      streaming(),
      {
        url: `${base}/api/topics/${encodeURIComponent(topicId)}/operations/${encodeURIComponent(operationId)}/output`,
        headers: streamHeaders(),
      },
      handlers,
    )
  }

  function topicStats(topicId: string, handlers: TopicStatsHandlers): TopicStatsWatch {
    return watchTopicStats(
      streaming(),
      {
        url: `${base}/api/topics/${encodeURIComponent(topicId)}/stats`,
        headers: streamHeaders(),
      },
      handlers,
    )
  }
  function put<T>(path: string, body: unknown): Promise<T> {
    return call<T>(path, {
      method: 'PUT',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(body),
    })
  }

  return {
    origin: base,

    loggedIn: () => tokens.read() !== undefined,

    hub: () => call<Hub>('/hub'),

    authState: () => call<AuthState>('/auth/state'),

    async logIn(password) {
      const session = await post<AuthSession>('/auth/password', { password })
      tokens.write(session.token)
    },

    async logOut() {
      try {
        await post<AuthState>('/auth/logout', {})
      } finally {
        // Whatever the hub said, this browser is done with the token. A logout
        // that failed to reach an unreachable hub still has to log the operator
        // out of the tab in front of them.
        tokens.write(undefined)
      }
    },

    operationOutput,

    topicStats,

    nodes: () => call<NodeView[]>('/nodes'),

    async renameNode(nodeId, displayName) {
      await call<void>(`/nodes/${encodeURIComponent(nodeId)}`, {
        method: 'PATCH',
        body: JSON.stringify({ displayName }),
      })
    },

    nodeIcons: () => call<NodeIcon[]>('/node-icons'),

    setNodeIcon: (nodeId, icon) =>
      put<NodeIcon>(`/node-icons/${encodeURIComponent(nodeId)}`, { icon }),

    async clearNodeIcon(nodeId) {
      await call<void>(`/node-icons/${encodeURIComponent(nodeId)}`, { method: 'DELETE' })
    },

    overview: () => call<Overview>('/overview'),
    browserRequests: () => call<BrowserRequest[]>('/browser-requests'),
    handleBrowserRequest: (id) =>
      call<void>(`/browser-requests/${encodeURIComponent(id)}/handled`, { method: 'POST' }),

    mediaLink: async (request) => {
      const link = await post<MediaLinkResponse>('/media-links', request)
      return { ...link, url: new URL(link.url, `${base}/`).href }
    },

    github: () => call<GithubState>('/github'),
    gitlab: () => call<GitlabState>('/gitlab'),
    linkGitlab: (instance, token, name) => put<GitlabState>('/gitlab', { instance, token, name }),
    renameGitlab: (id, name) =>
      call<GitlabState>(`/gitlab/${id}`, {
        method: 'PATCH',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ name }),
      }),
    replaceGitlab: (id, token) => put<GitlabState>(`/gitlab/${id}`, { token }),
    checkGitlab: (id) => post<{ id: number; username: string }>(`/gitlab/${id}/check`, {}),
    unlinkGitlab: (id) => call<void>(`/gitlab/${id}`, { method: 'DELETE' }),

    linkGithub: (token, name) => put<GithubState>('/github', { token, name }),
    renameGithub: (id, name) =>
      call<GithubState>(`/github/${id}`, {
        method: 'PATCH',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ name }),
      }),
    replaceGithub: (id, token) => put<GithubState>(`/github/${id}`, { token }),
    checkGithub: (id) => post<{ login: string }>(`/github/${id}/check`, {}),
    async cancelDeviceFlow() {
      await call<void>('/github/device', { method: 'DELETE' })
    },

    startDeviceFlow: (options) => post<DeviceStart>('/github/device', options ?? {}),

    pollDeviceFlow: () => post<DevicePoll>('/github/device/poll', {}),

    async unlinkGithub(id) {
      await call<void>(`/github/${id}`, { method: 'DELETE' })
    },

    async settings() {
      const status = await call<HubSettingsStatus>('/settings')
      observeSSHRevision(status.ssh.revision)
      return status
    },
    setPreviewCap: (cap) => put<{ cap: number }>('/settings/preview-cap', { cap }),
    clearPreviewCap: () => call<void>('/settings/preview-cap', { method: 'DELETE' }),
    onSSHSettingsChanged(listener) {
      sshListeners.add(listener)
      return () => {
        sshListeners.delete(listener)
      }
    },
    google: () => call<GoogleStatus>('/google'),
    configureGoogle: (clientId, clientSecret) =>
      put<GoogleStatus>('/google/client', { clientId, clientSecret }),
    disconnectGoogle: () => call<GoogleStatus>('/google', { method: 'DELETE' }),
    startGoogle: (redirectUri, signal) =>
      post<GoogleAuthorization>('/google/authorize', { redirectUri }, signal),
    completeGoogle: (state, code) => post<GoogleStatus>('/google/complete', { state, code }),
    checkGoogle: (serviceAccount = '') =>
      post<GoogleCredentialCheck>('/google/check', { serviceAccount }),
    setRelaySettings: (rewriteHost) => put<RelaySettingsStatus>('/settings/relay', { rewriteHost }),
    openRelayLease: (topicId, request) =>
      post<RelayLeaseResult>(`/topics/${encodeURIComponent(topicId)}/relay-leases`, request),

    setSandboxLogLevel: (level) =>
      put<{ level: SandboxLogLevel }>('/settings/sandbox-log-level', { level }).then(
        ({ level: saved }) => saved,
      ),

    async clearSandboxLogLevel() {
      await call<void>('/settings/sandbox-log-level', { method: 'DELETE' })
    },

    setSandboxInstrumentation: (enabled) =>
      put<{ enabled: boolean }>('/settings/sandbox-instrumentation', { enabled }).then(
        ({ enabled: saved }) => saved,
      ),

    async importSSHKey(request) {
      await post<void>('/settings/ssh/keys', request)
      notifySSHSettingsChanged()
    },
    async deleteSSHKey(id, revision) {
      await call<void>(`/settings/ssh/keys/${encodeURIComponent(id)}`, {
        method: 'DELETE',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ revision }),
      })
      notifySSHSettingsChanged()
    },
    async setSSHSettings(revision, settings) {
      await put<void>('/settings/ssh', { revision, settings })
      notifySSHSettingsChanged()
    },
    scanSSHHost: (host) => post<SSHHostScan>('/settings/ssh/scan-host', { host }),
    fleet: () => call<FleetInventory>('/fleet'),
    mcpCatalog: () => call<MCPCatalog>('/mcp/catalog'),
    setMCPTool: (tool, level) =>
      level === undefined
        ? call<void>(`/mcp/tools/${encodeURIComponent(tool)}`, { method: 'DELETE' })
        : put<void>(`/mcp/tools/${encodeURIComponent(tool)}`, { level }),
    topicMCP: (id) => call<MCPTopicSettings>(`/topics/${encodeURIComponent(id)}/mcp`),
    setTopicMCP: (id, enabled) => put<void>(`/topics/${encodeURIComponent(id)}/mcp`, { enabled }),
    setTopicMCPTool: (id, tool, level) =>
      level === undefined
        ? call<void>(`/topics/${encodeURIComponent(id)}/mcp/tools/${encodeURIComponent(tool)}`, {
            method: 'DELETE',
          })
        : put<void>(`/topics/${encodeURIComponent(id)}/mcp/tools/${encodeURIComponent(tool)}`, {
            level,
          }),
    mcpApprovals: () => call<{ approvals: MCPApproval[] }>('/mcp/approvals'),
    decideMCPApproval: (id, decision) =>
      post<void>(`/mcp/approvals/${encodeURIComponent(id)}/decision`, { decision }),
    fleetRequests: () => call<FleetRequests>('/fleet/requests'),
    decideFleetRequest: (requestId, decision) =>
      post<void>(`/fleet/requests/${encodeURIComponent(requestId)}/decision`, { decision }),
    importFleetCredential: (request) => post<FleetInventory>('/fleet/credentials', request),
    generateFleetCredential: (request) =>
      post<FleetInventory>('/fleet/credentials/generate', request),
    renameFleetCredential: (id, request) =>
      call<FleetInventory>(`/fleet/credentials/${encodeURIComponent(id)}`, {
        method: 'PATCH',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify(request),
      }),
    deleteFleetCredential: (id, revision) =>
      call<FleetInventory>(`/fleet/credentials/${encodeURIComponent(id)}`, {
        method: 'DELETE',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ revision }),
      }),
    saveFleetMachine: (id, revision, machine) =>
      id === undefined
        ? post<FleetInventory>('/fleet/machines', { revision, machine })
        : put<FleetInventory>(`/fleet/machines/${encodeURIComponent(id)}`, { revision, machine }),
    deleteFleetMachine: (id, revision) =>
      call<FleetInventory>(`/fleet/machines/${encodeURIComponent(id)}`, {
        method: 'DELETE',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ revision }),
      }),
    topicFleet: (topicId) => call<TopicFleetShares>(`/topics/${encodeURIComponent(topicId)}/fleet`),
    shareFleetMachine: (topicId, machineId, revision, policy) =>
      put<TopicFleetShares>(
        `/topics/${encodeURIComponent(topicId)}/fleet/${encodeURIComponent(machineId)}`,
        { revision, policy },
      ),

    setRegistryCredential: (host, username, token) =>
      put<RegistryCredentialStatus>(`/settings/registries/${encodeURIComponent(host)}`, {
        username,
        token,
      }),

    async clearRegistryCredential(host) {
      await call<void>(`/settings/registries/${encodeURIComponent(host)}`, { method: 'DELETE' })
    },

    projectCredential: (repo) =>
      call<ProjectCredentialStatus>(`/project-credentials/${repoPath(repo)}`),

    setProjectCredential: (repo, token) =>
      put<ProjectCredentialStatus>(`/project-credentials/${repoPath(repo)}`, { token }),

    async clearProjectCredential(repo) {
      await call<void>(`/project-credentials/${repoPath(repo)}`, { method: 'DELETE' })
    },

    repositories: () => call<Catalog>('/repositories'),
    projects: () => call<{ projects: Project[] }>('/projects'),

    projectMoves: () => call<ProjectMovesReport>('/project-moves'),

    moveProject: (from) =>
      call<MoveProjectResponse>(`/project-moves/${repoPath(from)}`, { method: 'POST' }),

    recheckProjectMove: (from) =>
      call<ProjectMovesReport>(`/project-move-checks/${repoPath(from)}`, { method: 'POST' }),

    projectNodes: () => call<ProjectNode[]>('/project-nodes'),

    async rememberProjectNode(repo, nodeId) {
      await put<unknown>('/project-nodes', { projectId: Number(repoPath(repo)), nodeId })
    },

    projectIcons: () => call<ProjectIcon[]>('/project-icons'),

    setProjectIcon: (repo, icon) => put<ProjectIcon>(`/project-icons/${repoPath(repo)}`, { icon }),

    async clearProjectIcon(repo) {
      await call<void>(`/project-icons/${repoPath(repo)}`, { method: 'DELETE' })
    },

    projectFavorites: () => call<ProjectFavorite[]>('/project-favorites'),

    // No body: the repository in the path is the whole of the request.
    setProjectFavorite: (repo) =>
      call<ProjectFavorite>(`/project-favorites/${repoPath(repo)}`, { method: 'PUT' }),

    async clearProjectFavorite(repo) {
      await call<void>(`/project-favorites/${repoPath(repo)}`, { method: 'DELETE' })
    },

    projectDenials: (repo) => call<ProjectDenials>(`/project-denials/${repoPath(repo)}`),
    projectConfig: (repo) => call<ProjectConfig>(`/project-config/${repoPath(repo)}`),
    adhocSandboxConfig: () => call<AdhocSandboxConfig>('/adhoc-sandbox-config'),
    putAdhocSandboxConfig: (yaml, generation) =>
      put<AdhocSandboxConfig>('/adhoc-sandbox-config', { yaml, generation }),
    deleteAdhocSandboxConfig: (generation) =>
      call<AdhocSandboxConfig>('/adhoc-sandbox-config', {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ generation }),
      }),
    appendAdhocSandboxAllow: (hosts) =>
      put<AdhocSandboxConfig>('/adhoc-sandbox-config/allow', { hosts }),
    dockerCache: (projectId) => call<DockerCacheReport[]>(`/docker-cache/${repoPath(projectId)}`),
    rebuildDockerCache: (projectId, nodeId) =>
      call<void>('/docker-cache-rebuild', {
        method: 'POST',
        body: JSON.stringify({ projectId: Number(projectId), nodeId }),
      }),
    deleteDockerCache: (projectId, nodeId) =>
      call<void>('/docker-cache-delete', {
        method: 'POST',
        body: JSON.stringify({ projectId: Number(projectId), nodeId }),
      }),
    putProjectConfig: (repo, yaml, generation, dockerfile, dockerfileEnabled) =>
      put<ProjectConfig>(`/project-config/${repoPath(repo)}`, {
        yaml,
        generation,
        dockerfile,
        dockerfileEnabled,
      }),
    deleteProjectConfig: (repo, generation) =>
      call<ProjectConfig>(`/project-config/${repoPath(repo)}`, {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ generation }),
      }),
    appendProjectAllow: (repo, hosts) =>
      put<ProjectConfig>(`/project-config/${repoPath(repo)}/allow`, { hosts }),
    sandboxConfigSchema: () => call<unknown>('/sandbox-config-schema'),
    networkSilence: () => call<{ rules: string[] }>('/network-silence'),
    projectNetworkSilence: (repo) =>
      call<NetworkSilenceRules>(`/project-network-silence/${repoPath(repo)}`),
    async addNetworkSilence(rule) {
      const result = await put<{ rules: string[] }>('/network-silence', { rule })
      for (const listener of silenceListeners) listener()
      return result
    },
    async removeNetworkSilence(rule) {
      const result = await call<{ rules: string[] }>('/network-silence', {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ rule }),
      })
      for (const listener of silenceListeners) listener()
      return result
    },
    onNetworkSilenceChanged(listener) {
      silenceListeners.add(listener)
      return () => {
        silenceListeners.delete(listener)
      }
    },

    probeSandbox: (nodeId, repo, clone) =>
      post<SandboxProbe>(`/nodes/${nodeId}/sandbox-probes`, {
        projectId: Number(repoPath(repo)),
        clone,
      }),

    async forgetNode(nodeId) {
      await call<void>(`/nodes/${nodeId}`, { method: 'DELETE' })
    },

    issueEnrollmentToken: (grant = {}) => post<IssuedToken>('/enrollment-tokens', grant),

    enrollmentTokens: () => call<EnrollmentToken[]>('/enrollment-tokens'),

    setShells: (shells) => put<ShellList>('/settings/shells', shells),

    async probeNode(nodeId) {
      // What it is running, because every node has that endpoint and answering
      // it means the daemon is up, the tunnel carried the request and the
      // credential was accepted — the whole path everything else takes.
      const started = Date.now()
      try {
        await call<Health>(`/nodes/${nodeId}/health`)

        return { ok: true, ms: Date.now() - started }
      } catch (error) {
        return {
          ok: false,
          ms: Date.now() - started,
          detail: error instanceof Error ? error.message : 'no answer',
        }
      }
    },

    createTopic: async ({
      nodeId,
      name,
      projectId,
      dir,
      requestId = crypto.randomUUID(),
      vault,
      fleet,
      docker,
      claudeDesktop,
      imageTag,
      mcp,
      mcpOverrides,
    }) => {
      // Accepted (202) with its durable lifecycle beside the topic —
      // preparation is the hub's from here, not this client's.
      const created = await post<TopicCreateAccepted>('/topics', {
        requestId,
        nodeId,
        name,
        projectId,
        dir,
        docker,
        claudeDesktop,
        vault,
        fleet,
        imageTag,
        mcp,
        mcpOverrides,
      })
      return created.topic
    },

    sandboxImages: () => call<SandboxImages>('/sandbox/images'),

    topicVault: (topicId) => call<VaultStatus>(`/topics/${topicId}/vault`),
    setTopicVault: (topicId, revision, selection) =>
      put<VaultStatus>(`/topics/${topicId}/vault`, { revision, selection }),

    async renameTopic(topicId, name) {
      await call<void>(`/topics/${topicId}`, {
        method: 'PATCH',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ name }),
      })
    },

    async deleteTopic(topicId) {
      await call<void>(`/topics/${topicId}`, {
        method: 'DELETE',
      })
    },

    async acknowledgeEnding(nodeId) {
      await call<void>(`/ending/${nodeId}`, { method: 'DELETE' })
    },

    setTopicView: (nodeId, topicId, patch) =>
      put<TopicViewState>(`/topic-views/${nodeId}/${topicId}`, patch),

    topicLifecycle: async (topicId) => {
      try {
        return await call<TopicLifecycle>(`/topics/${encodeURIComponent(topicId)}/lifecycle`)
      } catch (error) {
        // Absence is represented explicitly; the caller knows whether it
        // asked about a topic it just deleted or a broken one.
        if (error instanceof ApiError && error.status === 404) return undefined
        throw error
      }
    },

    topicSandboxStorage: (topicId) =>
      call<TopicSandboxStorage>(`/topics/${encodeURIComponent(topicId)}/sandbox-storage`),
    topicClaudeDesktop: (topicId) =>
      call<TopicClaudeDesktop>(`/topics/${encodeURIComponent(topicId)}/claude-desktop`),
    setTopicClaudeDesktop: (topicId, enabled) =>
      put<void>(`/topics/${encodeURIComponent(topicId)}/claude-desktop`, { enabled }),

    retryGuestRelay: (topicId, expectedRevision) =>
      post<TopicLifecycle>(`/topics/${encodeURIComponent(topicId)}/relay/retry`, {
        expectedRevision,
      }),
    setTopicSandboxStorage: (topicId, patch) =>
      call<TopicSandboxStorage>(`/topics/${encodeURIComponent(topicId)}/sandbox-storage`, {
        method: 'PATCH',
        body: JSON.stringify(patch),
      }),
    sandboxStorageDefaults: () => call<SandboxDockerSettings>('/settings/sandbox-storage'),
    setSandboxStorageDefaults: (settings) =>
      call<SandboxDockerSettings>('/settings/sandbox-storage', {
        method: 'PATCH',
        body: JSON.stringify(settings),
      }),
    nodeStorageReserve: (nodeId) =>
      call<{ hostReserveBytes: number }>(`/nodes/${encodeURIComponent(nodeId)}/sandbox-storage`),
    setNodeStorageReserve: (nodeId, hostReserveBytes) =>
      call<{ hostReserveBytes: number }>(`/nodes/${encodeURIComponent(nodeId)}/sandbox-storage`, {
        method: 'PATCH',
        body: JSON.stringify({ hostReserveBytes }),
      }),
    deleteDockerData: (topicId, expectedRevision) =>
      post<TopicLifecycle>(`/topics/${encodeURIComponent(topicId)}/delete-docker-data`, {
        expectedRevision,
        // The dialog is the confirmation; the hub's flags let no client call
        // this by accident, so the client that showed the dialog states both.
        confirmVolumeLoss: true,
        confirmInterruption: true,
      }),
    forceStopSandbox: (topicId, expectedRevision) =>
      post<TopicLifecycle>(`/topics/${encodeURIComponent(topicId)}/force-stop`, {
        expectedRevision,
        confirmUncleanShutdown: true,
      }),
    suspendSandbox: (topicId, expectedRevision) =>
      post<TopicLifecycle>(`/topics/${encodeURIComponent(topicId)}/suspend`, { expectedRevision }),

    async resetTopic(topicId, mode, expectedRevision, imageTag) {
      await post<void>(`/topics/${topicId}/reset`, { mode, expectedRevision, imageTag })
    },

    async topicConfigDrift(topicId) {
      const drift = await call<TopicConfigDrift>(`/topics/${topicId}/config-drift`)
      // A topic without recorded SSH state may have no SSH revision metadata.
      if (drift.sshRevision !== undefined) observeSSHRevision(drift.sshRevision)
      return drift
    },
    topicDenials: (topicId) => call<TopicDenialsReport>(`/topics/${topicId}/denials`),
    topicNotices: (topicId) => call<NoticesReport>(`/topics/${topicId}/notices`),
    nodeNotices: (nodeId) => call<NoticesReport>(`/nodes/${nodeId}/notices`),
    async dismissNotice(noticeId) {
      await post<void>(`/notices/${noticeId}/dismiss`, undefined)
    },

    openTerminal: (topicId) => post<Terminal>(`/topics/${topicId}/terminals`, {}),

    async closeTerminal(topicId, terminalId, force) {
      const forced = force === true ? '?force=true' : ''
      await call<void>(`/topics/${topicId}/terminals/${terminalId}${forced}`, { method: 'DELETE' })
    },

    async terminalAttachUrl(nodeId, terminalId) {
      return await ticketed(nodeId, `terminals/${terminalId}`)
    },

    listFiles: (nodeId, root, path, topic) =>
      call<FileList>(`/nodes/${nodeId}/files?${files({ root, path, topic })}`),

    nodeFileDetails: (nodeId, root, path, topic) =>
      call<NodeFileDetails>(`/nodes/${nodeId}/file-details?${files({ root, path, topic })}`),

    async readFile(nodeId, root, path, topic) {
      const response = await ask(`/nodes/${nodeId}/files/content?${files({ root, path, topic })}`)

      return { bytes: await response.blob(), etag: fileVersion(response) }
    },

    async writeFile(nodeId, root, path, body, save, topic) {
      const query = files({ root, path, overwrite: save.overwrite, etag: save.etag, topic })
      try {
        const response = await ask(`/nodes/${nodeId}/files?${query}`, { method: 'PUT', body })

        return { kind: 'written', etag: fileVersion(response) }
      } catch (error) {
        // The one refusal that is an answer rather than a failure. The body
        // names the version the file carries now — `isStaleFile` is what says
        // the body really is that and not some other route's sentence — and
        // everything else, a 409 from an upload included, still throws.
        if (error instanceof ApiError && error.status === 412 && isStaleFile(error.detail)) {
          return { kind: 'stale', etag: error.detail.etag, message: error.message }
        }
        throw error
      }
    },

    async writeClipboardImage(nodeId, topic, image) {
      const query = new URLSearchParams({ topic: topic.id })
      const { path } = await call<{ path: string }>(
        `/nodes/${nodeId}/files/clipboard-image?${query}`,
        {
          method: 'POST',
          headers: { 'content-type': image.type },
          body: image,
        },
      )
      // Only a direct /tmp filename from the node may become terminal input.
      if (!/^\/tmp\/distributed-paste-[a-z0-9]+\.(png|jpg|gif|webp)$/.test(path))
        throw new Error('The node returned an invalid clipboard image path')
      return path
    },

    async headFile(nodeId, root, path, topic) {
      try {
        const answer = await ask(`/nodes/${nodeId}/files/head?${files({ root, path, topic })}`)

        return { tracked: true, blob: await answer.blob() }
      } catch (error: unknown) {
        if (error instanceof ApiError && error.status === 404) {
          return { tracked: false, why: error.message }
        }
        throw error
      }
    },

    async deleteFile(nodeId, root, path, recursive, topic) {
      await ask(`/nodes/${nodeId}/files?${files({ root, path, recursive, topic })}`, {
        method: 'DELETE',
      })
    },

    async moveFile(nodeId, root, path, to, overwrite, topic) {
      await ask(`/nodes/${nodeId}/files/move?${files({ root, path, to, overwrite, topic })}`, {
        method: 'POST',
      })
    },

    async createEntry(nodeId, root, path, dir, topic) {
      await ask(`/nodes/${nodeId}/files/create?${files({ root, path, dir, topic })}`, {
        method: 'POST',
      })
    },
  }

  /**
   * A repository path — `owner/name` — encoded for a URL while keeping the
   * slash the wildcard route matches on. Each segment is escaped on its own,
   * so a name with a space or a `#` in it is safe without the separator being
   * swallowed.
   */
  function repoPath(repo: string): string {
    // Caller validation: project names and upstream IDs must never address local state.
    if (!/^[1-9]\d*$/.test(repo) || !Number.isSafeInteger(Number(repo)))
      throw new Error('Project ID must be a positive integer')
    return encodeURIComponent(repo)
  }

  /**
   * The query every file route takes, encoded. The booleans go on the wire
   * only when true — absent already means false, and saying so twice is one
   * more string the node has to parse.
   */
  function files(args: {
    root: string
    path: string
    /** Where a move lands, absolute and confined to the same root as `path`. */
    to?: string
    overwrite?: boolean
    recursive?: boolean
    dir?: boolean
    /** A save's precondition, quoted as the read answered it. */
    etag?: string
    topic?: BrowsedTopic
  }): string {
    const query = new URLSearchParams({ root: args.root, path: args.path })
    if (args.to !== undefined) query.set('to', args.to)
    if (args.overwrite === true) query.set('overwrite', 'true')
    if (args.recursive === true) query.set('recursive', 'true')
    if (args.dir === true) query.set('dir', 'true')
    // An empty token is not a precondition of nothing, it is no precondition
    // at all — the node reads the two the same way, and sending it would only
    // put a bare `etag=` on the wire.
    if (args.etag !== undefined && args.etag !== '') query.set('etag', args.etag)
    if (args.topic !== undefined) query.set('topic', args.topic.id)

    return query.toString()
  }

  /** A ticketed socket URL for the hub's attach route. One ticket, one socket. */
  async function ticketed(nodeId: string, tail: string): Promise<string> {
    const pass = await post<Ticket>(`/nodes/${nodeId}/attach-ticket`, {})
    return socketUrl(nodeId, tail, pass.ticket)
  }

  function socketUrl(nodeId: string, tail: string, ticket: string): string {
    const socket = base.replace(/^http/, 'ws')

    return `${socket}/attach/${nodeId}/${tail}?ticket=${encodeURIComponent(ticket)}`
  }
}

/**
 * The daemon and the hub both answer failures with `{ error }`, so the operator
 * sees what actually went wrong. A body that is neither is still a failure, and
 * the status is all there is left to say about it.
 */
async function trouble(response: Response): Promise<{ message: string; detail: unknown }> {
  const fallback = `request failed with status ${response.status}`

  try {
    const body: unknown = await response.json()
    const said = (body as Partial<ErrorResponse>).error

    // The body is carried whether or not it had the sentence: a route that
    // answers with a document is a route whose caller wants the document, and
    // the message is only the part every caller can read.
    return { message: typeof said === 'string' ? said : fallback, detail: body }
  } catch {
    return { message: fallback, detail: undefined }
  }
}
