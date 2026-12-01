// Package protocol defines the wire contract between the node daemon and the
// hub.
//
// The TypeScript mirror lives in web/src/api/protocol.ts. The two are maintained by
// hand and must change in the same commit; golden_test.go writes canonical JSON
// samples that the hub's test suite validates against, so a divergence fails
// the build rather than surfacing at runtime.
package protocol

import (
	"time"
)

// InputFrameMost bounds one client→node message on an attach socket —
// keystrokes, pastes, control frames. It is a memory cap per frame rather than
// a protocol limit, enforced at both ends that read the client: the node's
// attach handler and the hub relaying toward it, so a frame the node would
// refuse is never buffered whole by the hub first. Output toward the client is
// not bounded — a snapshot of a busy screen is one message of whatever size the
// screen renders to.
const InputFrameMost = 1 << 20

// Harness identifies a coding agent a sandbox image provides.
type Harness string

const (
	HarnessClaudeCode Harness = "claude-code"
	HarnessOpenCode   Harness = "opencode"
)

// Valid reports whether h is a harness this protocol knows. An image declares
// its harnesses itself, so the hub checks rather than trusts the declaration.
func (h Harness) Valid() bool {
	switch h {
	case HarnessClaudeCode, HarnessOpenCode:
		return true
	}

	return false
}

// Topic is one piece of work: a project checkout or an ad-hoc sandbox.
type Topic struct {
	ID   string `json:"id"`
	Name string `json:"name"`

	// Repo is the GitHub repository this topic is about, as "owner/name", or
	// empty for an ad-hoc topic.
	//
	// The hub's, like the name beside it: which repository a piece of work is
	// about is a fact about the work, and the machine it runs on has no use for
	// it — a node is told a directory.
	Repo string `json:"repo"`

	// Dir is where this topic's work starts, on its node: a checkout under the
	// node's project directory, or its home for a topic about no project.
	//
	// A starting point and nothing more: nothing reconciles it with where the
	// topic's terminals work, and a topic whose work has moved to another
	// checkout has not gone wrong.
	Dir string `json:"dir"`

	CreatedAt time.Time `json:"createdAt"`
}

// TitleMost is the longest terminal title this daemon will record.
//
// A title is a tab label, and what arrives here is whatever a program on the
// other end of a PTY wrote in an OSC sequence — a string this daemon did not
// choose and cannot vouch for. Long enough for the `user@host:~/some/deep/path`
// that most prompts set, short enough that a program having a bad day cannot
// put a paragraph in the tab bar.
const TitleMost = 128

// Terminal is an operator's login shell inside a topic's sandbox.
//
// It is never persisted: a terminal lives exactly as long
// as its PTY. Closing its tab ends it, and so do Stop, Restart, Destroy &
// recreate and deleting its topic, and stopping the node.
type Terminal struct {
	ID string `json:"id"`

	// TopicID is the topic whose sandbox the shell runs in.
	TopicID string `json:"topicId"`

	// Title is what the program inside it last called itself, through OSC 0 or
	// OSC 2 — the same sequence that names a tab in any other terminal.
	//
	// Reported, never invented. Empty until the shell says: a bare `sh` sets no title at all,
	// and the app shows the shell's own name until something does.
	Title string `json:"title"`

	CreatedAt time.Time `json:"createdAt"`
}

// ShellCommand is the shell a terminal actually launched: the executable the
// node resolved and the exact arguments it ran with.
type ShellCommand struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
}

// ShellKind names one entry of the hub's terminal shell list. The predefined
// kinds are bare program names resolved on the PATH of whoever opens the
// terminal in the topic's guest, and run as login shells. ShellCustom is the operator's own program: several
// paths, tried in order, with one argument list.
type ShellKind string

const (
	ShellBash   ShellKind = "bash"
	ShellZsh    ShellKind = "zsh"
	ShellFish   ShellKind = "fish"
	ShellNu     ShellKind = "nu"
	ShellSh     ShellKind = "sh"
	ShellCustom ShellKind = "custom"
)

// ShellKinds is every kind, in the order a fresh hub lists them.
func ShellKinds() []ShellKind {
	return []ShellKind{ShellFish, ShellZsh, ShellBash, ShellNu, ShellCustom, ShellSh}
}

// ShellEntry is one row of the shell list. Paths and Args are set only on
// ShellCustom; a predefined kind resolves its own name and runs with -l.
type ShellEntry struct {
	Kind    ShellKind `json:"kind"`
	Enabled bool      `json:"enabled"`
	Paths   []string  `json:"paths,omitempty"`
	Args    []string  `json:"args,omitempty"`
}

// ShellList is the hub's ordered terminal shell setting. The first enabled
// entry that resolves runs. ShellSh is always last and enabled: it is the
// POSIX floor every host and every guest image carries.
type ShellList struct {
	Entries []ShellEntry `json:"entries"`
}

// DefaultShellList is a fresh hub's list: fish, zsh and bash on, nu and the
// custom entry off, sh last.
func DefaultShellList() ShellList {
	var list ShellList
	for _, kind := range ShellKinds() {
		list.Entries = append(list.Entries, ShellEntry{
			Kind:    kind,
			Enabled: kind != ShellNu && kind != ShellCustom,
		})
	}
	return list
}

// TerminalOpenCommand is the hub's complete instruction to open an ephemeral
// operator terminal in a topic's ready sandbox. GuestEnv is the hub-owned guest
// environment, the relay addresses; the node composes the topic's declared
// environment from its own preparation.
type TerminalOpenCommand struct {
	TopicID  string            `json:"topicId"`
	Shells   ShellList         `json:"shells"`
	GuestEnv map[string]string `json:"guestEnv,omitempty"`
}

// TerminalCreationResult reports the terminal and the shell launch the node
// actually selected. It is live process metadata and is never persisted.
type TerminalCreationResult struct {
	ID        string         `json:"id"`
	TopicID   string         `json:"topicId"`
	CreatedAt time.Time      `json:"createdAt"`
	Launch    TerminalLaunch `json:"launch"`
}

type TerminalLaunch struct {
	Shell ShellCommand `json:"shell"`
	Path  string       `json:"path"`
}

// CommandMost is the longest command line this daemon will report for a process
// running under a terminal.
//
// A command line is whatever was exec'd, and nothing bounds it but ARG_MAX. It
// is carried so an operator can tell one process from another before deciding
// to kill it, and a line this long stopped helping with that some way back.
const CommandMost = 200

// TerminalProcess is one process running under a terminal's shell.
//
// Reported only when the answer to a question is a list of them — what closing
// a terminal would kill, or what outlived the attempt. Nothing polls this:
// reading it costs a walk of the machine's whole process table.
type TerminalProcess struct {
	PID  int `json:"pid"`
	PPID int `json:"ppid"`

	// Command is the command line, cut to CommandMost. `node` names nothing an
	// operator can act on; `node .../vite --host` names the dev server they
	// meant to leave running.
	Command string `json:"command"`
}

// TerminalTroubleKind says why closing a terminal did not simply happen.
type TerminalTroubleKind string

const (
	// TerminalBusy is the guard: the shell has processes under it and nothing
	// has been signalled. Answered to a close that did not ask to force one.
	TerminalBusy TerminalTroubleKind = "busy"

	// TerminalUnsignalled is a kill that never ran. The process table could not
	// be read, so nothing was signalled and the tree is as it was — which is
	// worth saying plainly, because it is the one failure here worth trying
	// again.
	TerminalUnsignalled TerminalTroubleKind = "unsignalled"

	// TerminalSurvivors is a kill that ran and left something behind. These
	// processes are no longer attached to anything this daemon holds, so either
	// the operator is given their ids or nobody has them.
	TerminalSurvivors TerminalTroubleKind = "survivors"
)

// TerminalTrouble is the body of a close that stopped short.
//
// It carries ErrorResponse's field as well as its own, so a client that only
// knows how to read the sentence still reads it. The status says how bad it was
// — 409 for the guard, 500 for a close that tried and failed — and Kind says
// which of the three this is, because two of them are 500s and they ask the
// operator for different things.
type TerminalTrouble struct {
	Error string              `json:"error"`
	Kind  TerminalTroubleKind `json:"kind"`

	// Processes is what would have been killed, or what survived being killed.
	// Empty for TerminalUnsignalled, where the tree was never read.
	Processes []TerminalProcess `json:"processes"`
}

// Inventory is what a node has on it, asked rather than remembered.
//
// The hub learns all of this once at enrollment, and every answer here can
// change while the daemon runs: somebody installs opencode, somebody logs `gh`
// into a different account, somebody uninstalls the harness a topic was about
// to use. A picker drawn from what a machine had when it last restarted is a
// picker that offers what is not there and hides what is.
type Inventory struct {
	GitLabCheckout CheckoutTool `json:"gitlabCheckout"`

	// Checkout is how, and whether, this node can fetch a repository.
	Checkout CheckoutTool `json:"checkout"`

	// SandboxLogRoot is the node's directory containing one directory of
	// runtime logs per sandbox, which outlives the sandbox. Empty on a node
	// without sandbox support.
	SandboxLogRoot string `json:"sandboxLogRoot"`

	// SandboxDiagnosticsRoot is the node's own directory containing one
	// directory of instrumentation samples per sandbox. Empty on a node that
	// cannot sample sandboxes.
	SandboxDiagnosticsRoot string `json:"sandboxDiagnosticsRoot"`
}

// SandboxDiagnostics is what the hub tells a node to record about a sandbox,
// applied when the sandbox next starts or resets.
type SandboxDiagnostics struct {
	// LogLevel is the runtime's log verbosity.
	LogLevel SandboxLogLevel `json:"logLevel"`
	// Instrumentation is whether the node samples the sandbox's host-side
	// resource usage and records its preparation phases.
	Instrumentation bool `json:"instrumentation"`
}

// SandboxLogLevel is the diagnostic verbosity applied when a sandbox next
// boots. Off still retains network-policy denial warnings.
type SandboxLogLevel string

const (
	SandboxLogOff   SandboxLogLevel = "off"
	SandboxLogError SandboxLogLevel = "error"
	SandboxLogWarn  SandboxLogLevel = "warn"
	SandboxLogInfo  SandboxLogLevel = "info"
	SandboxLogDebug SandboxLogLevel = "debug"
	SandboxLogTrace SandboxLogLevel = "trace"
)

// Valid reports whether the value is one of the levels this release supports.
func (l SandboxLogLevel) Valid() bool {
	switch l {
	case SandboxLogOff, SandboxLogError, SandboxLogWarn, SandboxLogInfo, SandboxLogDebug, SandboxLogTrace:
		return true
	default:
		return false
	}
}

// CheckoutTool describes the program a node fetches repositories with.
type CheckoutTool struct {
	// Command is the argv the operator configured, joined for reading. Empty on
	// a node told to fetch nothing.
	Command string `json:"command"`

	// Present is whether the first word of it is on the PATH.
	//
	// Which account it is logged in as would be worth knowing — a clone can
	// fail on a repository the operator can plainly see, because the hub is
	// linked to one account and the machine's `gh` to another — and it is not
	// here on purpose. The only way to ask is to run the program, and this
	// argv is the operator's, configured to clone: `gh repo clone <repo>
	// <dir>`. Handing it arguments it was never given is not a question, it is
	// a guess about a program this node did not write. The browser suite's
	// stub `gh` proved the point by turning one such guess into a directory it
	// created in the working tree.
	Present bool `json:"present"`
}

// Health is whether a node can do the job it exists for, as opposed to whether
// it answers.
//
// A daemon that is up and connected is not the same as a daemon that can
// prepare a topic: the directory it was told to keep projects in may not exist, may
// belong to somebody else, or may be on a filesystem that has run out. Each of
// those fails at the moment an operator clicks, on a machine they are not
// looking at, and each of them is knowable before the click.
type Health struct {
	// ProjectDir is where this node was told to keep checked-out repositories.
	// Empty means nobody told it, which is not an error and is why Writable is
	// false rather than an explanation.
	ProjectDir string `json:"projectDir"`

	// Writable is whether a file could actually be created in it, just now.
	// Tried rather than inferred: permission bits say nothing about a read-only
	// mount, a full disk, or a directory that is really a file.
	Writable bool `json:"writable"`

	// Trouble says what went wrong when Writable is false, in a sentence meant
	// for whoever has to fix it. Empty when there is nothing wrong.
	Trouble string `json:"trouble"`

	// FreeBytes is what is left on the filesystem the project directory is on,
	// or zero when there is no directory to ask about.
	FreeBytes uint64 `json:"freeBytes"`

	// StartedAt is when this daemon came up, which is how an operator tells a
	// node that has been quietly restarting from one that has not.
	StartedAt time.Time `json:"startedAt"`

	// Sandbox is whether this node could sandbox a topic, checked now like
	// everything else here — with one honest exception: the sandbox manager
	// is wired at startup, so a runtime provisioned while the daemon runs
	// reports unhealthy with the restart named, not ready.
	Sandbox SandboxCapability `json:"sandbox"`

	// SandboxDisk is what this node's sandbox storage weighs — SBX-17's
	// pressure figures, reported beside FreeBytes so an operator sees VM
	// disk growth before it becomes destructive.
	SandboxDisk SandboxDisk `json:"sandboxDisk"`
}

// SandboxDisk is a node's sandbox storage accounting: what its topic
// snapshots and VM volumes hold, in integer bytes.
//
// Known separates "nothing to report" from a real zero: a node without a
// provisioned sandbox runtime has no storage and reports Known false, and
// the UI shows nothing rather than a misleading zero. A node whose
// collection failed reports Known true with Trouble set and the counts
// untrusted — shown as unknown, never as zero usage (SBX-17).
type SandboxDisk struct {
	Known bool `json:"known"`

	// Trouble says why the figures could not be collected, in a sentence
	// for whoever has to fix it. Empty when the counts below are real.
	Trouble string `json:"trouble"`

	// SnapshotBytes is what the runtime's topic snapshots hold on disk.
	SnapshotBytes uint64 `json:"snapshotBytes"`

	// VolumeBytes is what the runtime's sandbox volumes — the live VM
	// disks — hold on disk.
	VolumeBytes uint64 `json:"volumeBytes"`
}

// SandboxCapability is one node's answer to "could a topic be sandboxed
// here", split the way an operator needs it split.
//
// Supported is about the build and the platform — false means no action on
// this machine changes the answer. Healthy is about the machine right now:
// usable virtualization and a provisioned runtime. There is no reduced mode
// between the two: a node that cannot sandbox says so, with the reason, and
// can run no topic.
type SandboxCapability struct {
	Supported bool `json:"supported"`
	Healthy   bool `json:"healthy"`

	// Reason says why Healthy is false, in a sentence for whoever has to fix
	// it — or accept it, when Supported is false too. Empty when healthy.
	Reason string `json:"reason"`
}

// FileEntry is one name in a directory, as GET /files lists it.
type FileEntry struct {
	Name string `json:"name"`

	// Dir is whether descending into this entry would find a directory. For a
	// symlink it is answered about the target, so a linked directory can be
	// expanded like a real one; a broken link is not a directory.
	Dir bool `json:"dir"`

	// Size and ModTime are the entry's own — a symlink's, not its target's.
	Size    int64     `json:"size"`
	ModTime time.Time `json:"modTime"`

	Symlink bool `json:"symlink"`

	// Ignored is whether git ignores this entry, so the UI can grey it out.
	// Always false outside a git work tree, and false again when git cannot
	// answer — a listing never fails over its decoration.
	Ignored bool `json:"ignored"`

	// Status is what git says about this entry, empty when it is clean, when
	// the entry is outside a work tree, and again when git cannot answer. A
	// directory carries the strongest status in its subtree, so a change
	// buried deep shows on the folder that holds it.
	Status FileStatus `json:"status,omitempty"`
}

// FileStatus is what git says about one entry of a listing. Staged and
// unstaged are deliberately collapsed and a rename reads as a change: the
// file browser observes git, it does not stage or commit.
type FileStatus string

const (
	// FileModified is an entry git tracks and that differs from what it has
	// — in the index, in the work tree, or both — including a renamed one.
	FileModified FileStatus = "modified"

	// FileAdded is an entry added to the index and not yet in a commit.
	FileAdded FileStatus = "added"

	// FileUntracked is an entry git has never been told about, and does not
	// ignore.
	FileUntracked FileStatus = "untracked"

	// FileConflicted is an entry left unmerged by a merge that stopped.
	FileConflicted FileStatus = "conflicted"
)

// FileList is the answer to GET /files: one directory, sorted by name.
type FileList struct {
	Entries []FileEntry `json:"entries"`

	// Truncated says the directory holds more entries than the listing cap,
	// and what is here is only the first of them — something the UI says on
	// screen rather than presenting a slice as everything there is.
	Truncated bool `json:"truncated"`
}

// TopicDenials is the whole of what a node knows about one topic's blocked
// egress: which destinations the sandbox's firewall denied, and how hard.
//
// The node reads the forked runtime's deny events off the sandbox log stream,
// sums them per destination, and reports the running total here — not a delta.
// The hub keeps the latest per topic, so a report is a fresh picture of the
// topic's denials, replacing the last, and an empty Hosts means the node has
// nothing to show (it never means "the denials were cleared" on its own).
type TopicDenials struct {
	// TopicID is the topic the denials belong to. It does
	// not come from the stream — the stream identifies the node, and one node
	// runs many topics — so it travels in the body.
	TopicID string `json:"topicId"`

	// Hosts is one entry per denied destination, each carrying the summed
	// count. Order is not meaningful.
	Hosts []DeniedHost `json:"hosts"`

	// Saturation records denials the runtime could not attribute because its
	// bounded destination limiter was full. Nil means it has not saturated in
	// this daemon run.
	Saturation *DenialSaturation `json:"saturation,omitempty"`
}

// DenialSaturation is the runtime's explicit warning that its bounded
// destination ledger was full. Count is denied packets with no safe
// destination identity, so they are never represented as a DeniedHost.
type DenialSaturation struct {
	Count    int       `json:"count"`
	LastSeen time.Time `json:"lastSeen"`
}

// EffectiveSandboxConfig is the hub-composed, validated configuration stamped
// on commands that prepare or enter a sandbox. YAML is canonical, with catalog
// defaults applied; the node executes it without merging or validating layers.
type EffectiveSandboxConfig struct {
	Dockerfile        *SandboxDockerfile `json:"dockerfile,omitempty"`
	YAML              []byte             `json:"yaml"`
	RuntimeConfigHash string             `json:"runtimeConfigHash"`
	FileHash          string             `json:"fileHash"`
	HubGeneration     int64              `json:"hubGeneration"`
	HubAllow          []string           `json:"hubAllow"`
}

// MaxSandboxCommandBytes bounds JSON commands containing effective configuration.
const MaxSandboxCommandBytes = 2 << 20

// SandboxDockerfile supplies a recipe at a logical build-context destination.
type SandboxDockerfile struct {
	Path  string `json:"path"`
	Bytes []byte `json:"bytes"`
}

// SandboxFile is the node's answer to GET /topics/{id}/sandbox-file?dir=.
// Bytes are raw checkout bytes (base64 in JSON), not decoded configuration.
// Absent files have Present false; the hub owns interpretation and hashing.
type SandboxFile struct {
	Present         bool   `json:"present"`
	Bytes           []byte `json:"bytes"`
	HeadCommit      string `json:"headCommit"`
	LocallyModified bool   `json:"locallyModified"`
}

// TopicProvenance is the hub-stamped configuration a successful sandbox
// preparation applied, reported by the node with the host checkout's HEAD.
type TopicProvenance struct {
	TopicID           string `json:"topicId"`
	RuntimeConfigHash string `json:"runtimeConfigHash"`
	HostCommit        string `json:"hostCommit"`
}

// TopicNetworkApplied is the hub allow set a successful Sandbox preparation
// applied. The node records it beside the prepared disk and reports it to the hub.
type TopicNetworkApplied struct {
	TopicID string `json:"topicId"`
	// EnvironmentGeneration fences Fleet boot facts independently of the hub's
	// network-overlay generation below. The physical prepared identity supplies it.
	EnvironmentGeneration uint64 `json:"environmentGeneration"`
	// Generation is HubGeneration; the generation JSON key is retained for the
	// prepared mark on disk so a node can recover its last applied allow set.
	Generation int64     `json:"generation"`
	AppliedAt  time.Time `json:"appliedAt"`
	Allow      []string  `json:"allow"`
	// FleetAllow is the exact boot-applied Fleet TCP egress set. Nil means an
	// installed pre-Fleet VM has no proven snapshot; discovery must not invent one.
	FleetAllow []string `json:"fleetAllow"`
}

// Notice is one thing a node wants an operator told about that failed no
// operation of its own: an unavailable SSH agent, a login the node cannot
// broker, a build that went wrong beside a topic that
// kept running. It is scoped to the topic when the node knows one, else to the
// node itself when the topic id is empty — and it is not a delta: the same Key from the same scope
// replaces the last report, so a condition that recurs is one notice with a
// count, never a pile.
//
// Cleared says the condition stopped holding as far as the node can tell — the
// environment loaded, the grant was served — and closes the notice with that
// Key. The hub closes notices of its own accord too, on a topic's restart and
// a node's reconnection; the node never has to remember
// what it reported.
type Notice struct {
	// Source is the part of the node that speaks: "oauth", "ssh-agent".
	Source string `json:"source"`
	// Key names the condition within its source, stable across occurrences:
	// "unavailable", "grant-unavailable:anthropic".
	Key     string `json:"key"`
	TopicID string `json:"topicId,omitempty"`
	// Title is the one line the bar shows; Detail is the machine's own words
	// under it, and may be empty.
	Title   string    `json:"title"`
	Detail  string    `json:"detail,omitempty"`
	At      time.Time `json:"at"`
	Cleared bool      `json:"cleared,omitempty"`
}

// TopicResetCommand is the hub's instruction to rebuild a sandboxed topic's
// VM. The node answers it accepted or refused at once; completion is observed
// through the topic's preparation, which reruns the same phased state machine
// a first creation does and which the create dialog already watches.
//
// Mode is "hard" — destroy the VM and its snapshots, then prepare afresh from
// image, clone and setup — or "soft": stop, snapshot, and boot a fresh VM from
// that snapshot with the project's current configuration, the disk and its
// conversations intact.
//
// Dir travels on the command because the node cannot know it: it keeps no
// topic record, and a preparation restored after a restart carries no
// checkout.
type TopicResetCommand struct {
	Project  ProjectDescriptor `json:"project"`
	Source   *RepositorySource `json:"source,omitempty"`
	Relay    *RelayAuthority   `json:"relay,omitempty"`
	RelayTLS *RelayGuestTLS    `json:"relayTls,omitempty"`
	// TopicID is the topic whose VM is rebuilt, in the body for the reason
	// every topic-scoped message carries it: the tunnel identifies the node.
	TopicID    string `json:"topicId"`
	Generation uint64 `json:"generation"`

	// Mode is the reset the operator asked for: "hard" or "soft".
	Mode string `json:"mode"`

	// Dir is the topic's host checkout directory, from the hub's topic row.
	Dir                    string                  `json:"dir"`
	EffectiveSandboxConfig *EffectiveSandboxConfig `json:"effectiveSandboxConfig,omitempty"`

	// Cleanup is the exact old-generation manifest a hard reset removes before
	// creating Generation. Every category is empty for soft reset; the object
	// itself is always on the wire.
	Cleanup TopicResources `json:"cleanup"`

	// ImageTag is the combined default image version the rebuilt VM boots,
	// from the hub's topic row. A soft reset carries none: it boots the
	// snapshot of the disk it kept, from the image that disk was built from.
	ImageTag string `json:"imageTag,omitempty"`

	// MCP is the topic's MCP setting, from the lifecycle command this reset
	// runs. The rebuilt guest's harness configuration registers the hub MCP
	// server exactly when it is true.
	MCP bool `json:"mcp"`

	// ClaudeDesktop is the topic's Claude Desktop switch, from the lifecycle
	// command this reset runs. The rebuilt VM's network policy opens the
	// catalog's claude-desktop hosts exactly when it is true.
	ClaudeDesktop bool `json:"claudeDesktop"`
}

// DeniedHost is one destination a topic's sandbox was blocked from reaching,
// with the total number of packets denied toward it and when the last was
// seen.
type DeniedHost struct {
	// Direction is the traffic direction the policy denied, such as egress.
	Direction string `json:"direction"`

	// Protocol is the network protocol the runtime observed, such as tcp.
	Protocol string `json:"protocol"`

	// PeerKind says how the runtime identified Peer, such as address or domain.
	PeerKind string `json:"peerKind"`

	// Peer is the raw destination the firewall reported. Hostname separately
	// carries any DNS name the runtime proved for it.
	Peer string `json:"peer"`

	// Port is the destination port, as a string because the runtime reports it
	// as one and an empty string is a denial with no port (an ICMP deny).
	Port string `json:"port"`

	// Hostname is the DNS name the runtime associated with an address, when it
	// could prove one. Empty means the denial carried no hostname evidence.
	Hostname string `json:"hostname"`

	// Count is the total denied packets toward this destination, summed from
	// the runtime's own per-line `denials` counts — never a count of log
	// lines. A single flushed window can account for many packets in one line.
	Count int `json:"count"`

	// LastSeen is when the node last observed a denial toward this
	// destination.
	LastSeen time.Time `json:"lastSeen"`
}

// ErrorResponse is the body of every failed request. The status code says what
// kind of failure it was; this says what actually went wrong, in words meant
// for the operator reading them in the hub.
type ErrorResponse struct {
	Error string `json:"error"`
}

// StaleFile is the body of a 412 from the file routes: a save that named the
// version of the file it meant to replace, and named one that is no longer
// there.
//
// It carries ErrorResponse's field as well as its own, so a client that only
// knows how to read the sentence still reads it. ETag is what the file
// carries now — empty when nothing is there at all — quoted exactly as the
// ETag header on a read spells it, so the two places a client can learn a
// version from are one value it hands back verbatim.
type StaleFile struct {
	Error string `json:"error"`
	ETag  string `json:"etag"`
}

// Enrollment
//
// A node dials the hub; the hub never dials a node. The node presents a secret
// in the Authorization header of the dial — an enrollment token the first time,
// the credential it was issued after that — and then describes itself. The hub
// answers with the node's identity, and from that point the socket carries
// nothing but tunnel frames.

// EnrollRequest is the node's first message on the enrollment socket. It is
// what the operator sees in the hub before the node has done anything.
type EnrollRequest struct {
	// InstanceID identifies this daemon process across reconnects. A restart
	// gets a new value because its in-memory command reservations are gone.
	InstanceID string `json:"instanceId"`

	// Name is the node's own name for itself, usually its hostname.
	Name string `json:"name"`

	// Platform is what the node runs on, as GOOS/GOARCH.
	Platform string `json:"platform"`

	// Version is the daemon build.
	Version string `json:"version"`

	// ProjectDir is where this node keeps checked-out repositories. The working
	// directory for a project is a directory inside it, so the hub can fill one
	// in without asking the operator to type a path.
	ProjectDir string `json:"projectDir"`

	// Home is the home directory of the user this daemon runs as.
	//
	// It is where a topic about no project starts, which is the one case with
	// no repository to derive a directory from. The hub cannot guess it: it is
	// a different path on every machine and on every operating system, and a
	// wrong guess is a topic that fails to prepare after the click.
	Home string `json:"home"`

	// CanCheckout says this node can fetch a repository it does not have yet.
	// A node without the checkout command installed still runs topics in
	// projects that are already on it; what it cannot do is promise a new one.
	CanCheckout bool `json:"canCheckout"`

	// Token is the bearer token this node's API expects. The hub is the only
	// client that ever holds it, and it is told rather than configured: the
	// node generates a fresh one at every start, and nothing else on the
	// machine has to be kept in step with it.
	//
	// It travels the enrollment socket, which is the same socket every request
	// it authenticates will travel. It is never persisted and never leaves the
	// hub's process.
	Token string `json:"token"`
}

// EnrollResponse is the hub's answer. The credential is what the node presents
// on every later reconnection, so the enrollment token is needed exactly once.
type EnrollResponse struct {
	NodeID     string `json:"nodeId"`
	Credential string `json:"credential"`
}

// Attach frames
//
// The attach WebSocket mixes two kinds of message, chosen by WebSocket opcode
// rather than by an envelope field:
//
//   - Binary messages are raw terminal bytes. Server to client they are PTY
//     output; client to server they are keystrokes. Terminal traffic is the hot
//     path, so it pays no encoding overhead at all.
//   - Text messages are JSON control frames, defined below. They are rare.
//
// Every control frame carries a "type" so a reader can dispatch before knowing
// which struct to decode into.

// FrameType discriminates a JSON control frame.
type FrameType string

const (
	// FrameSnapshot is sent by the server as the first frame after attach. It
	// carries the authoritative screen, so a client never renders a blank
	// terminal while waiting for the harness to redraw.
	FrameSnapshot FrameType = "snapshot"
	// FrameExit is sent by the server when the harness process ends.
	FrameExit FrameType = "exit"
	// FrameResize is sent by the client to propose a terminal size and broadcast
	// by the server to mark where that size takes effect.
	FrameResize FrameType = "resize"
)

// SnapshotFrame carries the authoritative screen as an ANSI reconstruction that
// can be written straight into a fresh terminal emulator.
type SnapshotFrame struct {
	Type FrameType `json:"type"`
	Data string    `json:"data"`
	Cols int       `json:"cols"`
	Rows int       `json:"rows"`
}

// ExitFrame reports that the harness process ended.
type ExitFrame struct {
	Type FrameType `json:"type"`
	Code int       `json:"code"`
}

// ResizeFrame sets the terminal size. A client sends one first. The server
// broadcasts every applied size in order with terminal output, including after
// each opening snapshot. A server frame carries an authoritative repaint after
// reflow because xterm crops rows when resized. The last viewer to send one wins
// because there is one screen.
type ResizeFrame struct {
	Type FrameType `json:"type"`
	Cols int       `json:"cols"`
	Rows int       `json:"rows"`
	Data string    `json:"data"`
}

// --- Topic lifecycle ---
//
// The durable-lifecycle wire contract (ARCHITECTURE.md, "Topic
// lifecycle"): what the hub stores and serves, what it commands a node to do,
// and the three report classes a node answers with. The hub is the only
// durable authority; a node report is evidence, ordered and fenced, never an
// instruction the hub obeys blindly.

// LifecycleState is where a project-backed topic's environment durably sits.
// A topic with no lifecycle record — ad-hoc, or from before durable lifecycle
// — has no state at all; there is no "unreconciled" value on the wire.
type LifecycleState string

const (
	LifecyclePreparing LifecycleState = "preparing"
	LifecycleReady     LifecycleState = "ready"
	LifecycleStopped   LifecycleState = "stopped"
	LifecycleFailed    LifecycleState = "failed"
)

// OperationKind is what a lifecycle operation was asked to do. The interface
// says Restart and Destroy & recreate; the wire keeps these.
type OperationKind string

const (
	OperationPrepare          OperationKind = "prepare"
	OperationRestart          OperationKind = "restart"
	OperationSuspend          OperationKind = "suspend"
	OperationActivate         OperationKind = "activate"
	OperationDeleteDockerData OperationKind = "delete-docker-data"
	OperationForceStop        OperationKind = "force-stop"
	OperationRearmRelay       OperationKind = "rearm-relay"
	OperationRecreate         OperationKind = "recreate"
)

// OperationStatus is how far the retained operation got.
type OperationStatus string

const (
	OperationAccepted  OperationStatus = "accepted"
	OperationRunning   OperationStatus = "running"
	OperationSucceeded OperationStatus = "succeeded"
	OperationFailed    OperationStatus = "failed"
)

// FailureCategory is one of the four a terminal record stores. Transport
// keeps intent pending, conflict refuses an intent and cleanup belongs to the
// cleanup errand, so none of the three travels as a lifecycle failure.
type FailureCategory string

const (
	FailureValidation     FailureCategory = "validation"
	FailurePlacement      FailureCategory = "placement"
	FailureConfiguration  FailureCategory = "configuration"
	FailureInfrastructure FailureCategory = "infrastructure"
)

// LifecycleFailure is terminal evidence: why an operation or a reconciliation
// ended badly. Structured facts for the client to derive actions from — the
// backend never sends UI prose, and output bytes are never failure evidence.
type LifecycleFailure struct {
	Category  FailureCategory `json:"category"`
	Code      string          `json:"code"`
	Message   string          `json:"message"`
	Phase     string          `json:"phase,omitempty"`
	Retryable bool            `json:"retryable"`
	At        time.Time       `json:"at"`
	// Generation and ReportSeq pin the failure to the work it is about, so a
	// stale failure cannot be read against a recreated environment.
	Generation uint64 `json:"generation"`
	ReportSeq  uint64 `json:"reportSeq,omitempty"`
}

// The coarse phases an operation reports, in the wire's own words. The node
// writes one of these onto every progress report and the hub stores it on the
// operation, so a client that never watched the work happen still draws the
// step it stopped at from a durable record.
//
// The VM package reports finer phases — the numbered setup command, signing,
// the VM's own stop and boot — and each side folds those onto one of these:
// `coarsePhase` in `daemon/node/sandbox.go` for what the node reports,
// `coarseOf` in `web/src/screens/operation-progress.tsx` for what the app
// draws. A restart fills nothing in, since the disk already holds the clone and
// the setup, which is why it walks its own steps.
//
// Both sides own these strings, and the operation-phases golden is what stops
// one side renaming a step alone: a rename that did not reach the app used to
// leave every operation drawn at the step before its last for the whole run.
const (
	// PhasePreparingImage is the image being fetched or built before any VM
	// exists: the pull of a project's or the default image into the runtime's
	// cache, or a project Dockerfile's build through host Docker. Most of a
	// first topic's wait, which is why it is a step of its own rather than a
	// detail under the boot.
	PhasePreparingImage   = "preparing the image"
	PhaseCreatingVM       = "creating the VM"
	PhaseCloning          = "cloning"
	PhaseRunningSetup     = "running setup"
	PhaseUpdatingCheckout = "updating the checkout"
	PhaseReadingConfig    = "reading the configuration"
	PhaseRestartingVM     = "restarting the VM"
)

// OperationPhases is the coarse step list an operation of each kind walks, in
// the order it walks them. A recreate walks a prepare's: it builds the same
// environment from nothing. Finer phases — the numbered setup command, the VM
// package's own stop and boot — travel as the operation's phase as well and are
// folded onto one of these by whoever draws the list.
type OperationPhases struct {
	Prepare []string `json:"prepare"`
	Restart []string `json:"restart"`
}

// CoarsePhases is that step list. A function rather than a package variable so
// that no caller can edit the contract out from under another.
func CoarsePhases() OperationPhases {
	return OperationPhases{
		Prepare: []string{PhasePreparingImage, PhaseCreatingVM, PhaseCloning, PhaseRunningSetup},
		Restart: []string{PhaseUpdatingCheckout, PhaseReadingConfig, PhaseRestartingVM},
	}
}

// LifecycleOperation is the retained current-or-latest operation. There is no
// history route: a terminal record is replaced when the next legal intent is
// accepted.
type LifecycleOperation struct {
	ID   string        `json:"id"`
	Kind OperationKind `json:"kind"`
	// Origin is the state the operation left. Empty on the initial prepare.
	Origin     LifecycleState    `json:"origin,omitempty"`
	Status     OperationStatus   `json:"status"`
	Generation uint64            `json:"generation"`
	Phase      string            `json:"phase,omitempty"`
	Failure    *LifecycleFailure `json:"failure,omitempty"`
	// Warnings are what the operation is proceeding despite, for whoever has
	// to fix the project. Never a failure, and never a value a source held.
	Warnings []string `json:"warnings,omitempty"`
}

// The combined default sandbox image, split so that nothing composes a moving
// reference: the repository is where every managed sandbox image lives, and the
// tag is per topic — chosen by the hub at creation, stored on the topic row and
// carried on every lifecycle command.
const (
	// SandboxImageRepository is the GitHub Container Registry repository
	// holding the combined default image. The package is private, so the
	// operator's exact-host ghcr.io credential from Hub Settings is what
	// reaches it.
	SandboxImageRepository = "ghcr.io/svenandbits/distributed-sandbox"
	// SandboxImageFloor is the oldest image version this release will boot: the
	// first one published without a bundled agent (ADR 0062). It moves when the
	// image's contract does, together with the node's contract check.
	SandboxImageFloor = "3.0.0"
)

// SandboxImages is the hub's answer about which combined default image versions
// an operator may pin a topic to: every plain X.Y.Z tag in the repository at or
// above SandboxImageFloor, newest first, and which of them `latest` currently
// resolves to.
type SandboxImages struct {
	// Current is the version whose manifest digest equals the `latest` tag's.
	Current string `json:"current"`
	// Versions is every selectable version, sorted descending by semver.
	Versions []string `json:"versions"`
}

// ExecutionProfile is what a sandboxed topic runs in. Harnesses is what the
// project image declares it installs; omitted means none. Image carries the
// evaluated reference; Dockerfile is the build recipe path. Expressions never
// cross the wire.
type ExecutionProfile struct {
	Image      string    `json:"image,omitempty"`
	Dockerfile string    `json:"dockerfile,omitempty"`
	Harnesses  []Harness `json:"harnesses,omitempty"`
}

// RelayAuthority is the browser-facing relay the hub armed for a boot.
type RelayAuthority struct {
	Authority string `json:"authority"`
	Scheme    string `json:"scheme"`
}

// RelayLeaseDeclaration is a port in the hub-composed sandbox configuration.
// Env names never carry values; only the hub constructs public URLs.
type RelayLeaseDeclaration struct {
	Key       string   `json:"key"`
	Subdomain string   `json:"subdomain"`
	Port      int      `json:"port"`
	Address   string   `json:"address,omitempty"`
	Env       []string `json:"env,omitempty"`
}

// RelayLeaseBoot is the non-secret part of a declaration sent to a node.
type RelayLeaseBoot struct {
	Key       string `json:"key"`
	Subdomain string `json:"subdomain"`
	Port      int    `json:"port"`
	Address   string `json:"address,omitempty"`
}

// TopicLifecycle is one topic's durable lifecycle as a client reads it.
// Snapshots are ordered by Revision and nothing else; wall clocks do not win.
type TopicLifecycle struct {
	TopicID    string         `json:"topicId"`
	State      LifecycleState `json:"state"`
	Generation uint64         `json:"generation"`
	Revision   uint64         `json:"revision"`
	// Digest is the resolved image digest of the last Sandbox preparation.
	Digest string `json:"digest,omitempty"`
	// ImageTag is the exact combined-default-image version this sandboxed topic
	// is pinned to, under SandboxImageRepository. Every topic carries one from
	// creation. It is what boots when the
	// project declares no image and no build, and the pin a Destroy & recreate
	// keeps.
	ImageTag string `json:"imageTag,omitempty"`
	// BaseVersion is the guest's own distributed-sbx base version, from
	// /etc/distributed-sandbox/base-version, read at the last preparation.
	// Empty when the boot ran no managed contract — the script that reads it —
	// or when no preparation has reported one.
	//
	// Last preparation is exact rather than stale: the image cannot change
	// without one, which is why a reconnect report carries no base version
	// even though it carries a digest.
	BaseVersion string              `json:"baseVersion,omitempty"`
	Profile     ExecutionProfile    `json:"profile"`
	Operation   *LifecycleOperation `json:"operation,omitempty"`
	// Failure is operation-free evidence from reconciliation or autonomous
	// reports; an operation's own failure travels on the operation.
	Failure *LifecycleFailure `json:"failure,omitempty"`
}

// TopicCreateAccepted is the public 202 for a project-backed create: the
// durable topic and its lifecycle at revision 1, with the initial prepare
// accepted. Node delivery is detached and cannot delay or change this body.
type TopicCreateAccepted struct {
	Topic     Topic          `json:"topic"`
	Lifecycle TopicLifecycle `json:"lifecycle"`
}

// LifecycleCommand is the hub's internal POST to a node: do this operation,
// with hub-assigned identity. The node makes it idempotent by topic and
// operation id — the hub delivers at least once, so repeats must be safe.
type LifecycleCommand struct {
	Project ProjectDescriptor `json:"project"`
	// RelayTLS is transient delivery material, never part of a pinned command.
	RelayTLS *RelayGuestTLS `json:"relayTls,omitempty"`
	// Revision fences obsolete filing commands within an environment generation.
	Revision               uint64                  `json:"revision"`
	TopicID                string                  `json:"topicId"`
	OperationID            string                  `json:"operationId"`
	Kind                   OperationKind           `json:"kind"`
	Generation             uint64                  `json:"generation"`
	Profile                ExecutionProfile        `json:"profile"`
	EffectiveSandboxConfig *EffectiveSandboxConfig `json:"effectiveSandboxConfig,omitempty"`
	Relay                  *RelayAuthority         `json:"relay,omitempty"`
	RelayLeases            []RelayLeaseBoot        `json:"relayLeases,omitempty"`
	// Repo is the owner/name identity the checkout must belong to. Host
	// preparation proves Dir against it instead of trusting a path alone.
	Repo string `json:"repo"`
	// Dir is the project checkout the operation prepares.
	Dir string `json:"dir"`
	// Source is public provider metadata pinned with a preparing operation.
	Source *RepositorySource `json:"source,omitempty"`
	// ProfileHash pins the project/profile the command was issued against, so
	// the node's acceptance can tell a config that changed underneath it.
	ProfileHash string `json:"profileHash"`
	// Cleanup is exact custody to remove: old execution resources on recreate,
	// working storage on suspend, both Docker disks on explicit purge. Prepare,
	// restart, activate and force-stop have empty manifests.
	Cleanup        TopicResources         `json:"cleanup"`
	SandboxStorage *SandboxStorageCommand `json:"sandboxStorage,omitempty"`
	// ImageTag is the combined default image version this topic is pinned to,
	// from the hub's topic row. The node composes
	// SandboxImageRepository + ":" + ImageTag and boots exactly that when the
	// project declares no image and no build. Every command for a sandboxed
	// topic carries it; an empty one is refused.
	ImageTag string `json:"imageTag,omitempty"`

	// MCP is the topic's MCP setting, stamped by the hub on a sandboxed
	// prepare, restart and recreate. The node registers the hub MCP server in
	// the guest-wide harness configuration when it is true and removes it when
	// it is false.
	MCP bool `json:"mcp"`

	// ClaudeDesktop is the topic's Claude Desktop switch, stamped by the hub on
	// a sandboxed prepare, restart and recreate. The node opens the catalog's
	// claude-desktop hosts in the VM's network policy when it is true, as
	// ordinary egress with no credential.
	ClaudeDesktop bool `json:"claudeDesktop"`
}

// LifecycleCommandAccepted is the node's own 202: the command is durably
// held, and preparation may outlive this request.
type LifecycleCommandAccepted struct {
	TopicID     string `json:"topicId"`
	OperationID string `json:"operationId"`
}

// LifecycleProgressReport is the node pushing progress on the active
// operation: durable phase and status facts, never output bytes. Applied only
// when topic, operation, generation and daemon instance match and Seq
// strictly increases; a reused Seq with the same payload is idempotent and
// with a different one is a protocol conflict.
type LifecycleProgressReport struct {
	RelayProxy         *RelayProxyStatus `json:"relayProxy,omitempty"`
	RelayLeafExpiresAt string            `json:"relayLeafExpiresAt,omitempty"`
	TopicID            string            `json:"topicId"`
	OperationID        string            `json:"operationId"`
	Generation         uint64            `json:"generation"`
	Daemon             string            `json:"daemon"`
	Seq                uint64            `json:"seq"`
	Status             OperationStatus   `json:"status"`
	Phase              string            `json:"phase,omitempty"`
	Failure            *LifecycleFailure `json:"failure,omitempty"`
	// Retained is a failed restart's evidence of what provably survived —
	// ready or stopped — which the hub restores instead of failing the topic.
	Retained LifecycleState `json:"retained,omitempty"`
	// Digest is the resolved image digest, on the report that resolved it.
	Digest string `json:"digest,omitempty"`
	// BaseVersion is the guest's own base version, from
	// /etc/distributed-sandbox/base-version, printed by the managed contract
	// script this boot ran. Absent — a boot with no managed storage runs no
	// contract script — leaves the hub's record alone.
	BaseVersion string `json:"baseVersion,omitempty"`
	// Profile is the execution profile the preparation was built from, as the
	// project declared it — on the success report, so the hub's durable copy
	// is what later commands read. Never on progress or failure.
	Profile *ExecutionProfile `json:"profile,omitempty"`
	// Cleanup proves a recreate removed the exact older-generation manifest
	// carried by its command. It appears only on terminal recreate success.
	Cleanup *CleanupAck `json:"cleanup,omitempty"`
	// Warnings are durable operator-facing facts the operation is finishing
	// despite: things the node chose not to do, named so somebody can fix the
	// project. They are not failures and never change a status. Each is one
	// sentence, and carries no value a source held — only names.
	Warnings []string `json:"warnings,omitempty"`
	// SandboxStorage is the node's latest disk observation, when it has one.
	SandboxStorage *SandboxStorageObservation `json:"sandboxStorage,omitempty"`
}

// LifecycleEvidence is what a reconnect inventory snapshot proved about a
// topic's environment.
type LifecycleEvidence string

const (
	// LifecycleEvidenceReady is a running VM plus matching prepared record.
	LifecycleEvidenceReady LifecycleEvidence = "ready"
	// LifecycleEvidenceStopped is a matching prepared record and no running
	// VM: the disk is a snapshot, a stopped VM, or both.
	LifecycleEvidenceStopped LifecycleEvidence = "stopped"
	// LifecycleEvidenceContradictory is named evidence proving neither usable
	// form.
	LifecycleEvidenceContradictory LifecycleEvidence = "contradictory"
	// LifecycleEvidenceNone is no named resources at all, which establishes
	// nothing and changes nothing.
	LifecycleEvidenceNone LifecycleEvidence = "none"
	// LifecycleEvidenceLegacy is a named legacy VM, snapshot or prepared mark:
	// proof that some preparation once finished, and of nothing else.
	LifecycleEvidenceLegacy LifecycleEvidence = "legacy"
)

// LifecycleReconcileReport is the hub-requested inventory snapshot a node
// answers on reconnect. It may complete an operation interrupted by daemon
// loss (OperationID with a terminal Outcome), establish state for a topic
// with no record, or contradict established state — and it never creates
// work.
type LifecycleReconcileReport struct {
	RelayProxy         *RelayProxyStatus `json:"relayProxy,omitempty"`
	RelayLeafExpiresAt string            `json:"relayLeafExpiresAt,omitempty"`
	TopicID            string            `json:"topicId"`
	Daemon             string            `json:"daemon"`
	Seq                uint64            `json:"seq"`
	// OperationID is the node's persisted acceptance or last-applied
	// operation id, when either exists.
	OperationID string            `json:"operationId,omitempty"`
	Outcome     OperationStatus   `json:"outcome,omitempty"`
	Failure     *LifecycleFailure `json:"failure,omitempty"`
	Retained    LifecycleState    `json:"retained,omitempty"`
	Digest      string            `json:"digest,omitempty"`
	Cleanup     *CleanupAck       `json:"cleanup,omitempty"`
	Evidence    LifecycleEvidence `json:"evidence"`
	Generation  uint64            `json:"generation"`
	// SandboxStorage is the node's latest disk observation, when it has one.
	SandboxStorage *SandboxStorageObservation `json:"sandboxStorage,omitempty"`
}

// LifecycleQuery is the hub's reconnect question: the project-backed topics
// it holds on a node, each with what the node needs in hand to look. The hub
// asks because it is the durable authority reconciling its record against the
// machine; the node volunteers nothing on its own.
type LifecycleQuery struct {
	Topics []LifecycleTopicQuery `json:"topics"`
}

// LifecycleTopicQuery is one topic to look at.
type LifecycleTopicQuery struct {
	Project           ProjectDescriptor `json:"project"`
	InspectRelayProxy bool              `json:"inspectRelayProxy,omitempty"`
	TopicID           string            `json:"topicId"`
	// Generation binds reconnect metadata to the environment the hub owns.
	Generation             uint64                  `json:"generation"`
	EffectiveSandboxConfig *EffectiveSandboxConfig `json:"effectiveSandboxConfig,omitempty"`
	// ExpectedBootOperationID binds a pinned boot stamp to successful node custody.
	ExpectedBootOperationID string `json:"expectedBootOperationId,omitempty"`
	// Repo and Dir identify the project's host checkout the VM is prepared from.
	Repo   string            `json:"repo,omitempty"`
	Dir    string            `json:"dir,omitempty"`
	Source *RepositorySource `json:"source,omitempty"`
}

// LifecycleInventory is the node's answer: one snapshot per topic it can say
// something about. A topic whose work is in flight under this very daemon is
// deliberately absent — progress reports own it.
type LifecycleInventory struct {
	Reports []LifecycleReconcileReport `json:"reports"`
}

// LifecycleIdleStopReport is autonomous evidence that the idle sweep stopped
// a topic's VM: it may move only a Sandbox ready to stopped, and is ordered
// by the reporting daemon's own state sequence. ObservedOperationID binds the
// evidence to the terminal operation whose ready environment was archived.
type LifecycleIdleStopReport struct {
	TopicID             string `json:"topicId"`
	Daemon              string `json:"daemon"`
	Seq                 uint64 `json:"seq"`
	Generation          uint64 `json:"generation"`
	ObservedOperationID string `json:"observedOperationId"`
}

// OutputEventKind is what one operation-output event carries.
type OutputEventKind string

const (
	// OutputLine carries one committed logical line. It replaces the
	// transient line a preceding replace left, when there is one, and
	// appends otherwise.
	OutputLine OutputEventKind = "line"
	// OutputReplace carries a carriage-return update: the one transient
	// current line, upserted — a progress bar redrawing itself, not a new
	// row.
	OutputReplace OutputEventKind = "replace"
	// OutputReset says the retained tail no longer reaches the client's
	// Last-Event-ID — the sequence was overwritten, evicted or never
	// existed — so the client redraws from the complete view that follows.
	// Unnumbered: it is a control event, not a line.
	OutputReset OutputEventKind = "reset"
	// OutputEnd says the operation has ended and the stream is complete:
	// what a client needs to tell a finished operation from a dropped
	// connection, which it would otherwise reconnect to forever. Unnumbered.
	OutputEnd OutputEventKind = "end"
)

// OperationOutputEvent is one SSE event on the operation-output stream: a
// line-sequenced tail of preparation and build diagnostics, relayed by the
// hub without persistence. Seq is the event id reconnects resume from; it
// is per operation and never compared across two.
type OperationOutputEvent struct {
	OperationID string          `json:"operationId"`
	Seq         uint64          `json:"seq,omitempty"`
	Kind        OutputEventKind `json:"kind"`
	Line        string          `json:"line,omitempty"`
	// Truncated marks a line whose head was cut to fit the retained tail:
	// what is here is its final valid UTF-8 suffix.
	Truncated bool `json:"truncated,omitempty"`
	// Earliest and HighWater are a reset's bearings: the lowest sequence
	// still represented in the view that follows, and the highest assigned.
	Earliest  uint64 `json:"earliest,omitempty"`
	HighWater uint64 `json:"highWater,omitempty"`
}

// TopicResources names exact resource identities by cleanup category. What an
// operation intends to create, and what cleanup is told to delete — never a
// topic prefix.
type TopicResources struct {
	DockerWorking []string `json:"dockerWorking,omitempty"`
	DockerVolumes []string `json:"dockerVolumes,omitempty"`
	// Terminals names a topic's terminals. The hub keeps no record of
	// terminals, so it fills this only with leftovers a node reported.
	Terminals []string `json:"terminals,omitempty"`
	VMs       []string `json:"vms,omitempty"`
	Snapshots []string `json:"snapshots,omitempty"`
	Prepared  []string `json:"prepared,omitempty"`
	Output    []string `json:"output,omitempty"`
	Signing   []string `json:"signing,omitempty"`
	Sentinels []string `json:"sentinels,omitempty"`
	Minted    []string `json:"minted,omitempty"`
}

// CleanupCommand asks a node to remove a deleted topic's exact resources.
// Accepting it first persists a generation-bearing deletion fence: no
// topic-scoped side effect may begin after it, and late commands are stale.
type CleanupCommand struct {
	TopicID     string         `json:"topicId"`
	OperationID string         `json:"operationId"`
	Generation  uint64         `json:"generation"`
	Resources   TopicResources `json:"resources"`
}

// ProjectMoveCommand tells a node that a provider moved a repository. The node
// retargets only a checkout of FromProject to the validated ToProject endpoints:
// a checkout of some other repository in the same directory is not this
// project's, and not the hub's to repoint.
type ProjectMoveCommand struct {
	// Dirs are retained checkout roots held by topics on this node. They are
	// checked in addition to the old canonical path; no directory is relocated.
	Dirs        []string          `json:"dirs"`
	FromProject ProjectDescriptor `json:"fromProject"`
	ToProject   ProjectDescriptor `json:"toProject"`
	// Source is the provider's current destination. Retargeting must keep an
	// origin on its approved endpoint, not merely match an owner/name string.
	Source RepositorySource `json:"source"`
}

// ProjectMoveOutcome is what a node did with a ProjectMoveCommand.
type ProjectMoveOutcome string

const (
	// ProjectMoveMoved is a checkout whose origin names To now, whether this
	// command changed it or it already did.
	ProjectMoveMoved ProjectMoveOutcome = "moved"
	// ProjectMoveAbsent is a node with no checkout of the repository: none
	// in the directory, or one whose origin names another repository or
	// nothing.
	ProjectMoveAbsent ProjectMoveOutcome = "absent"
	// ProjectMoveKept is a checkout of the old repository left as it is: its
	// origin is an http(s) URL with a credential in it, which the command
	// line that repoints it would expose.
	ProjectMoveKept ProjectMoveOutcome = "kept"
)

// ProjectMoveResult is a node's answer to a ProjectMoveCommand.
type ProjectMoveResult struct {
	Outcome ProjectMoveOutcome `json:"outcome"`
}

// CleanupOutcome is one category's result.
type CleanupOutcome string

const (
	CleanupRemoved CleanupOutcome = "removed"
	CleanupAbsent  CleanupOutcome = "absent"
	CleanupFailed  CleanupOutcome = "failed"
)

// CleanupResult is what happened to one category. A failure names what is
// left, so an abandoned errand's alert can say more than "unknown".
type CleanupResult struct {
	Outcome   CleanupOutcome `json:"outcome"`
	Code      string         `json:"code,omitempty"`
	Message   string         `json:"message,omitempty"`
	Leftovers []string       `json:"leftovers,omitempty"`
}

// CleanupAck is the node's acknowledgement, one typed result per category.
// Cleanup is complete only when every category is removed or absent; an
// old-generation acknowledgement is stale and completes nothing.
type CleanupAck struct {
	DockerWorking CleanupResult `json:"dockerWorking"`
	DockerVolumes CleanupResult `json:"dockerVolumes"`
	TopicID       string        `json:"topicId"`
	OperationID   string        `json:"operationId"`
	Generation    uint64        `json:"generation"`
	CompletedAt   time.Time     `json:"completedAt"`
	Terminals     CleanupResult `json:"terminals"`
	VMs           CleanupResult `json:"vms"`
	Snapshots     CleanupResult `json:"snapshots"`
	Prepared      CleanupResult `json:"prepared"`
	Output        CleanupResult `json:"output"`
	Signing       CleanupResult `json:"signing"`
	Sentinels     CleanupResult `json:"sentinels"`
	Minted        CleanupResult `json:"minted"`
}

// Capability is one adaptive yes-or-no with its reason — the shape the create
// preflight's build and image answers share.
//
// It has no TypeScript protocol mirror. The node sends it in its REST reply;
// hubd serves it through the sandbox probe route. The browser reads the
// hand-written shape in web/src/api/types.ts.
// It lives here because daemon/node and daemon/httpapi both need the shape,
// and httpapi imports node, so the two cannot share it anywhere else without
// a cycle.
type Capability struct {
	Available bool `json:"available"`
	// Reason says why not, in a sentence for whoever has to fix it. Empty
	// when available.
	Reason string `json:"reason,omitempty"`
}

// TopicStats is one reading of what a topic is doing right now: the whole of
// it, sent as one event every couple of seconds on the node's stats stream and
// relayed by the hub. Nothing is cumulative and nothing is a delta the reader
// has to apply — a snapshot replaces its predecessor, so a client that missed
// one has missed nothing but a moment.
//
// The topic is its whole VM — every process
// and every listening socket in the guest — because the VM is the topic and a
// container's published port or a daemon nothing started as a child is as much
// the topic's as its shell is.
type TopicStats struct {
	// At is when the sample the numbers come from was taken, on the machine
	// that took it.
	At time.Time `json:"at"`

	// CPU is the topic's share of its machine over the interval since the
	// previous sample, in percent of the guest VM. A topic pinning one core of
	// four reads 25.
	CPU float64 `json:"cpu"`

	Memory TopicMemory `json:"memory"`

	// Processes is what is running, in no particular order. The reader sorts.
	Processes []TopicProcess `json:"processes"`

	// Ports is every TCP socket the topic is listening on. Listening only:
	// an established connection is not something an operator can point a
	// browser at, which is what this list is for.
	Ports []TopicPort `json:"ports"`
}

// TopicMemory is a topic's memory in bytes.
type TopicMemory struct {
	// Resident is the sum of the resident set sizes of the topic's processes.
	// It overcounts: a page shared by two processes is counted twice, and a
	// process's own binary is counted against it as well as against every
	// other copy running. "Resident" rather than "used" for that reason, and
	// whoever displays it says the same word.
	Resident int64 `json:"resident"`

	// Total is the guest's physical memory, so a resident sum can be read as a
	// share of something.
	Total int64 `json:"total"`
}

// TopicProcess is one of a topic's processes.
type TopicProcess struct {
	PID  int `json:"pid"`
	PPID int `json:"ppid"`

	// CPU is this process's share of the machine over the interval since the
	// previous sample, in percent, on the same scale as TopicStats.CPU.
	CPU float64 `json:"cpu"`

	// Resident is this process's resident set size in bytes.
	Resident int64 `json:"resident"`

	// Elapsed is how long the process has been running, in seconds.
	Elapsed int64 `json:"elapsed"`

	// Command is the command line, arguments included, cut to a bound the
	// sampler sets.
	//
	// Arguments and not just the program name, and that is a ruling rather
	// than an oversight: anyone who can read this can already attach the
	// topic's terminal and run `ps` themselves, so a command line here
	// exposes nothing topic access did not already give — and without the
	// arguments a row saying `node` says nothing about which node it is.
	Command string `json:"command"`
}

// TopicPort is one TCP socket a topic is listening on.
type TopicPort struct {
	Port int `json:"port"`

	// Protocol is "tcp" or "tcp6": the socket's address family rather than a
	// different transport. A process listening on both for one port is two
	// sockets and two rows.
	Protocol string `json:"protocol"`

	// Address is the address as it was bound — "0.0.0.0" or "::" for
	// everything, "127.0.0.1" or "::1" for the loopback, or one interface's
	// address. What is reachable from where is the reader's to conclude.
	Address string `json:"address"`

	PID int `json:"pid"`

	// Command is the command line of the process holding the socket, or empty
	// when that process was gone by the time it was looked up — the socket was
	// real when it was read, and dropping the row would be a smaller truth
	// than an unnamed one.
	Command string `json:"command"`

	// Cwd is the holding process's working directory: relative to the topic's
	// directory when inside it ("." for the directory itself), absolute
	// otherwise, and empty when it could not be read — the process was gone,
	// it belongs to another user, or an older guest layer answered.
	Cwd string `json:"cwd"`

	// Container names the container a sandboxed topic's docker-proxy listener
	// forwards to: the compose service name, else the container's own name.
	// Empty for every other listener.
	Container string `json:"container"`
}

// Relay
//
// A relay lease is one of a topic's listening ports made reachable from the
// operator's browser, through the hub. The hub mints the lease and tells the
// node the target on every request. Requests arrive on the node's
// hub-token API under /relay/… and are reverse-proxied to the current listener.
// The lease is pinned to one port on one topic; a browser never says where a
// request should go, only which lease it holds.

const (
	RelayTargetHeader  = "Distributed-Relay-Target"
	RelayRefusalHeader = "Distributed-Relay-Refusal"
)

// RelayTarget is the body of POST /relay-probe and the JSON target header
// on each relayed request. Only hubd holds lease state.
type RelayTarget struct {
	// TopicID is the topic whose port this is. The node checks that the topic
	// is listening on it when resolving each request, and again after
	// connecting. These ownership samples are not atomic with the
	// kernel's connect; they reduce, but cannot eliminate, port replacement races.
	TopicID string `json:"topicId"`

	Port int `json:"port"`

	// Scheme is "http" or "https" on relay requests. An empty scheme is allowed
	// only on /relay-probe, which finds out by asking the socket.
	Scheme string `json:"scheme,omitempty"`

	// PublicHost is the host the browser reaches the lease on — the value of
	// the Host header the target sees, unless RewriteHost says otherwise.
	PublicHost string `json:"publicHost"`

	// RewriteHost sends the target its own host and port as Host instead of
	// the public one, for servers that refuse a host they were not told
	// about. The public origin is still in X-Forwarded-Host either way.
	RewriteHost bool `json:"rewriteHost"`
}

// RelayProbeResult is what the node answers: the scheme the lease was pinned
// to, which is the request's when it named one and what the probe found when
// it did not.
type RelayProbeResult struct {
	Scheme string `json:"scheme"`
}

// The guest sshd stream (ADR 0060). A local helper reaches a topic's guest
// sshd through hubd's operator routes and the node tunnel; hubd adds the node
// credential and the topic's relay environment.

// GuestSSHDKeyHeader carries the helper's public key on hubd's sshd routes:
// one authorized-keys line, "ssh-ed25519 AAAA…", without options. hubd
// forwards it to the node, which authorises it in the guest (IDL 0108).
const GuestSSHDKeyHeader = "Distributed-SSH-Key"

// GuestSSHDFrameMost bounds one binary WebSocket message on the sshd stream,
// in each direction and on each hop.
const GuestSSHDFrameMost = 1 << 20

// GuestSSHDEnsureCommand is hubd's body for the node's POST
// /topics/{topicId}/sshd: the key to authorise and the hub-owned guest
// environment, the same one a terminal of the topic gets. The node composes
// the rest of the session environment from the topic's preparation.
type GuestSSHDEnsureCommand struct {
	TopicID       string            `json:"topicId"`
	AuthorizedKey string            `json:"authorizedKey"`
	GuestEnv      map[string]string `json:"guestEnv,omitempty"`
}

// GuestSSHDAccess is what an SSH client needs to log in to a topic's guest
// sshd: the image's login user and the sshd's public host keys, each
// "ssh-ed25519 AAAA…" without a hostname column.
type GuestSSHDAccess struct {
	User     string   `json:"user"`
	HostKeys []string `json:"hostKeys"`
}
