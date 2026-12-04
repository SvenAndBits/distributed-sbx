// Package api is the hub's own HTTP API: what the browser talks to.
//
// Everything under /api/nodes/{id}/ is passed through to that node's own API,
// unchanged apart from the credential the hub adds. The node is reached on its
// loopback tunnel port by an ordinary HTTP request, so nothing here knows a
// tunnel exists.
//
// The hub daemon serves no UI, so every request here arrives from another
// origin, carries a bearer token rather than a cookie, and has been through the
// CORS handler in hubd/auth on the way.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	apprelay "github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// maxBody is the default request bound; larger protocols select their own limit.
// Ordinary hub requests are small JSON objects; a proxied body is streamed,
// because what a node will accept is the node's business.
const maxBody = 64 << 10

// upstreamMaxBytes bounds an answer the hub reads for itself — the overview, in
// practice. A proxied answer is streamed and is not bounded here.
const upstreamMaxBytes = 32 << 20

// upstreamTimeout bounds internal node requests and defaults the proxy's wait
// for response headers. It does not limit proxied response bodies.
const upstreamTimeout = 30 * time.Second

// Fleet is just enough of the node registry to route a request.
//
// It is an interface because the two things this package needs from a node —
// where it is and what credential it takes — are all a test needs to stand one
// up on loopback, and standing up a real tunnel to test a proxy would be
// testing the tunnel.
type Fleet interface {
	Get(id string) (nodes.Connected, bool)
	List() []nodes.Connected
	// Disconnect drops a node's tunnel, for a node the hub is being told to
	// forget.
	Disconnect(id string)
	// DisconnectConnection drops only this exact live connection. Reconnect
	// reconciliation must not let an older tunnel close its replacement.
	DisconnectConnection(nodes.Connected) bool
	// WithConnection fences a local store transition against registry replacement.
	// The callback cannot perform node I/O or reacquire the registry/node gate.
	WithConnection(context.Context, nodes.Connected, func(context.Context) error) (bool, error)
}

// API answers the hub's own endpoints and proxies the rest to nodes.
type API struct {
	mediaMu    sync.Mutex
	mediaLinks map[string]mediaLink
	// MCP approvals exist only while their held requests are live.
	mcpMu      sync.Mutex
	mcpPending map[string]*mcpApprovalWait

	// mcpApprovalTimer replaces only the expiry timer in deterministic tests.
	mcpApprovalTimer func(time.Duration) (<-chan time.Time, func())

	// Fleet sockets and waiting attempts are private to this API instance.
	fleetMu      sync.Mutex
	fleetSockets map[string]*fleetSocket
	fleetPending map[string]*fleetWait
	fleetStopped bool
	fleetSigns   sync.WaitGroup

	Store *store.Store
	Nodes Fleet
	Auth  *auth.Auth
	// Relay is nil when the isolated application origins are disabled.
	Relay *apprelay.Leases

	// GithubAPI is where GitHub's REST API is, for a test server or a GitHub
	// Enterprise host. Empty is the real one.
	GithubAPI string

	// GithubWeb is where GitHub's OAuth endpoints are, which is a different host
	// from the REST API on both real GitHub and an Enterprise one. Empty is the
	// real one.
	GithubWeb string

	// GithubClientID is the OAuth app this hub authorizes as. Empty means the
	// device flow is not offered and pasting a token is the only way to link —
	// which is what a GitHub Enterprise hub, told to point at its own GitHub,
	// gets until its operator registers an app there and says so.
	GithubClientID string

	// RegistryOrigins overrides where a registry host's API lives, for tests
	// that stand a fake registry on a loopback port. Nil means https on the
	// host itself.
	RegistryOrigins map[string]string

	// DHIRegistry is the Docker Hardened Images registry origin. Empty is the
	// real dhi.io; tests point it at a loopback OCI registry.
	DHIRegistry string

	// PublicURL is where this hub answers from outside, as the operator says it
	// does. Empty means they have not said.
	PublicURL string
	// AppOrigins are the configured web app origins accepted for viewer links.
	AppOrigins []string

	// Version is what this hub is, for a browser that wants to know what it is
	// talking to.
	Version string

	// Client is the HTTP client used to reach nodes. Nil uses a client with no
	// timeout of its own; each caller controls its request's lifetime.
	Client *http.Client
	// NodeResponseHeaderTimeout bounds the proxy's wait for node response
	// headers, not the streamed body. Zero means 30 seconds.
	NodeResponseHeaderTimeout time.Duration

	Logger *slog.Logger

	// Now is what this hub calls the time. Nil means time.Now; a test says when,
	// so that giving up on a deletion after a week is testable without waiting
	// one.
	Now func() time.Time

	// images is the cached answer about which default sandbox image
	// versions a topic may be pinned to, and the immutable per-tag digests
	// behind it.
	images sandboxImageCache
	// silence is a minute-long view of successfully composed project rules.
	// Command dispatch never reads it; it composes against the checkout afresh.
	silenceMu sync.Mutex
	silence   map[string]silenceCacheEntry

	// draining is whether the deletion backlog is being worked right now. Every
	// open tab polls the overview, and each poll would otherwise start its own
	// pass over the same errands.
	draining atomic.Bool
	// drainAgain remembers a kick that arrived while a pass was in flight, so
	// it is honoured by a rerun rather than dropped — a node connecting
	// mid-pass must not wait for the next look.
	drainAgain atomic.Bool

	// The deletion backlog is drained after the answer has gone out, so a drain
	// outlives the request that started it. These are how it does not outlive
	// the hub: mu guards stopped, stopped refuses new ones, and drains is what
	// Stop waits on.
	mu      sync.Mutex
	stopped bool
	halt    chan struct{}
	drains  sync.WaitGroup

	// The device flow in progress, if there is one. It lives here rather than in
	// the store because it is worth nothing a moment later: a code expires in
	// minutes, and a hub that restarts mid-authorization is a hub the operator
	// starts the flow again on.
	//
	// One at a time, because there is one operator. Starting a second abandons
	// the first, which is what pressing the button twice means.
	deviceMu sync.Mutex
	device   *pendingDevice

	// Google authorization is hubd-owned. Independent state-keyed attempts and
	// the cached access token are memory-only; the one durable refresh grant is sealed.
	googleMu      sync.Mutex
	googlePending map[string]*pendingGoogle
	googleAccess  cachedGoogleAccess
	// GoogleHTTP lets boundary tests route Google's fixed endpoints to loopback.
	GoogleHTTP *http.Client

	catalogMu             sync.Mutex
	catalogPauses         map[catalogConnection]time.Time
	githubPauses          map[credentialScope]githubPauseState
	githubRequests        [githubOperationCount]atomic.Uint64
	metadataMu            sync.Mutex
	githubMetadataEntries map[githubMetadataKey]githubMetadataEntry
	githubMetadataFlights map[githubMetadataKey]*githubMetadataFlight
	githubCatalogMu       sync.Mutex
	githubCatalogEntries  map[credentialScope]*githubCatalogEntry
	githubCatalogFlights  map[credentialScope]*githubCatalogFlight

	// gates is one lock per node, taken across a resume and across a
	// transition, so the two things that assign a runtime to a row cannot
	// interleave around the ask that decides it. See transition.go. Made on
	// first use under gatesMu.
	gatesMu sync.Mutex
	gates   map[string]*nodeGate
}

// pendingDevice is a device flow the operator is part way through.
type pendingDevice struct {
	id   int64
	name string
	// code is GitHub's half, which is what collects the token.
	code string
	// expires is when GitHub stops honouring it. Kept so the hub can say so
	// itself rather than polling something already dead.
	expires time.Time
	// ready is the earliest this may be asked about again. GitHub rate-limits
	// the poll and answers `slow_down` when it is asked too often; holding the
	// pace here means a browser that polls eagerly is throttled by its own hub
	// instead of by GitHub.
	ready time.Time
	// interval is the current pace, in seconds, which `slow_down` widens.
	interval int
}

// Stop ends the work that outlives a request, and waits for it.
//
// Waits, rather than signalling and hoping: a drain writes down what it found,
// and those writes are deliberately not cancellable — a machine that has just
// been told to end a topic's work must not have that forgotten because the
// operator's tab closed. So the only way to know a drain is not about to touch
// the store is for something to have waited for it, which is this.
func (a *API) Stop() {
	a.mu.Lock()
	if !a.stopped {
		a.stopped = true
		close(a.halting())
	}
	a.mu.Unlock()
	a.stopFleet()

	a.drains.Wait()
}

// halting is the channel a drain watches to know the hub is going away. Made on
// first use, under mu, because the zero value of this struct has to work.
func (a *API) halting() chan struct{} {
	if a.halt == nil {
		a.halt = make(chan struct{})
	}

	return a.halt
}

// KickDrain runs one background drain pass — the deletion backlog and the
// lifecycle delivery queue — unless the hub is stopping. A kick that lands
// while a pass is already in flight is not dropped: the running pass reruns
// once it finishes, so a node that connects mid-pass is served without
// waiting for the next look. The overview kicks it on every look; a create
// kicks it for the operation its commit just queued; the enroller kicks it
// when a node connects; and hubd kicks it once at startup.
func (a *API) KickDrain(parent context.Context) {
	halt, going := a.beginDraining()
	if !going {
		return
	}

	// Detached from request cancellation because the drain happens after the
	// answer, while still deriving from the caller rather than inventing an
	// unrelated context. Stop is the halt channel so it can wait for writes.
	go a.drainOnce(context.WithoutCancel(parent), halt)
}

// drainOnce works the backlog until it is done, the hub stops, or it runs out of
// time.
func (a *API) drainOnce(parent context.Context, halt <-chan struct{}) {
	defer a.drains.Done()
	defer a.WakeFleetRequests()

	ctx, cancel := context.WithTimeout(parent, drainTimeout)
	defer cancel()

	a.drain(ctx, halt)
}

// beginDraining takes a slot for a drain, or reports that the hub is stopping.
func (a *API) beginDraining() (chan struct{}, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.stopped {
		return nil, false
	}
	a.drains.Add(1)

	return a.halting(), true
}

func (a *API) upstream() *http.Client {
	if a.Client == nil {
		return http.DefaultClient
	}

	return a.Client
}

// gitHub is the client for the configured GitHub.
func (a *API) gitHub() github {
	client := *a.upstream()
	transport := client.Transport
	// A nil transport selects net/http's default; never modify the shared client.
	if transport == nil {
		transport = http.DefaultTransport
	}
	observer := &githubObservationTransport{api: a, next: transport}
	client.Transport = observer
	return github{api: a.GithubAPI, web: a.GithubWeb, client: &client, observer: observer}
}

func (a *API) now() time.Time {
	if a.Now == nil {
		return time.Now()
	}

	return a.Now()
}

func (a *API) log() *slog.Logger {
	if a.Logger == nil {
		return slog.Default()
	}

	return a.Logger
}

// Handler is every hub endpoint, with the gate in front of all of them.
//
// Auth's own endpoints mount separately and outside the gate, which is what
// makes logging in possible; everything here is for an operator who already
// has.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.Handle(auth.Prefix, a.Auth.Handler())
	mux.HandleFunc("GET /api/settings/relay/ca", a.relayCertificate)

	// Outside the gate, and a more specific pattern than the "/api/" below, so
	// it wins over it. Being askable by something that has not logged in is the
	// whole point: it is what a node probing loopback finds. It answers nothing
	// to anybody off this machine — see hello.go.
	mux.HandleFunc("GET /api/hub/hello", a.hello)
	mux.HandleFunc("GET /media/{token}", a.serveMedia)

	inside := a.OperatorHandler()

	mux.Handle("/api/", a.Auth.Sessions.Gate(inside))

	// The attach socket is outside the gate because a WebSocket cannot carry a
	// header; it presents a ticket instead, which is checked in attach.go.
	// What is attached to is a topic terminal's shell.
	mux.HandleFunc("GET /attach/{id}/terminals/{terminalId}", a.attachTerminal)

	return a.fleetWakeAfter(mux)
}

// OperatorRoutes is the single route inventory for operator dispatch and MCP coverage.
// Authentication and ticket-authenticated sockets are mounted separately by Handler.
func (a *API) OperatorRoutes() []OperatorRoute {
	var inside operatorRoutes
	inside.HandleFunc("POST /api/media-links", noStore(a.mintMediaLink))
	inside.HandleFunc("GET /api/mcp/catalog", a.showMCPCatalog)
	inside.HandleFunc("PUT /api/mcp/tools/{tool}", a.setMCPHubTool)
	inside.HandleFunc("DELETE /api/mcp/tools/{tool}", a.clearMCPHubTool)
	inside.HandleFunc("GET /api/topics/{topicId}/mcp", a.showMCPTopic)
	inside.HandleFunc("PUT /api/topics/{topicId}/mcp", a.setMCPTopic)
	inside.HandleFunc("GET /api/topics/{topicId}/claude-desktop", a.showTopicClaudeDesktop)
	inside.HandleFunc("PUT /api/topics/{topicId}/claude-desktop", a.setTopicClaudeDesktop)
	inside.HandleFunc("PUT /api/topics/{topicId}/mcp/tools/{tool}", a.setMCPTopicTool)
	inside.HandleFunc("DELETE /api/topics/{topicId}/mcp/tools/{tool}", a.clearMCPTopicTool)
	inside.HandleFunc("GET /api/mcp/approvals", a.listMCPApprovals)
	inside.HandleFunc("POST /api/mcp/approvals/{id}/decision", a.decideMCPApproval)
	inside.HandleFunc("GET /api/hub", a.describeHub)
	inside.HandleFunc("GET /api/nodes", a.listNodes)
	inside.HandleFunc("DELETE /api/nodes/{id}", a.forgetNode)
	inside.HandleFunc("PATCH /api/nodes/{id}", a.renameNode)
	inside.HandleFunc("GET /api/node-icons", a.listNodeIcons)
	inside.HandleFunc("PUT /api/node-icons/{nodeId}", a.setNodeIcon)
	inside.HandleFunc("DELETE /api/node-icons/{nodeId}", a.clearNodeIcon)
	inside.HandleFunc("GET /api/overview", a.showOverview)
	inside.HandleFunc("POST /api/enrollment-tokens", a.issueToken)
	inside.HandleFunc("GET /api/enrollment-tokens", a.listTokens)
	inside.HandleFunc("GET /api/github", a.showGithub)
	inside.HandleFunc("PUT /api/github", a.linkGithub)
	inside.HandleFunc("PUT /api/github/{id}", a.linkGithub)
	inside.HandleFunc("PATCH /api/github/{id}", a.renameGithub)
	inside.HandleFunc("DELETE /api/github/{id}", a.unlinkGithub)
	inside.HandleFunc("POST /api/github/{id}/check", a.checkGithub)
	inside.HandleFunc("DELETE /api/github/device", a.cancelDevice)
	inside.HandleFunc("POST /api/github/device", a.startDevice)
	inside.HandleFunc("POST /api/github/device/poll", a.pollDevice)
	inside.HandleFunc("GET /api/repositories", a.listRepositories)
	inside.HandleFunc("GET /api/projects", a.listProjects)
	inside.HandleFunc("GET /api/gitlab", a.showGitlab)
	inside.HandleFunc("PUT /api/gitlab", a.linkGitlab)
	inside.HandleFunc("PUT /api/gitlab/{id}", a.linkGitlab)
	inside.HandleFunc("PATCH /api/gitlab/{id}", a.renameGitlab)
	inside.HandleFunc("DELETE /api/gitlab/{id}", a.unlinkGitlab)
	inside.HandleFunc("POST /api/gitlab/{id}/check", a.checkGitlab)
	inside.HandleFunc("GET /api/project-moves", a.listProjectMoves)
	inside.HandleFunc("POST /api/project-moves/{projectId}", a.moveProject)
	inside.HandleFunc("POST /api/project-move-checks/{projectId}", a.recheckProjectMove)
	inside.HandleFunc("GET /api/project-nodes", a.listProjectNodes)
	inside.HandleFunc("GET /api/docker-cache/{projectId}", a.dockerCache)
	inside.HandleFunc("POST /api/docker-cache-rebuild", func(w http.ResponseWriter, r *http.Request) {
		a.dockerCacheAction(w, r, "force")
	})
	inside.HandleFunc("POST /api/docker-cache-delete", func(w http.ResponseWriter, r *http.Request) {
		a.dockerCacheAction(w, r, "remove")
	})
	inside.HandleFunc("PUT /api/project-nodes", a.rememberProjectNode)
	inside.HandleFunc("GET /api/project-icons", a.listProjectIcons)
	inside.HandleFunc("PUT /api/project-icons/{projectId}", a.setProjectIcon)
	inside.HandleFunc("DELETE /api/project-icons/{projectId}", a.clearProjectIcon)
	inside.HandleFunc("GET /api/project-favorites", a.listProjectFavorites)
	inside.HandleFunc("PUT /api/project-favorites/{projectId}", a.setProjectFavorite)
	inside.HandleFunc("DELETE /api/project-favorites/{projectId}", a.clearProjectFavorite)
	inside.HandleFunc("GET /api/project-denials/{projectId}", a.projectDenials)
	inside.HandleFunc("GET /api/browser-requests", a.browserRequests)
	inside.HandleFunc("POST /api/browser-requests/{requestId}/handled", a.handleBrowserRequest)
	inside.HandleFunc("GET /api/project-config/{projectId}", a.showProjectConfig)
	inside.HandleFunc("PUT /api/project-config/{projectId}", a.putProjectConfig)
	inside.HandleFunc("DELETE /api/project-config/{projectId}", a.deleteProjectConfig)
	inside.HandleFunc("PUT /api/project-config/{projectId}/allow", a.appendProjectAllow)
	inside.HandleFunc("GET /api/adhoc-sandbox-config", a.showAdhocSandboxConfig)
	inside.HandleFunc("PUT /api/adhoc-sandbox-config", a.putAdhocSandboxConfig)
	inside.HandleFunc("DELETE /api/adhoc-sandbox-config", a.deleteAdhocSandboxConfig)
	inside.HandleFunc("PUT /api/adhoc-sandbox-config/allow", a.appendAdhocSandboxAllow)
	inside.HandleFunc("GET /api/sandbox-config-schema", a.sandboxConfigSchema)
	inside.HandleFunc("GET /api/network-silence", a.networkSilence)
	inside.HandleFunc("PUT /api/network-silence", a.networkSilence)
	inside.HandleFunc("DELETE /api/network-silence", a.networkSilence)
	inside.HandleFunc("GET /api/project-network-silence/{projectId}", a.projectNetworkSilence)
	inside.HandleFunc("GET /api/settings", a.showSettings)
	inside.HandleFunc("GET /api/google", a.showGoogle)
	inside.HandleFunc("PUT /api/google/client", a.configureGoogle)
	inside.HandleFunc("DELETE /api/google", a.disconnectGoogle)
	inside.HandleFunc("POST /api/google/authorize", a.startGoogle)
	inside.HandleFunc("POST /api/google/complete", a.completeGoogle)
	inside.HandleFunc("POST /api/google/check", a.checkGoogle)
	inside.HandleFunc("POST /api/settings/ssh/keys", a.importSSHKey)
	inside.HandleFunc("GET /api/fleet/requests", a.fleetRequests)
	inside.HandleFunc("POST /api/fleet/requests/{requestId}/decision", a.fleetDecision)
	inside.HandleFunc("DELETE /api/settings/ssh/keys/{keyId}", a.deleteSSHKey)
	inside.HandleFunc("PUT /api/settings/ssh", a.updateSSHSettings)
	inside.HandleFunc("POST /api/settings/ssh/scan-host", a.scanSSHHost)
	inside.HandleFunc("GET /api/fleet", a.showFleet)
	inside.HandleFunc("POST /api/fleet/credentials", a.importFleetCredential)
	inside.HandleFunc("POST /api/fleet/credentials/generate", a.generateFleetCredential)
	inside.HandleFunc("DELETE /api/fleet/credentials/{credentialId}", a.deleteFleetCredential)
	inside.HandleFunc("PATCH /api/fleet/credentials/{credentialId}", a.renameFleetCredential)
	inside.HandleFunc("POST /api/fleet/machines", a.saveFleetMachine)
	inside.HandleFunc("PUT /api/fleet/machines/{machineId}", a.saveFleetMachine)
	inside.HandleFunc("PATCH /api/fleet/machines/{machineId}", a.labelFleetMachine)
	inside.HandleFunc("DELETE /api/fleet/machines/{machineId}", a.deleteFleetMachine)
	inside.HandleFunc("GET /api/topics/{topicId}/fleet", a.showTopicFleet)
	inside.HandleFunc("PUT /api/topics/{topicId}/fleet/{machineId}", a.shareFleetMachine)
	inside.HandleFunc("PUT /api/settings/registries/{host}", a.setRegistryCredential)
	inside.HandleFunc("DELETE /api/settings/registries/{host}", a.clearRegistryCredential)
	inside.HandleFunc("PUT /api/settings/sandbox-log-level", a.setSandboxLogLevel)
	inside.HandleFunc("DELETE /api/settings/sandbox-log-level", a.clearSandboxLogLevel)
	inside.HandleFunc("PUT /api/settings/preview-cap", a.setPreviewCap)
	inside.HandleFunc("DELETE /api/settings/preview-cap", a.clearPreviewCap)
	inside.HandleFunc("PUT /api/settings/sandbox-instrumentation", a.setSandboxInstrumentation)
	inside.HandleFunc("PUT /api/settings/relay", a.setRelaySettings)
	inside.HandleFunc("GET /api/project-credentials/{projectId}", a.showProjectCredential)
	inside.HandleFunc("PUT /api/project-credentials/{projectId}", a.setProjectCredential)
	inside.HandleFunc("DELETE /api/project-credentials/{projectId}", a.clearProjectCredential)
	inside.HandleFunc("PUT /api/settings/shells", a.setShells)
	inside.HandleFunc("POST /api/topics", a.createTopic)
	inside.HandleFunc("GET /api/topics/{topicId}/vault", a.showTopicVault)
	inside.HandleFunc("PUT /api/topics/{topicId}/vault", a.replaceTopicVault)
	inside.HandleFunc("POST /api/topics/{topicId}/relay-leases", a.openRelayLease)
	inside.HandleFunc("POST /api/topics/{topicId}/relay/retry", a.retryGuestRelay)
	inside.HandleFunc("DELETE /api/relay-leases/{id}", a.closeRelayLease)
	inside.HandleFunc("POST /api/topics/{topicId}/reset", a.resetTopic)
	inside.HandleFunc("GET /api/topics/{topicId}/lifecycle", a.topicLifecycle)
	inside.HandleFunc("GET /api/topics/{topicId}/sandbox-storage", a.topicSandboxStorage)
	inside.HandleFunc("PATCH /api/topics/{topicId}/sandbox-storage", a.topicSandboxStorage)
	inside.HandleFunc("GET /api/sandbox/images", a.sandboxImages)
	inside.HandleFunc("GET /api/settings/sandbox-storage", a.sandboxStorageDefaults)
	inside.HandleFunc("PATCH /api/settings/sandbox-storage", a.sandboxStorageDefaults)
	inside.HandleFunc("GET /api/nodes/{nodeId}/sandbox-storage", a.nodeSandboxStorage)
	inside.HandleFunc("PATCH /api/nodes/{nodeId}/sandbox-storage", a.nodeSandboxStorage)
	for _, action := range []string{"delete-docker-data", "force-stop", "suspend"} {
		inside.HandleFunc("POST /api/topics/{topicId}/"+action, func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("storageAction", action)
			a.sandboxStorageAction(w, r)
		})
	}
	inside.HandleFunc("GET /api/topics/{topicId}/operations/{operationId}/output", a.relayOperationOutput)
	inside.HandleFunc("GET /api/topics/{topicId}/stats", a.relayTopicStats)
	inside.HandleFunc("GET /api/topics/{topicId}/config-drift", a.topicConfigDrift)
	inside.HandleFunc("GET /api/topics/{topicId}/denials", a.topicDenials)
	inside.HandleFunc("GET /api/topics/{topicId}/notices", a.topicNotices)
	inside.HandleFunc("GET /api/nodes/{nodeId}/notices", a.nodeNotices)
	inside.HandleFunc("POST /api/notices/{noticeId}/dismiss", a.dismissNotice)
	inside.HandleFunc("PATCH /api/topics/{id}", a.renameTopic)
	inside.HandleFunc("DELETE /api/topics/{id}", a.deleteTopic)
	inside.HandleFunc("PUT /api/topic-views/{nodeId}/{topicId}", a.setTopicView)
	inside.HandleFunc("DELETE /api/ending/{nodeId}", a.acknowledgeEnding)
	inside.HandleFunc("POST /api/topics/{topicId}/terminals", a.openTerminal)
	inside.HandleFunc("GET /api/topics/{topicId}/terminals", a.listTerminals)
	inside.HandleFunc("DELETE /api/topics/{topicId}/terminals/{terminalId}", a.closeTerminal)
	inside.HandleFunc("POST /api/nodes/{id}/attach-ticket", a.issueNodeTicket)
	inside.HandleFunc("GET /api/topics/{topicId}/sshd", a.guestSSHDAccess)
	inside.HandleFunc("GET /api/topics/{topicId}/sshd/stream", a.guestSSHDStream)
	inside.HandleFunc("GET /api/nodes/{id}/file-details", a.nodeFileDetails)
	inside.HandleFunc("POST /api/nodes/{id}/sandbox-probes", a.sandboxProbe)

	// Anything else under a node is the node's own API. It is registered last
	// and most generally, so every pattern above wins over it.
	inside.HandleFunc("/api/nodes/{id}/{path...}", a.proxy)

	return inside
}

// OperatorHandler serves the operator routes without the operator login gate.
// Its callers must enforce their own authentication and authorization first.
func (a *API) OperatorHandler() http.Handler {
	inside := http.NewServeMux()
	for _, route := range a.OperatorRoutes() {
		inside.HandleFunc(route.Pattern, route.Handler)
	}

	// A path under /api/ that matched nothing is a hub endpoint that does not
	// exist, and saying so is better than whatever a bare mux would do.
	inside.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such hub endpoint"})
	})

	return inside
}

// Hub is what the app is told about the hub it is talking to.
//
// It exists because the app is somewhere else. The URL the browser reached this
// hub on may be a proxy's, a tunnel's, or plain localhost, and none of those is
// necessarily an address a node on another machine can dial — so the operator
// tells the hub what its public address is, and the hub tells the app, and
// nothing anywhere guesses.
type Hub struct {
	// EnrollURL is what goes in a node's --hub flag. Empty means the operator has
	// not said where this hub is, and the app is expected to say so plainly
	// rather than offer a command that will not work.
	EnrollURL string `json:"enrollUrl"`

	// Version is what this hub is, so an app can tell an operator that the two
	// halves they installed are not the same age.
	Version string `json:"version"`
}

func (a *API) describeHub(w http.ResponseWriter, _ *http.Request) {
	auth.WriteJSON(w, http.StatusOK, Hub{
		EnrollURL: enrollURL(a.PublicURL),
		Version:   a.Version,
	})
}

// enrollURL turns the hub's public address into the socket a node dials.
//
// A URL that cannot be parsed, or that is not http(s), yields nothing at all:
// half an address is worse than none, because the operator would paste it.
func enrollURL(publicURL string) string {
	if publicURL == "" {
		return ""
	}

	parsed, err := url.Parse(publicURL)
	if err != nil {
		return ""
	}

	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return ""
	}

	parsed.Path = strings.TrimSuffix(parsed.Path, "/") + nodes.Path

	return parsed.String()
}

// NodeView is what the browser is told about a node. Deliberately not the whole
// record: the node's credential is never in it.
type NodeView struct {
	store.Node
	// Connected is whether the hub can reach it this second.
	Connected         bool `json:"connected"`
	CanCheckoutGitlab bool `json:"canCheckoutGitlab"`

	// Health is what the machine says about itself, and is absent for one that
	// did not answer. A node's record is the last thing it said when it was
	// reachable; this is only ever now.
	Health *protocol.Health `json:"health,omitempty"`
}

// listNodes is the fleet, with what each machine currently has on it.
//
// Asked rather than remembered: health and inventory change while a daemon
// runs, and a record from enrollment would describe the machine as it was when
// the daemon last started.
//
// A node that does not answer keeps the record it last gave. That is the honest
// fallback: the alternative is a fleet that appears to lose its machines'
// capabilities whenever the network hiccups.
func (a *API) listNodes(w http.ResponseWriter, r *http.Request) {
	records, err := a.Store.ListNodes(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the nodes", err)

		return
	}

	live := map[string]nodes.Connected{}
	for _, node := range a.Nodes.List() {
		live[node.Record.ID] = node
	}

	ctx := r.Context()
	views := make([]NodeView, len(records))
	group := sync.WaitGroup{}
	for i, record := range records {
		views[i] = NodeView{Node: record}

		node, connected := live[record.ID]
		if !connected {
			continue
		}
		views[i].Connected = true

		// All at once: a fleet of ten machines asked one after another is ten
		// round trips through ten tunnels, on the request a screen is waiting
		// for. Each goroutine owns one index of `views` and touches no other,
		// which is what makes a shared slice safe here without a lock.
		group.Add(1)
		go func() {
			defer group.Done()
			views[i] = a.liveFacts(ctx, node, views[i])
		}()
	}
	group.Wait()

	auth.WriteJSON(w, http.StatusOK, views)
}

// liveFacts asks one node what it has and how it is, and writes down what it
// answers.
//
// Both calls are allowed to fail without the node disappearing from the list:
// a machine that answered the tunnel a moment ago and cannot answer this is
// still a machine, and the last thing it said — recorded here on the way past —
// is still the best thing anybody knows about it.
func (a *API) liveFacts(request context.Context, node nodes.Connected, view NodeView) NodeView {
	ctx, cancel := context.WithTimeout(request, nodeTimeout)
	defer cancel()

	var inventory protocol.Inventory
	if err := a.ask(ctx, node, "/inventory", &inventory); err == nil {
		view.CanCheckout = inventory.Checkout.Present
		view.CanCheckoutGitlab = inventory.GitLabCheckout.Present
		view.SandboxLogRoot = inventory.SandboxLogRoot
		view.SandboxDiagnosticsRoot = inventory.SandboxDiagnosticsRoot

		// Written down so the next screen drawn about a node nobody can reach
		// says what was true rather than what was true at enrollment.
		// Written on the request's own context rather than the short one the
		// node was asked on: the store has a single connection, and a database
		// write should not be cancelled by a deadline budgeted for somebody
		// else's network.
		if err := a.Store.RecordInventory(
			request, node.Record.ID, inventory.Checkout.Present,
			inventory.SandboxLogRoot, inventory.SandboxDiagnosticsRoot,
		); err != nil {
			a.log().Warn("could not record what a node has", "node", node.Record.ID, "error", err)
		}
	}

	var health protocol.Health
	if err := a.ask(ctx, node, "/health", &health); err == nil {
		view.Health = &health
	}

	return view
}

// forgetNode forgets a node: its tunnel goes, and so does its right to come
// back. This is the hub's own business — the node has no say in it, and may
// well be a machine that no longer exists.
func (a *API) forgetNode(w http.ResponseWriter, r *http.Request) {
	// Everything about that machine goes: its topics, what the operator decided
	// about them, and any deletion it was never told about — including one this
	// hub had given up on and the operator had not yet dismissed. That is a
	// warning about work which may still be running there, and forgetting the
	// node is the operator saying they are done with the machine, so it goes
	// with it. The reaper does not do this, because nobody asked it to.
	//
	// Dropped from the fleet first, then from the store, so that an overview
	// which has already fanned out cannot be holding this node while its record
	// goes: a tunnel left open to a machine the hub has forgotten is a tunnel
	// nothing will ever close.
	a.endRelayLeases("", "", r.PathValue("id"))
	a.Nodes.Disconnect(r.PathValue("id"))

	forgotten, err := a.Store.ForgetNode(r.Context(), r.PathValue("id"))
	if err != nil {
		a.fail(w, r, "could not forget that node", err)

		return
	}
	if !forgotten {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such node"})

		return
	}
	// A creation between the first invalidation and the store write is fenced too.
	a.endRelayLeases("", "", r.PathValue("id"))

	w.WriteHeader(http.StatusNoContent)
}

func (a *API) showOverview(w http.ResponseWriter, r *http.Request) {
	everything, err := a.overview(r.Context(), a.now())
	if err != nil {
		a.fail(w, r, "could not read the topics", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, everything)

	// After the answer: nobody waiting for a page should wait for a laptop
	// that has just come back, and the overview is what the app polls, so
	// whatever is owed a machine is asked again within a poll of anybody
	// looking.
	a.KickDrain(r.Context())
}

type issueTokenRequest struct {
	Uses int `json:"uses"`
	// Lifetime is in seconds.
	Lifetime int `json:"lifetime"`
}

// issueToken issues an enrollment token, bounded by whatever the operator asked
// for.
//
// The body is optional: {} is the common case — one node, within the hour — and
// a fleet is {"uses": 5}.
func (a *API) issueToken(w http.ResponseWriter, r *http.Request) {
	var asked issueTokenRequest
	if !read(w, r, &asked) {
		return
	}

	issued, err := a.Store.CreateEnrollmentToken(r.Context(), store.TokenGrant{
		Uses:     asked.Uses,
		Lifetime: time.Duration(asked.Lifetime) * time.Second,
	})
	switch {
	case errors.Is(err, store.ErrInvalidGrant):
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: err.Error()})
	case err != nil:
		a.fail(w, r, "could not issue a token", err)
	default:
		auth.WriteJSON(w, http.StatusCreated, issued)
	}
}

func (a *API) listTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := a.Store.ListEnrollmentTokens(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the tokens", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, tokens)
}

// GithubState lists connection metadata without opening encrypted credentials.
type GithubState struct {
	Linked bool `json:"linked"`
	// DeviceFlow is whether this hub can offer authorizing an OAuth app as well
	// as pasting a token. False is a hub with no client id configured, and the
	// screen then disables Authorize and names the missing client id.
	DeviceFlow  bool                    `json:"deviceFlow"`
	Connections []GithubConnectionState `json:"connections"`
}

type GithubConnectionState struct {
	store.GithubLink
	Pauses []GithubPause `json:"pauses"`
}

// state is the answer to "what does the browser know about GitHub now", which
// is the answer three of these handlers give.
func (a *API) state(ctx context.Context) (GithubState, error) {
	links, err := a.Store.GithubLinks(ctx)
	if err != nil {
		return GithubState{}, fmt.Errorf("read the github link: %w", err)
	}

	instance, err := a.githubInstance()
	if err != nil {
		return GithubState{}, err
	}
	state := GithubState{DeviceFlow: a.GithubClientID != "", Connections: []GithubConnectionState{}}
	for _, link := range links {
		state.Linked = state.Linked || link.Present
		pauses := []GithubPause{}
		if link.Present {
			pauses = a.githubPauseFacts(githubAccountScope(catalogConnection{Instance: instance, ID: link.ID, Revision: link.Revision}))
		}
		state.Connections = append(state.Connections, GithubConnectionState{GithubLink: link, Pauses: pauses})
	}
	return state, nil
}

func (a *API) showGithub(w http.ResponseWriter, r *http.Request) {
	state, err := a.state(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the GitHub link", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, state)
}

type linkGithubRequest struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

// linkGithub links an account from a token the operator pasted. The token is
// presented to GitHub before it is stored, so what gets saved is a token that
// was working a moment ago rather than a string somebody typed.
func (a *API) linkGithub(w http.ResponseWriter, r *http.Request) {
	var asked linkGithubRequest
	if !read(w, r, &asked) {
		return
	}

	token := strings.TrimSpace(asked.Token)
	if token == "" {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "a GitHub token is needed"})

		return
	}

	id := int64(0)
	if r.PathValue("id") != "" {
		var ok bool
		id, ok = githubConnectionID(w, r)
		if !ok {
			return
		}
	}
	who, err := a.gitHub().login(r.Context(), token)
	if err != nil {
		refuseGithub(w, err)
		return
	}
	_, err = a.Store.SaveGithub(r.Context(), id, store.GithubPAT, token, who, asked.Name)
	if err != nil {
		a.githubConnectionFailure(w, r, err)

		return
	}

	a.showGithub(w, r)
}

func (a *API) unlinkGithub(w http.ResponseWriter, r *http.Request) {
	id, ok := githubConnectionID(w, r)
	if !ok {
		return
	}
	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()
	if err := a.Store.DeleteGithub(r.Context(), id); err != nil {
		a.githubConnectionFailure(w, r, err)
		return
	}
	// Caller intent: deleting a connection also cancels pending authorization,
	// including untargeted OAuth upserts that could recreate the deleted account.
	a.device = nil

	w.WriteHeader(http.StatusNoContent)
}

// DeviceStart is what the browser needs to put a device flow on the screen.
// Never the device code: that is the half that collects the token.
type DeviceStart struct {
	UserCode        string `json:"userCode"`
	VerificationURI string `json:"verificationUri"`
	// ExpiresIn is seconds, for the countdown.
	ExpiresIn int `json:"expiresIn"`
	// Interval is seconds, and is how often the browser should poll. The hub
	// enforces it regardless; this is so a browser can be well behaved rather
	// than merely refused.
	Interval int `json:"interval"`
}

type startDeviceRequest struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// startDevice begins authorizing this hub's OAuth app.
func (a *API) startDevice(w http.ResponseWriter, r *http.Request) {
	var asked startDeviceRequest
	if r.ContentLength != 0 && !read(w, r, &asked) {
		return
	}
	if a.GithubClientID == "" {
		auth.WriteJSON(w, http.StatusConflict,
			auth.Problem{Error: "this hub has no GitHub OAuth app configured"})

		return
	}

	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()
	// Caller intent: one authorization may be active, including its start request.
	if a.device != nil && a.now().Before(a.device.expires) {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "GitHub authorization is already in progress"})
		return
	}
	if asked.ID != 0 {
		links, err := a.Store.GithubLinks(r.Context())
		if err != nil {
			a.githubConnectionFailure(w, r, err)
			return
		}
		found := false
		for _, link := range links {
			if link.ID == asked.ID && link.Kind == store.GithubOAuth {
				found = true
			}
		}
		// Caller validation: targeted device authorization requires an OAuth connection.
		if !found {
			a.githubConnectionFailure(w, r, store.ErrGithubConnectionMissing)
			return
		}
	}
	code, err := a.gitHub().startDevice(r.Context(), a.GithubClientID)
	if err != nil {
		refuseGithub(w, err)

		return
	}

	now := a.now()

	a.device = &pendingDevice{
		id:       asked.ID,
		name:     asked.Name,
		code:     code.DeviceCode,
		expires:  now.Add(time.Duration(code.ExpiresIn) * time.Second),
		ready:    now.Add(time.Duration(code.Interval) * time.Second),
		interval: code.Interval,
	}

	auth.WriteJSON(w, http.StatusOK, DeviceStart{
		UserCode:        code.UserCode,
		VerificationURI: code.VerificationURI,
		ExpiresIn:       code.ExpiresIn,
		Interval:        code.Interval,
	})
}

// The states a poll reports. They are the browser's whole vocabulary for this
// screen, which is why they are named rather than inferred from a status code.
const (
	// devicePending is nobody having finished on GitHub yet: ask again.
	devicePending = "pending"
	// deviceLinked is done, and the state alongside it is the new one.
	deviceLinked = "linked"
	// deviceExpired is a code that ran out, and a flow to start over.
	deviceExpired = "expired"
	// deviceDenied is the operator having declined on GitHub.
	deviceDenied = "denied"
)

// DevicePoll is how a device flow is going.
type DevicePoll struct {
	State string `json:"state"`
	// Interval is seconds to wait before asking again, which `slow_down` widens.
	Interval int `json:"interval,omitempty"`
	// Github is the new state, and is only set once the flow has finished.
	Github *GithubState `json:"github,omitempty"`
}

// pollDevice asks GitHub whether the operator has finished, at most as often as
// GitHub allows.
//
// The pacing is the hub's rather than the browser's. A tab that polls every
// hundred milliseconds gets `pending` off this hub's own clock and never
// reaches GitHub, so an eager browser cannot earn a `slow_down` — or the ban
// that ignoring one leads to — on the operator's behalf.
func (a *API) pollDevice(w http.ResponseWriter, r *http.Request) {
	slot, ok := a.claimPoll(a.now())
	if !ok {
		auth.WriteJSON(w, http.StatusConflict,
			auth.Problem{Error: "no GitHub authorization is in progress"})

		return
	}

	// Answered off the hub's own clock, without troubling GitHub.
	if slot.verdict != "" {
		auth.WriteJSON(w, http.StatusOK,
			DevicePoll{State: slot.verdict, Interval: slot.interval})

		return
	}

	token, slower, err := a.gitHub().deviceToken(r.Context(), a.GithubClientID, slot.code)

	switch {
	case errors.Is(err, errDevicePending):
		auth.WriteJSON(w, http.StatusOK,
			DevicePoll{State: devicePending, Interval: slot.interval})

		return
	case errors.Is(err, errDeviceSlowDown):
		auth.WriteJSON(w, http.StatusOK,
			DevicePoll{State: devicePending, Interval: a.slowDown(slot.pending, slower)})

		return
	case errors.Is(err, errDeviceExpired):
		a.forgetDevice(slot.pending)
		auth.WriteJSON(w, http.StatusOK, DevicePoll{State: deviceExpired})

		return
	case errors.Is(err, errDeviceDenied):
		a.forgetDevice(slot.pending)
		auth.WriteJSON(w, http.StatusOK, DevicePoll{State: deviceDenied})

		return
	case err != nil:
		refuseGithub(w, err)

		return
	}

	// Past here the work is no longer the request's to cancel. A token
	// GitHub has already minted exists whether or not the tab that asked for it
	// is still open, and dropping it because somebody navigated away would leave
	// a grant on GitHub that this hub has no token for and cannot ask for again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), githubTimeout)
	defer cancel()

	who, err := a.gitHub().login(ctx, token)
	if err != nil {
		a.forgetDevice(slot.pending)
		refuseGithub(w, err)

		return
	}

	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()
	// Caller intent: cancellation or deletion during the upstream request must
	// prevent completion from recreating a connection.
	if a.device != slot.pending {
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: "GitHub authorization was cancelled"})
		return
	}
	a.device = nil
	_, err = a.Store.SaveGithub(ctx, slot.pending.id, store.GithubOAuth, token, who, slot.pending.name)
	if err != nil {
		a.githubConnectionFailure(w, r, err)

		return
	}

	state, err := a.state(ctx)
	if err != nil {
		a.githubConnectionFailure(w, r, err)
		return
	}
	auth.WriteJSON(w, http.StatusOK, DevicePoll{
		State:  deviceLinked,
		Github: &state,
	})
}

// claimed is what one poll may do: either an answer the hub already has, or
// permission to be the request that asks GitHub.
type claimed struct {
	// verdict is the answer to give without asking GitHub, or empty to go ahead.
	verdict string
	// interval is what to tell the browser to wait.
	interval int
	// pending and code are the flow this request has claimed, set only when
	// verdict is empty.
	pending *pendingDevice
	code    string
}

// claimPoll decides whether this request is the one that asks GitHub, and reserves
// the slot if it is.
//
// Deciding and reserving happen under one lock, which is the whole point.
// Reading the deadline, releasing the lock and then asking GitHub would let
// every request that arrived together pass the same check and go upstream as a
// crowd — so two tabs, or one eager tab with overlapping requests, would earn
// the `slow_down` this pacing exists to avoid. Moving the deadline before the
// lock is released means the second of them is paced by the first.
func (a *API) claimPoll(now time.Time) (claimed, bool) {
	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()

	pending := a.device
	if pending == nil {
		return claimed{}, false
	}

	switch {
	case !now.Before(pending.expires):
		// A code the hub knows is dead is not worth asking GitHub about.
		a.device = nil

		return claimed{verdict: deviceExpired}, true
	case now.Before(pending.ready):
		return claimed{verdict: devicePending, interval: pending.interval}, true
	}

	pending.ready = now.Add(time.Duration(pending.interval) * time.Second)

	return claimed{pending: pending, code: pending.code, interval: pending.interval}, true
}

// slowDown widens the pace because GitHub asked, and returns the new one.
//
// GitHub may or may not say how much. Nothing is the ambiguous answer — it is
// also what a poll that was not slowed down returns — so the caller only gets
// here when `slow_down` was the answer, and a nothing means "widen it by the
// step you started with" rather than "leave it alone".
//
// It writes through the pointer under the lock rather than replacing what is
// there: a flow the operator abandoned and restarted mid-request must not be
// overwritten by the answer to the old one.
func (a *API) slowDown(pending *pendingDevice, asked int) int {
	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()

	if a.device != pending {
		return asked
	}

	if asked > pending.interval {
		pending.interval = asked
	} else {
		pending.interval += defaultInterval
	}

	pending.ready = a.now().Add(time.Duration(pending.interval) * time.Second)

	return pending.interval
}

// forgetDevice ends a flow, unless it is not the one in progress any more.
//
// The identity check is why this takes an argument. A poll for a flow the
// operator abandoned can land after they have started another, and clearing the
// pointer regardless would take away a code that is on their screen and
// perfectly good. A nil pending is the unconditional form, for cancellation, which
// means to end whatever is there.
func (a *API) forgetDevice(pending *pendingDevice) {
	a.deviceMu.Lock()
	defer a.deviceMu.Unlock()

	if pending != nil && a.device != pending {
		return
	}

	a.device = nil
}

func (a *API) listProjectNodes(w http.ResponseWriter, r *http.Request) {
	projects, err := a.Store.ProjectNodes(r.Context())
	if err != nil {
		a.fail(w, r, "could not read the project nodes", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, projects)
}

type rememberProjectNodeRequest struct {
	ProjectID int64  `json:"projectId"`
	NodeID    string `json:"nodeId"`
}

// rememberProjectNode records that a project was worked on a node, so the next
// topic in it does not have to ask.
func (a *API) rememberProjectNode(w http.ResponseWriter, r *http.Request) {
	var asked rememberProjectNodeRequest
	if !read(w, r, &asked) {
		return
	}

	if asked.ProjectID <= 0 || asked.NodeID == "" {
		auth.WriteJSON(w, http.StatusBadRequest,
			auth.Problem{Error: "a project and a node are both needed"})

		return
	}

	if err := a.Store.RememberProjectNode(r.Context(), asked.ProjectID, asked.NodeID); err != nil {
		a.fail(w, r, "could not save the project's node selection", err)

		return
	}

	auth.WriteJSON(w, http.StatusOK, store.ProjectNode{ProjectID: asked.ProjectID, NodeID: asked.NodeID})
}

// TopicViewRequest retains absent and explicit-null fields separately.
type TopicViewRequest struct {
	Archived json.RawMessage `json:"archived,omitempty"`
	Stopped  json.RawMessage `json:"stopped,omitempty"`
}

// setTopicView records that the operator archived, unarchived, stopped or
// started a topic. The view itself is the hub's own — the node holds no
// opinion about it — but filing a sandboxed topic suspends its sandbox,
// archiving ends its relay leases, and starting a stopped topic restarts it.
func (a *API) setTopicView(w http.ResponseWriter, r *http.Request) {
	// Read raw fields, because a field that is
	// absent means "leave this alone" and one that is null means "clear it",
	// and a decoded *string cannot tell those apart — both come back nil.
	var asked TopicViewRequest
	if !read(w, r, &asked) {
		return
	}

	var patch store.TopicViewPatch
	topic, found, err := a.Store.FindTopic(r.Context(), r.PathValue("topicId"))
	if err != nil {
		a.fail(w, r, "could not read that topic", err)
		return
	}
	if !found || topic.NodeID != r.PathValue("nodeId") {
		auth.WriteJSON(w, http.StatusNotFound, auth.Problem{Error: "no such topic on this node"})
		return
	}
	if raw := asked.Archived; raw != nil {
		var archived bool
		// Anything that is not a boolean is not an instruction. The store never
		// sees it, and neither does the operator's list.
		if err := json.Unmarshal(raw, &archived); err == nil {
			patch.Archived = &archived
		}
	}
	if raw := asked.Stopped; raw != nil {
		var stopped bool
		if err := json.Unmarshal(raw, &stopped); err == nil {
			patch.Stopped = &stopped
		}
	}

	// Archive and its durable access epoch serialize with cloud resolve/mint/delivery.
	a.googleMu.Lock()
	view, err := a.Store.SetTopicView(
		r.Context(), r.PathValue("nodeId"), r.PathValue("topicId"), patch,
	)
	a.googleMu.Unlock()
	if errors.Is(err, lifecycle.ErrActiveOperation) || errors.Is(err, lifecycle.ErrIllegalTransition) {
		// Caller validation: the sandbox's lifecycle refused the restart Start
		// issues or the activation Unarchive issues, and the view is unchanged.
		current, _, readErr := a.Store.Lifecycle(r.Context(), topic.ID)
		if readErr != nil {
			a.fail(w, r, "could not read the topic's lifecycle", readErr)

			return
		}
		auth.WriteJSON(w, http.StatusConflict, auth.Problem{Error: filingRefusal(err, patch, current)})

		return
	}
	if err != nil {
		a.fail(w, r, "could not save the topic's archive and stop settings", err)

		return
	}
	if patch.Archived != nil && *patch.Archived {
		a.endRelayLeases("", r.PathValue("topicId"), "")
	}
	a.KickDrain(r.Context())

	auth.WriteJSON(w, http.StatusOK, view)
}

// filingRefusal states which filing change the sandbox's lifecycle refused and
// why: another operation is in progress, or the sandbox is in a state a restart
// does not start from.
func filingRefusal(err error, patch store.TopicViewPatch, current store.LifecycleSnapshot) string {
	action := "change the topic's filing"
	switch {
	case patch.Stopped != nil && !*patch.Stopped:
		action = "start the topic"
	case patch.Archived != nil && !*patch.Archived:
		action = "unarchive the topic"
	}
	if errors.Is(err, lifecycle.ErrActiveOperation) && current.Op != nil {
		return fmt.Sprintf("could not %s because its sandbox has a %s operation (%s) in progress — wait for it to finish, then %s again",
			action, current.Op.Kind, current.Op.ID, action)
	}
	if errors.Is(err, lifecycle.ErrActiveOperation) {
		return fmt.Sprintf("could not %s because its sandbox has an operation in progress — wait for it to finish, then %s again", action, action)
	}
	return fmt.Sprintf("could not %s because its sandbox is %s and a restart starts only a ready or stopped sandbox", action, current.State)
}

// refuseGithub turns a GitHub failure into the status it deserves.
//
// A GitHub that said no is the operator's problem — a token to replace, 400. A
// GitHub that said nothing is nobody's, 502.
func refuseGithub(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, errGithubRefused) {
		status = http.StatusBadRequest
	}

	auth.WriteJSON(w, status, auth.Problem{Error: err.Error()})
}

// fail is a 500: a sentence for the operator, and the error behind it in the
// hub's log.
//
// The sentence is all the browser gets, and it names a job rather than a cause
// — "could not draw that line" is equally true of a closed database, a
// constraint the caller broke, and a bug here. Somebody has to be able to tell
// which, and this is the only place that can: the error stops at this call, so
// a `fail` taking only the sentence threw the answer away. One did, and a
// browser-suite failure showing exactly that sentence could not be explained
// afterwards from anything the run had recorded.
//
// The method and the path, not the query and not the body: an id in a path is
// not a secret, and this hub's credentials travel in headers and cookies,
// which are not logged here.
func (a *API) fail(w http.ResponseWriter, r *http.Request, why string, err error) {
	a.log().Error(why, "method", r.Method, "path", r.URL.Path, "error", err)
	auth.WriteJSON(w, http.StatusInternalServerError, auth.Problem{Error: why})
}

// read decodes a bounded JSON body into target, answering the caller if it will
// not do.
//
// An empty body is an empty object: several endpoints here have a sensible
// answer for a request that says nothing.
func read(w http.ResponseWriter, r *http.Request, target any) bool {
	return readLimit(w, r, target, maxBody)
}

// readLimit is read with a bound of the endpoint's own.
func readLimit(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	raw, ok := bodyLimit(w, r, limit)
	if !ok {
		return false
	}

	if len(raw) == 0 {
		return true
	}

	if err := json.Unmarshal(raw, target); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable request"})

		return false
	}

	return true
}

// bodyLimit reads a bounded request body, answering the caller if it is too large.
func bodyLimit(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		auth.WriteJSON(w, http.StatusRequestEntityTooLarge,
			auth.Problem{Error: fmt.Sprintf("could not read request body (limit %d bytes)", limit)})

		return nil, false
	}

	return raw, true
}

// socketURL is the node's base URL as a WebSocket one.
//
// Same host, same port, same path — only the scheme differs, and it differs
// predictably. A node reached over plain HTTP is reached over ws; one reached
// over TLS is reached over wss.
func socketURL(base string) string {
	if after, found := strings.CutPrefix(base, "https://"); found {
		return "wss://" + after
	}

	return "ws://" + strings.TrimPrefix(base, "http://")
}

// readKnownFields is read that refuses a body naming a top-level field the
// request type does not declare. Caller validation: a client still sending a
// removed field gets an error rather than having its request silently narrowed.
func readKnownFields(w http.ResponseWriter, r *http.Request, target any) bool {
	raw, ok := bodyLimit(w, r, maxBody)
	if !ok {
		return false
	}
	if len(raw) == 0 {
		return true
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable request"})
		return false
	}
	known := map[string]bool{}
	typ := reflect.TypeOf(target).Elem()
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			known[name] = true
		}
	}
	for name := range fields {
		if !known[name] {
			auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: fmt.Sprintf("unknown field %q", name)})
			return false
		}
	}
	if err := json.Unmarshal(raw, target); err != nil {
		auth.WriteJSON(w, http.StatusBadRequest, auth.Problem{Error: "unreadable request"})
		return false
	}
	return true
}
