/**
 * What the hub daemon answers with.
 *
 * The Go structs in hubd/ are the definition; this is the app's view of them,
 * written out by hand because the app is built and shipped separately and a
 * generator between two repositories' worth of build would be a third thing to
 * maintain. Every optional field below is a Go `omitempty`, which is why it is
 * `?: string` and never `string | null`: an absent value arrives as an absent
 * key.
 *
 * Timestamps are strings throughout, in the format Go's store writes and a
 * browser's Date constructor reads.
 */

import type {
  Health,
  LifecycleState,
  OperationKind,
  OperationStatus,
  RepositorySource,
  SandboxHealth,
  SandboxLogLevel,
  ShellList,
  SSHEndpoint,
  Terminal,
  Topic,
} from './protocol.ts'

/* --------------------------------------------------------------- the hub -- */

export type FleetPolicy = 'deny' | 'approval' | 'allow'

export type FleetDecision = 'once' | 'timed' | 'topic' | 'deny'

/** Public facts of a live signing attempt; hubd filters expired and withdrawn requests. */
export interface FleetRequest {
  requestId: string
  topicId: string
  machineId: string
  nodeId: string
  machine: string
  account: string
  address: string
  port: number
  deadline: string
}

export interface FleetRequests {
  requests: FleetRequest[]
}

/** Public target configuration; access policy belongs to a topic share. */
export interface FleetMachineSettings {
  name: string
  aliases: string[]
  description: string
  endpoint: string
  port: number
  account: string
  credentialId: string
  hostKey: string
  nodeIds: string[]
}

export interface FleetMachine extends FleetMachineSettings {
  id: string
  createdAt: string
}

/** Mirrors hubd/api.FleetInventory; credentials contain public metadata only. */
export interface FleetInventory {
  revision: number
  credentials: SSHKey[]
  machines: FleetMachine[]
}

export interface TopicFleetShares {
  revision: number
  shares: { machineId: string; policy: FleetPolicy }[]
}

/**
 * The hub describing itself. Mirrors hubd/api.Hub.
 *
 * `enrollUrl` is empty when the operator never told the hub its public address,
 * and an app that shows a node command has to say so rather than invent one:
 * the address a browser reached the hub on may be a proxy's, and mean nothing
 * to a node on another machine.
 */
export interface Hub {
  enrollUrl: string
  version: string
}

/* ------------------------------------------------------------------ auth -- */

/** Mirrors hubd/store.GoogleStatus; source credentials are never returned. */
export interface GoogleStatus {
  clientId: string
  configured: boolean
  connected: boolean
  reconnectRequired: boolean
  secretsAvailable: boolean
  subject: string
  email: string
  revision: number
  updatedAt: string
  lastCheck?: {
    checkedAt: string
    serviceAccount: string
    stage: string
    error: string
  }
}

export interface GoogleAuthorization {
  url: string
  state: string
  expiresAt: string
}

export interface GoogleCredentialCheck {
  checkedAt: string
  serviceAccount: string
  expiresAt?: string
}

/** Mirrors hubd/auth.State: what the login screen needs before it draws. */
export interface AuthState {
  authenticated: boolean
}

/** Mirrors hubd/auth.Session: a login, and how long it lasts. */
export interface AuthSession {
  token: string
  /** Seconds, so an app can ask again before being refused. */
  expiresIn: number
}

/* ----------------------------------------------------------------- nodes -- */

/** Mirrors hubd/store.Node. */
interface Node {
  id: string
  /** The machine's own hostname, reported at every reconnection. */
  name: string
  /**
   * The operator's name for the machine, or empty. Everywhere the hub names a
   * node this is used when it is set; the hostname is what it falls back to.
   */
  displayName: string
  platform: string
  version: string
  /** Where this node keeps checked-out repositories. */
  projectDir: string
  /**
   * The home directory of the user the daemon runs as: where a topic about no
   * project starts, which is the one case with no repository to derive a
   * directory from. Empty for a node that has not reconnected since the hub
   * started asking.
   */
  home: string
  /** Last Sandbox log directory this node reported; empty without sandbox support. */
  sandboxLogRoot: string
  /** Last Sandbox instrumentation directory this node reported; empty when it cannot sample. */
  sandboxDiagnosticsRoot: string
  /** This node can fetch a repository it does not have yet. */
  canCheckout: boolean
  /** Presence of glab on this node; authentication is checked only during preparation. */
  canCheckoutGitlab?: boolean
  enrolledAt: string
  lastSeenAt: string
}

/**
 * Mirrors hubd/api.NodeView: a node, whether its tunnel is up, and what it says
 * about itself this second.
 *
 * `canCheckout` on the node itself is the last thing a reachable machine said.
 * For a connected one the hub asks again before answering, so it is current.
 */
export interface NodeView extends Node {
  connected: boolean
  /**
   * What the machine said about itself just now, absent for one that did not
   * answer. The type is the protocol's, because this is the node's own answer
   * passed through rather than anything the hub made up.
   */
  health?: Health
}

/** Mirrors hubd/store.NodeIcon: the picture an operator chose for a machine. */
export interface NodeIcon {
  nodeId: string
  /** A data URI; the lists draw it in an `<img>`. */
  icon: string
  updatedAt: string
}

/** Mirrors hubd/store.TokenGrant, as the browser sends it. Both are optional. */
export interface TokenGrant {
  uses?: number
  /** Seconds, because that is what a browser has to hand. */
  lifetime?: number
}

/** Mirrors hubd/store.IssuedToken. The token itself is shown exactly once. */
export interface IssuedToken {
  token: string
  expiresAt: string
  usesAllowed: number
}

/** Mirrors hubd/store.EnrollmentToken: an issued token, minus the secret. */
export interface EnrollmentToken {
  createdAt: string
  expiresAt: string
  usesAllowed: number
  uses: number
  lastUsedAt?: string
}

/* -------------------------------------------------------------- settings -- */

/** Mirrors hubd/store.LaunchSettings. */
export interface LaunchSettings {
  shells: ShellList
}

/* ------------------------------------------------------------- overview -- */

/**
 * Mirrors hubd/store.TopicView: the hub's own opinion of a topic, which the
 * node is never told about because it has none.
 */
export interface TopicViewState {
  nodeId: string
  topicId: string
  archived: boolean
  stopped: boolean
}

/**
 * What the app sends to change that opinion. An absent field means "leave this
 * alone". Stopping and archiving clear each other — the hub keeps a topic in
 * one place, so the app never has to send both. `stopped: false` is Start: it
 * restarts the sandbox of a topic that was stopped, by the operator or by idling.
 */
export interface TopicViewPatch {
  archived?: boolean
  stopped?: boolean
}

/**
 * Mirrors hubd/api.OperationSummary: the retained current-or-latest operation,
 * cut to what a fleet row says about it.
 */
export interface OperationSummary {
  id: string
  kind: OperationKind
  status: OperationStatus
  /** The coarse step it is on, in the node's own words. Absent before the first report. */
  phase?: string
}

/**
 * Mirrors hubd/api.LifecycleSummary: where a project-backed topic's environment
 * durably sits, and what is being done to it.
 */
export interface LifecycleSummary {
  state: LifecycleState
  generation: number
  /** How a client orders two answers about this topic; wall clocks do not win. */
  revision: number
  operation?: OperationSummary
}

/** The operator API request; omission inherits hubd's global Host policy. */
export interface RelayLeaseRequest {
  port: number
  scheme?: 'http' | 'https'
  rewriteHost?: boolean
}

export interface RelayLeaseResult {
  leaseId: string
  url: string
  bootstrapUrl: string
}

/** Mirrors hubd/api.TopicView: one topic on one node. */
export interface TopicView {
  projectId?: number
  health?: SandboxHealth
  nodeId: string
  nodeName: string
  topic: Topic
  /** The operator's shells open in this topic's sandbox, oldest first. Empty for an away node. */
  terminals?: Terminal[]
  archived: boolean
  /** Stopped by the operator, drawn in the stopped lane below the list. */
  stopped: boolean
  /**
   * Whether the hub is not talking to the machine this work is on. Everything
   * the hub owns about it, including deleting it, still works.
   */
  nodeAway?: boolean
  /**
   * This topic's durable environment, as a fleet row needs it. From the hub's
   * own record, so an away node still has one; absent for a topic that has no
   * record at all, which is an ad-hoc topic or one from before durable
   * lifecycle. Absence is not a state.
   *
   * The richer facts — the profile, the resolved digest, the failure evidence —
   * are on the lifecycle detail route, which the dashboard opens for the one
   * topic it has selected.
   */
  lifecycle?: LifecycleSummary
  /**
   * How many destinations this topic's sandbox has been denied, from the
   * hub's durable store (SBX-14). Absent when zero. Never auto-cleared: it
   * goes only when the topic does.
   */
  denials?: number
  /** How many open notices the topic carries — the mark on the list. Absent when zero. */
  notices?: number
}

/**
 * Mirrors hubd/api.EndingWork: a machine that has not been told about work the
 * operator deleted.
 *
 * The deletion does not wait for the machine, so this is how an operator learns
 * that a sandbox is still running somewhere on their behalf — and, when the hub
 * has given up asking, that it is going to stay that way.
 */
export interface EndingWork {
  nodeId: string
  nodeName: string
  topics: number
  gaveUp: boolean
  trouble?: string
}

/** Mirrors hubd/api.UnreachableNode: a node the hub could not ask. */
interface UnreachableNode {
  id: string
  name: string
  reason: string
}

/**
 * The topic a file request is about. The node answers from that topic's VM:
 * a project's topics share one checkout on the node, so the root alone does
 * not say whose workspace it is.
 */
export interface BrowsedTopic {
  id: string
}

/**
 * Mirrors hubd/api.Overview: active topics, then stopped and archived, each
 * newest first, and the nodes that could not be asked.
 */
export interface Overview {
  browserRequests: BrowserRequest[]
  configuration?: HubConfigurationStatus
  topics: TopicView[]
  unreachable: UnreachableNode[]
  ending: EndingWork[]
  /** Open node-level notices per node id — the light on the Nodes tab. */
  nodeNotices: Record<string, number>
}

/** Mirrors hubd/store.BrowserRequest: first-acceptance topic attribution. */
export interface BrowserRequest {
  id: string
  topicId: string
  url: string
  createdAt: string
}

/** Hub-owned accepted policy and its last observed startup inputs; no secrets. */
export interface HubConfigurationStatus {
  accepted: Record<string, string>
  desired: Record<string, string>
  differences: { key: string; accepted: string; desired: string }[]
  observedAt: string
  revision: string
}

/* -------------------------------------------------------------- notices -- */

/**
 * One thing a node wants the operator told about that failed no operation of
 * its own. Scoped to a topic or, without one, to the node itself.
 * Mirrors `hubd/api.NoticeView`.
 */
export interface NoticeView {
  id: string
  nodeId: string
  topicId?: string
  source: string
  key: string
  title: string
  detail?: string
  count: number
  firstAt: string
  lastAt: string
}

export interface NoticesReport {
  notices: NoticeView[]
}

/** Public metadata from hubd/store.GitlabLink; tokens are write-only. */
export interface GitlabLink {
  id: number
  name: string
  instance: string
  accountId: number
  login: string
  linkedAt: string
  revision: number
  present: boolean
}

/** Mirrors hubd/api.GitlabState. */
export interface GitlabState {
  linked: boolean
  connections: GitlabLink[]
}

/* --------------------------------------------------------------- github -- */

/** How an account was linked. Mirrors the constants in hubd/store. */
export type GithubKind = 'pat' | 'oauth'

export interface GithubPause {
  resource: 'core' | 'shared' | 'unknown'
  kind: 'primary' | 'secondary' | 'unknown'
  retryAt: string
  /** False means retryAt is hubd fallback pacing, not a provider reset. */
  deadlineKnown: boolean
}

/** Public connection metadata and local pauses; mirrors hubd/api.GithubConnectionState. */
export interface GithubLink {
  pauses: GithubPause[]
  id: number
  name: string
  revision: number
  present: boolean
  login: string
  /** Which way in was used, which is what makes undoing it a clear instruction. */
  kind: GithubKind
  linkedAt: string
}

/**
 * Mirrors hubd/api.GithubState. Unlinked is one of the two shapes rather than
 * an absence, because it is a state the screen renders.
 */
export interface GithubState {
  connections: GithubLink[]
  linked: boolean
  /**
   * Whether this hub has an OAuth app to authorize, which decides the tab the
   * Add connection dialog opens on and whether Authorize is enabled. False is a
   * hub with no client ID configured.
   */
  deviceFlow: boolean
}

/**
 * Mirrors hubd/api.DeviceStart: a device flow that has just begun. The device
 * code is deliberately absent — it is the half that collects the token, and it
 * never leaves the hub.
 */
export interface DeviceStart {
  userCode: string
  verificationUri: string
  /** Seconds the code is good for. */
  expiresIn: number
  /** Seconds to wait between polls. The hub enforces it either way. */
  interval: number
}

/** How a device flow is going. Mirrors hubd/api.DevicePoll. */
export interface DevicePoll {
  state: 'pending' | 'linked' | 'expired' | 'denied'
  /** Seconds to wait before asking again, which `slow_down` widens. */
  interval?: number
  /** The new state, once the flow has finished. */
  github?: GithubState
}

/** Mirrors hubd/api.Repository: a repository as a project to be worked on. */
export type Provider = 'github' | 'gitlab'

export interface ProjectDescriptor {
  provider: Provider
  instance: string
  namespace: string
  upstreamId: number | null
}

export interface Repository extends ProjectDescriptor {
  projectId: number
  source: RepositorySource | null
  /** The repository's current default branch; empty for an empty repository. */
  defaultBranch: string
  description: string
  activityAt: string | null
  private: boolean
  webUrl: string
}

export interface Project extends ProjectDescriptor {
  projectId: number
  /** The hub retains operator-owned project state, independently of discovery. */
  saved?: boolean
}

export interface CatalogError {
  rateLimit?: GithubPause
  provider: Provider
  instance: string
  connectionId: number
  name: string
  message: string
}

export interface Catalog {
  state: 'no-connections' | 'ready' | 'partial' | 'failed'
  repositories: Repository[]
  errors: CatalogError[]
}

/**
 * Mirrors hubd/api.ProjectMoveNodeView: one node's part of a move. '' is owed;
 * `kept` is a checkout of the old repository left alone, its https origin
 * carrying a credential.
 */
export interface ProjectMoveNode {
  nodeId: string
  outcome: '' | 'moved' | 'absent' | 'kept'
}

/**
 * Mirrors hubd/api.ProjectMoveView: a repository GitHub moved, as the hub found
 * it, and how far the move has got. Until `movedAt`, nothing has changed.
 */
export interface ProjectMove {
  id: number
  projectId: number
  provider: Provider
  instance: string
  from: string
  to: string
  upstreamId: number
  /** GitHub's id for the project already called `to`, when that one is another repository. */
  targetUpstreamId?: number
  /** A third project holding this repository's id: the same repository under yet another name. */
  heldBy?: number
  refused: boolean
  detectedAt: string
  movedAt?: string
  nodes: ProjectMoveNode[]
}

export interface ProjectMovesReport {
  moves: ProjectMove[]
}

export interface MoveProjectResponse extends ProjectMovesReport {
  /** The surviving local project identity after the hub applies the Move. */
  projectId: number
}

/** Mirrors hubd/store.ProjectIcon: the picture an operator chose for a project. */
export interface ProjectIcon {
  projectId: number
  /** A data URI. Nothing on either side looks inside it. */
  icon: string
  updatedAt: string
}

/**
 * Mirrors hubd/store.ProjectFavorite: a project the operator marked to keep at
 * hand. The row is the whole of it — a project is a favourite because it is in
 * the list.
 */
export interface ProjectFavorite {
  projectId: number
  /** When it was marked. */
  createdAt: string
}

/** Mirrors hubd/store.ProjectNode: where a project was last worked on. */
export interface ProjectNode {
  projectId: number
  nodeId: string
  usedAt: string
}

/** A scan of the node's current project checkout, not guest files or build provenance. */
export interface RegistryDiscovery {
  mode: 'image' | 'dockerfile' | 'combined'
  image?: string
  dockerfile?: string
  diagnostics: RegistryDiagnostic[]
}

export interface RegistryDiagnostic {
  severity: 'info' | 'warning'
  code:
    | 'static_scan'
    | 'unsupported_expansion'
    | 'unresolved_reference'
    | 'builtin_arg'
    | 'undeclared_arg'
    | 'missing_arg'
  message: string
  /** Checkout-relative source path and one-based instruction start line. */
  file?: string
  line?: number
  instruction?: string
  reference?: string
  argument?: string
  /** Present only for a warning with a known correction. */
  remediation?: string
}

/**
 * Mirrors daemon/httpapi's probe answer: whether a topic created for this
 * project on this node could be sandboxed, as things stand right now.
 */
export interface SandboxProbeAnswer {
  integrations: VaultConfig
  registryHosts: string[] | null
  /** Null when checkout/config/capability prevented discovery; never a zero-host scan. */
  registryDiscovery: RegistryDiscovery | null
  /** Whether the node can sandbox at all. */
  capable: boolean
  /** Whether the project's checkout opts in — a well-formed sandbox config. */
  eligible: boolean
  /**
   * Where that checkout lives on the node. Empty means the project is not
   * checked out there and the probe was asked not to clone it: nothing beyond
   * `capable` was looked at, and `eligible` is false for want of a config to
   * read rather than because one said no.
   */
  dir: string
  /**
   * Why this node cannot sandbox an eligible project, in the capability
   * report's words, which the dialog shows. Absent on every other answer.
   */
  reason?: string
  /**
   * The project's declared Dockerfile path, absent when it declares none. The
   * form says what creating this topic will do — build project instructions
   * through host Docker, before any Sandbox exists — only where that is what
   * it will do.
   */
  dockerfile?: string
  /**
   * Whether this node could run that build, and whether it could resolve the
   * image the project selects. Advisory: create re-reads config and capability
   * before it accepts anything, and preparation is the authority. The form
   * adapts to them and never treats them as the answer.
   *
   * Absent on a probe that had no reason to ask — a project this node cannot
   * sandbox, or one that opts out. Absence is "not asked", never "no".
   */
  build?: Capability
  image?: Capability
}

/** Mirrors protocol.Capability: one adaptive yes-or-no with its reason. */
export interface Capability {
  available: boolean
  /** Why not, in a sentence for whoever has to fix it. Absent when available. */
  reason?: string
}

/**
 * Mirrors daemon/httpapi's probe failure: which stage could not answer —
 * checkout clone, config read or parse, or Sandbox capability — and why. It
 * arrives with a 200: the route worked, and the failure is the dialog's to
 * render inline.
 */
export interface SandboxProbeFailure {
  stage: string
  error: string
}

/** What a probe comes back as: an answer, or the stage that failed. */
export type SandboxProbe = SandboxProbeAnswer | { failure: SandboxProbeFailure }

/** Project declarations from vault/config.go. A declaration is not an approval. */
export interface VaultIAMBinding {
  role: string
  project?: string
  location?: string
  repository?: string
  bucket?: string
}

export interface VaultIdentity {
  serviceAccount: string
  defaultProject: string
}

export interface VaultGCPIdentity extends VaultIdentity {
  create: boolean
  bindings: VaultIAMBinding[] | null
}

export interface VaultProfile {
  gcp: VaultGCPIdentity
  network: { allow: string[] | null }
  terraform: { output: string }
}

export interface VaultRegistry {
  host: string
  gcp: VaultGCPIdentity
  /** The mapping also authorizes the guest's own Docker pulls from this host. */
  guest: boolean
  terraform: { output: string }
}

export interface VaultConfig {
  profiles: Record<string, VaultProfile> | null
  registries: VaultRegistry[] | null
  /**
   * Declared minted values, mirroring vault.Config.Secrets. Their hosts are the
   * project's `secrets.allow` entry, carried on the declaration because an
   * approval pins the destinations it was granted for.
   */
  secrets: VaultSecret[] | null
}

/**
 * One approved injection, mirroring vault.SecretSelection: a `secrets.allow`
 * value the hub mints rather than reads from a source file.
 */
export interface VaultSecret {
  name: string
  gcp: VaultGCPIdentity
  hosts: string[]
}

/**
 * Complete pinned approval, mirroring vault.Selection. Enabled is the GCP auth
 * master switch: it gates the profiles and the injections under it, never the
 * registries.
 */
export interface VaultSelection {
  enabled: boolean
  profiles: { name: string; profile: VaultProfile }[]
  registries: VaultRegistry[]
  secrets: VaultSecret[]
}

/** Runtime facts from vault.Grant; provisioning declarations have no authority here. */
export interface VaultGrant {
  id: string
  kind: 'agent' | 'build' | 'secret'
  name?: string
  host?: string
  gcp: VaultIdentity
  network: { allow: string[] | null }
  /** Build grants only: the approval reaches the guest, not just the node. */
  guest?: boolean
  retired: boolean
  issuedUntil?: string
}

export interface VaultStatus {
  revision: number
  accessEpoch: number
  enabled: boolean
  archived: boolean
  networkPending: boolean
  grants: VaultGrant[] | null
}

/**
 * Mirrors hubd/api.TopicConfigDriftResponse: whether a sandboxed topic has a
 * recorded configuration to compare, and whether repository/configuration or
 * applied SSH configuration differs from the current state. An unrecorded
 * sandbox also needs preparation to establish its baseline. Nothing reloads
 * automatically; the operator chooses Restart or Destroy & recreate.
 */
export interface TopicConfigDrift {
  configError?: string
  recorded: boolean
  changed: boolean
  buildChanged: boolean
  buildKnown: boolean
  runtimeChanged: boolean
  /** Present when hubd has an SSH revision to report. */
  sshRevision?: number
  /** Present only for a recorded SSH application, never a guessed snapshot. */
  appliedSSHRevision?: number
}

export interface NetworkSilenceMatch {
  rule: string
  source: 'global' | 'project'
}

export interface NetworkSilenceSnapshot {
  topicId: string
  nodeId: string
  rules: string[]
  error?: string
}

export interface NetworkSilenceRules {
  global: string[]
  projects: NetworkSilenceSnapshot[]
}

/**
 * Mirrors hubd/api.TopicDenialView: one durably recorded destination.
 * Silence is independent of policy state. `port` is empty for ICMP.
 */
export interface TopicDenial {
  silenceMatches?: NetworkSilenceMatch[]
  silenceRule?: string
  batchAllow?: string
  direction: string
  protocol: string
  peerKind: string
  peer: string
  port: string
  hostname: string
  count: number
  firstSeen: string
  lastSeen: string
  /** `claude-desktop-off`: a Claude Desktop host, closed by the topic's switch. */
  state:
    | 'denied'
    | 'pending-restart'
    | 'rule-active'
    | 'denied-again'
    | 'claude-desktop-off'
    | 'unavailable'
  allow?: string
  reason?: string
  /** The known-domain groups the destination belongs to. */
  known?: string[]
}

/** Mirrors hubd/api.TopicDenialsResponse: a topic's denials, freshest first. */
export interface TopicDenialsReport {
  denials: TopicDenial[]
  saturation?: TopicDenialSaturation
  policyAvailable: boolean
  changesPending: boolean
  currentGeneration?: number
  appliedGeneration?: number
}

/** The runtime could not identify every denied destination after this time. */
export interface TopicDenialSaturation {
  count: number
  lastSeen: string
}

/**
 * Mirrors hubd/api.ProjectDenialView: one destination the project's topics were
 * blocked from reaching, partitioned by silence before summing across nodes.
 * `packets` and `topics` are the totals in this bucket.
 */
export interface ProjectDenial {
  silenceMatches?: NetworkSilenceMatch[]
  silenceRule?: string
  batchAllow?: string
  direction: string
  protocol: string
  peerKind: string
  peer: string
  port: string
  hostname: string
  packets: number
  topics: number
  firstSeen: string
  lastSeen: string
  allow?: string
  reason?: string
  /** The known-domain groups the destination belongs to. */
  known?: string[]
}

/** Mirrors hubd/api.ProjectDenialsResponse: a project's denials, freshest first. */
export interface ProjectDenials {
  destinations: ProjectDenial[]
}

/* ------------------------------------------------------------- settings -- */

/**
 * The hub's sandboxed-topics settings, as the operator sees them. Mirrors
 * hubd/api.HubSettingsStatus. Every field is status — what is set and what can
 * be said about it — and never a secret.
 */
export interface HubSettingsStatus {
  relay: RelaySettingsStatus
  github: GithubConnection
  ssh: SSHSettingsStatus
  /** Every stored pull credential's exact host and username — never a token. */
  registries: RegistryCredentialStatus[]
  sandboxLogLevel: SandboxLogLevel
  /** Whole-file preview limit in bytes, for host and sandbox files. */
  previewCap: number
  /** Whether nodes sample their sandboxes' host-side resource usage. */
  sandboxInstrumentation: boolean
  /** The terminal launch configuration the hub applies. */
  launch: LaunchSettings
}

/** Mirrors hubd/api.RelaySettingsStatus. Availability is deployment configuration. */
export interface RelaySettingsStatus {
  enabled: boolean
  rewriteHost: boolean
  /** The configured relay's scheme and authority; absent when Relay is not configured. */
  origin?: string
}

/**
 * The account-wide GitHub link, reduced to what settings shows. Mirrors
 * hubd/api.GithubConnection; the full link lives in GithubState.
 */
export interface GithubConnection {
  connected: boolean
  logins: string[]
}

/** Public SSH identity metadata. Private material is accepted only by import. */
export interface SSHKey {
  id: string
  label: string
  algorithm: string
  fingerprint: string
  publicKey: string
  createdAt: string
}

/** Restart-applied configuration, written atomically at an expected revision. */
export interface SSHSettings {
  authenticationKeyId: string
  signingKeyId: string
  committerName: string
  committerEmail: string
  additionalKnownHosts: string
}

export type SSHRegistration = 'registered' | 'not-registered' | 'unknown'

/** Mirrors the public SSH snapshot and independent GitHub registration facts. */
export interface SSHSettingsStatus extends SSHSettings {
  project?: ProjectDescriptor
  source?: RepositorySource
  repositoryEndpoint?: SSHEndpoint
  revision: number
  keys: SSHKey[]
  knownHosts: string
  registration: Record<string, { authentication: SSHRegistration; signing: SSHRegistration }>
}

/**
 * What an SSH endpoint offered when the hub dialled it, as known_hosts
 * lines with their fingerprints. Mirrors hubd/api scanSSHHost's answer;
 * nothing is stored by the scan.
 */
export interface SSHHostScan {
  host: string
  keys: { type: string; fingerprint: string; line: string }[]
}

/** Write-only import; neither field containing secret material belongs in settings status. */
export interface SSHKeyImport {
  revision: number
  label: string
  privateKey: string
  passphrase: string
}

/**
 * Non-secret status for one registry host's pull identity. Mirrors
 * hubd/store.RegistryCredentialStatus.
 */
export interface RegistryCredentialStatus {
  host: string
  username: string
}

/**
 * What the operator sees about a repository's token: whether one is stored and,
 * if so, what validating it found. Mirrors hubd/api.ProjectCredentialStatus,
 * which embeds hubd/store.ProjectCredentialMeta. Never the token.
 */
export interface ProjectCredentialStatus {
  projectId: number
  present: boolean
  repo: string
  login: string
  /** The last four characters of the token, to tell one stored token apart from another. */
  last4: string
  /**
   * Which sort of personal access token this is, or empty for one saved before
   * the hub recorded its kind — the absence of an answer rather than a third
   * sort, guarded by the database, which cannot be re-probed because the token
   * never comes back out. It stays empty until the token is replaced.
   */
  kind: '' | 'classic' | 'fine-grained' | 'gitlab'
  read: boolean
  write: boolean
  pr: boolean
  /** When GitHub says the token stops working, or empty when it did not say. */
  expiry: string
  /** Whether GitHub accepted the token when it was saved. */
  valid: boolean
  updatedAt: string
}

/* --------------------------------------------------------------- attach -- */

/** Mirrors hubd/api.Ticket: a pass, good once, for one node's attach socket. */
export interface Ticket {
  ticket: string
  /** Seconds, so an app that sits on one asks again rather than watch it fail. */
  expiresIn: number
}

export type {
  NodeSandboxStorage,
  SandboxDockerSettings,
  SandboxStorageCapacities,
  SandboxStorageObservation,
  TopicSandboxStorage,
} from './protocol'
export interface ProjectConfig {
  yaml: string
  dockerfile: string
  dockerfileEnabled: boolean
  generation: number
  present: boolean
}

export interface AdhocSandboxConfig {
  yaml: string
  generation: number
  present: boolean
}

export interface MediaLinkRequest {
  nodeId: string
  topic?: string
  root?: string
  path: string
  disposition: 'inline' | 'attachment'
}

export interface MediaLinkResponse {
  url: string
  expiresAt: string
}
