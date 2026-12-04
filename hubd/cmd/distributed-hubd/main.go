// Command distributed-hubd is the distributed-sbx hub daemon. It owns the operator's
// database, the nodes enrolled against it and the tunnels that reach them, and
// it serves the API the desktop app talks to.
//
// It serves no user interface. The desktop app is shipped separately and loads
// its page from its own `app://` origin, which is why this daemon is told its
// own public address, and any further browser origins it answers, rather than
// reading either off the request in front of it.
//
// Its API speaks plain HTTP; an optional separate listener terminates relay TLS.
// A hub is one password away from a shell on every
// enrolled machine, so it belongs behind something that terminates TLS, or on a
// network where everything already is — and it listens on loopback until an
// operator says otherwise.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/nodes"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/relay"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/crypt"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// version is overridden at build time via -ldflags.
var version = "dev"

// shutdownGrace bounds how long the server waits for in-flight requests after a
// signal.
const shutdownGrace = 5 * time.Second

// closeUnusedOnShutdown closes the server's connections that have not begun a
// request once Shutdown starts. net/http counts a connection in StateNew as
// active for five seconds (golang/go#22682), as long as shutdownGrace, so one
// preconnected browser socket or a connection an HTTP client dialled and never
// used fails the whole shutdown. A request whose first bytes arrive during
// shutdown is refused with its connection, as one on an idle connection is.
func closeUnusedOnShutdown(server *http.Server) {
	var mu sync.Mutex
	unused := map[net.Conn]struct{}{}
	closing := false
	server.ConnState = func(c net.Conn, state http.ConnState) {
		mu.Lock()
		switch {
		case state != http.StateNew:
			delete(unused, c)
		case !closing:
			unused[c] = struct{}{}
		default:
			// Accepted after the listener closed but before this hook ran.
			mu.Unlock()
			_ = c.Close() // the connection is discarded; its close error has no reader
			return
		}
		mu.Unlock()
	}
	server.RegisterOnShutdown(func() {
		mu.Lock()
		closing = true
		discarded := unused
		unused = nil
		mu.Unlock()
		for c := range discarded {
			_ = c.Close() // the connection is discarded; its close error has no reader
		}
	})
}

// readHeaderTimeout bounds how long a caller may take over its request headers.
// There is deliberately no write timeout: an attach socket lives as long as the
// operator is looking at a terminal.
const readHeaderTimeout = 10 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := runWith(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Stdin)
	stop()

	if err != nil {
		fmt.Fprintf(os.Stderr, "distributed-hubd: %v\n", err) //nolint:errcheck // nothing to do if stderr is gone
		os.Exit(1)
	}
}

// options is the daemon's configuration, all of it from flags, each of which
// defaults to an environment variable so that a systemd unit or a container can
// be configured without a command line.
type options struct {
	addr string
	db   string
	// dataDir holds the encryption key files. Empty is the database's
	// directory.
	dataDir string

	// dekFile is where the plaintext data encryption key is read from, if
	// anywhere. On Linux systemd unseals it through the TPM and places it at
	// $CREDENTIALS_DIRECTORY/hub-dek; the flag defaults there. Empty, or a path
	// that does not exist yet, is a hub with no key: its core API can run, while
	// secret operations and an explicitly enabled relay TLS listener require it.
	dekFile string

	// origins are the exact browser origins a self-served build of the web
	// bundle is loaded from, in development. Empty is the normal case: the
	// desktop app's `app://` origins are accepted without configuration.
	origins []string

	// publicURL is where this hub answers from outside. The app is told, so it
	// can show an operator the command that enrolls a node.
	publicURL   string
	relay       relay.Config
	relayListen string

	// tunnelHost is the interface a node's tunnel port binds to. Loopback unless
	// something else on this machine genuinely has to reach a node's API
	// directly, because that port carries the node's API without the node's
	// authentication in front of it.
	tunnelHost string

	githubAPI string
	// registryOrigins is where a registry host's API answers, when it is not
	// https on the host itself: one `host=origin` per entry. A hub behind a
	// mirror of Docker Hub is told so here, and it is how a fixture stands the
	// registry on loopback. Unset is the ordinary topology.
	registryOrigins []string
	// githubWeb is where GitHub's OAuth endpoints are, which is a different host
	// from its REST API — on real GitHub and on an Enterprise one alike.
	githubWeb string
	// githubClientID is the OAuth app the device flow authorizes. Empty is a hub
	// that only offers pasting a token.
	githubClientID        string
	nodeTTL               time.Duration
	fleetApprovalLifetime time.Duration
}

// run holds the whole command so it can be exercised without a subprocess:
// everything it touches arrives as an argument.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runWith(ctx, args, stdout, stderr, os.Stdin)
}

// runWith is run with the standard input named, so the one verb that reads a
// secret from it can be exercised without a subprocess.
func runWith(
	ctx context.Context, args []string, stdout, stderr io.Writer, stdin io.Reader,
) error {
	// The tree is built without a context and given one here: ExecuteContext is
	// what puts it on the command every RunE reads with cmd.Context(). The
	// linter cannot see through that indirection.
	// Never nil. Cobra reads os.Args when its arguments are nil, so a caller
	// meaning "no arguments" would hand this process's own command line to the
	// tree — in a test, the go runner's -test.timeout and friends.
	if args == nil {
		args = []string{}
	}

	//nolint:contextcheck // see above
	if err := setup.LoadServeEnv(newRoot(io.Discard, io.Discard, stdin), args); err != nil {
		return err //nolint:wrapcheck // already names the file
	}

	//nolint:contextcheck // see above
	root := newRoot(stdout, stderr, stdin)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(stderr)

	// Returned as it is, not wrapped. What comes back is either the error a
	// RunE already described or cobra's own sentence about a flag, and main
	// prints it behind "distributed-hubd: " — a wrapper here would only add a
	// second prefix to a finished sentence.
	//nolint:wrapcheck // see above
	return root.ExecuteContext(ctx)
}

// serve runs the hub until a signal or a fatal server error.
func serve(ctx context.Context, opts options, stdout io.Writer) error {
	desired, err := opts.configuration()
	if err != nil {
		return err
	}

	// SQLite opens an empty path as a private temporary database, which is a
	// hub that comes up, mints a new password, prints it, and keeps none of it
	// — and looks exactly like a working one until it is restarted. An unset
	// variable in a unit file should not produce that.
	if opts.db == "" {
		return errors.New("database path required: set --db or DISTRIBUTED_DB")
	}

	if err := requireAbsoluteDatabase(opts.db); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(opts.db), 0o700); err != nil {
		return fmt.Errorf("create database directory: %w", err)
	}

	dataDir, err := dataDirectory(opts.dataDir, opts.db)
	if err != nil {
		return err
	}
	opts.dataDir = dataDir
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}

	// Load the data encryption key, if there is one to load. On Linux the hub
	// reads a plaintext DEK from a file systemd unsealed through the TPM into
	// $CREDENTIALS_DIRECTORY/hub-dek; on macOS it unwraps the Keychain-wrapped DEK
	// in the data directory, so no plaintext DEK ever touches the disk. Which of
	// those two happens is resolveCipher's build-tagged decision. Either way the
	// hub never generates or wraps a key itself; that is setup's job. A missing
	// key permits the core hub to run with a nil cipher. Secret operations return
	// ErrSecretsUnavailable rather than plaintext; enabling relay TLS requires it.
	cipher, err := resolveCipher(opts.dekFile, opts.dataDir)
	if err != nil {
		return fmt.Errorf("load the encryption key: %w", err)
	}

	githubWeb := opts.githubWeb
	// Configuration default: programmatic callers omit the same flag the CLI defaults.
	if githubWeb == "" {
		githubWeb = api.GithubWeb
	}
	// Caller validation: the GitHub web instance names project identities.
	if _, err := projectidentity.CanonicalInstance(githubWeb); err != nil {
		return fmt.Errorf("GitHub web instance: %w", err)
	}
	hubStore, err := store.Open(ctx, opts.db, cipher, opts.fleetApprovalLifetime)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	defer hubStore.Close() //nolint:errcheck // the shutdown path below reports it
	// The pollers, the reaper and the janitor below query the store until
	// they return, so every path out of here waits for them before the store
	// closes.
	var background sync.WaitGroup
	defer background.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop() // background users stop before the store closes, including early failures
	configuration, err := hubStore.ReconcileConfiguration(ctx, desired, validateConfiguration)
	if err != nil {
		return fmt.Errorf("reconcile hub configuration: %w", err)
	}
	opts.applyConfiguration(configuration.Accepted)
	if err := opts.relay.CheckListener(opts.relayListen); err != nil {
		return fmt.Errorf("relay listener configuration: %w", err)
	}
	config := auth.Config{Origins: opts.origins}
	if len(configuration.Differences) != 0 {
		if err := write(stdout, "hub configuration: %d desired changes pending; accepted configuration remains in use; run distributed-doctor fix hubd.config.accepted\n", len(configuration.Differences)); err != nil {
			return err
		}
	}
	if err := introduce(ctx, hubStore, stdout); err != nil {
		return err
	}

	way, err := auth.New(hubStore, config)
	if err != nil {
		return fmt.Errorf("initialize authentication: %w", err)
	}

	origins, err := registryOrigins(opts.registryOrigins)
	if err != nil {
		return err
	}

	registry := nodes.NewRegistry()
	// Tunnels own listening ports, and a port that outlives this process keeps
	// the next start from binding. This runs before the store closes, and both
	// run however the daemon leaves.
	defer registry.CloseAll()

	hub := &api.API{
		Store:     hubStore,
		Nodes:     registry,
		Auth:      way,
		GithubAPI: opts.githubAPI,
		GithubWeb: opts.githubWeb,

		RegistryOrigins: origins,

		GithubClientID: opts.githubClientID,

		PublicURL:  opts.publicURL,
		AppOrigins: opts.origins,
		Version:    version,
	}
	if opts.relay.Host != "" {
		hub.Relay = &relay.Leases{Config: opts.relay, Store: hubStore, Nodes: registry}
		defer hub.Relay.Close()
		background.Go(func() { hub.Relay.Run(ctx) })
	}

	// What a node says to the hub, on the tunnel it dialled rather than on the
	// operator's port. It is a different surface with a different set of
	// answers, and it is deliberately not reachable from a browser.
	enroller := &nodes.Enroller{
		Store: hubStore, Registry: registry, Host: opts.tunnelHost,
		Reports:      hub.ReportsForConnection,
		OnDisconnect: hub.CancelFleetConnection,
		// A reconnecting node is owed reconciliation first, then whatever
		// queued while it was away.
		OnConnect: hub.NodeConnected,
	}
	// What the last run committed and did not get delivered: the operations a
	// crash between commit and first delivery would otherwise strand. Counted
	// before the kick, because the kick is what makes the count go away, and
	// said in the announcement below so an operator can see the recovery rather
	// than infer it.
	//
	// A fresh process works whatever backlog needs no node — nodes have not
	// reconnected yet, so what the last process committed and died on is
	// actually delivered by the OnConnect kick above, per node, as each comes
	// back.
	backlog := startupBacklog(ctx, hubStore)
	hub.KickDrain(ctx)
	hub.StartRelayMaintenance(ctx)
	// Every path out of here stops the drains before the store closes. This one
	// catches the failures: it is registered after the store's own defer, so it
	// runs before it, and `Shutdown` returning an error used to skip stopping
	// altogether — which is the shape of failure most likely to leave a drain
	// running, since a node that is slow to answer is what makes shutdown time
	// out in the first place. Stopping twice is nothing; the ordinary path below
	// does it while there is still something to report.
	defer hub.Stop()

	root := http.NewServeMux()
	// A node is not a browser: it sends no Origin, presents its own credential
	// and speaks a binary protocol, so it is mounted outside the CORS wrapper
	// that exists to decide which pages may read the hub's answers.
	root.Handle(nodes.Path, enroller)
	root.Handle("/", config.CORS(headers(hub.Handler())))

	// Bound before the reaper starts, so an address already in use fails here
	// rather than after the hub has begun changing the database.
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", opts.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", opts.addr, err)
	}
	defer listener.Close() //nolint:errcheck // the server closes it; this is for the early-return paths
	var relayListener net.Listener
	var relayServer *http.Server
	if opts.relayListen != "" {
		host := strings.Split(opts.relay.Host, ":")[0]
		browserCA, _, err := hubStore.RelayAuthorities(ctx, host)
		if err != nil {
			return fmt.Errorf("initialize relay TLS: %w", err)
		}
		raw, err := lc.Listen(ctx, "tcp", opts.relayListen)
		if err != nil {
			return fmt.Errorf("listen for relay TLS on %s: %w", opts.relayListen, err)
		}
		// The callback uses each handshake's context, not this startup context.
		relayListener = tls.NewListener(raw, hub.Relay.TLSConfig(browserCA)) //nolint:contextcheck // connection-scoped context
		defer relayListener.Close()                                          //nolint:errcheck // closed by Shutdown; early returns also release it
		relayServer = &http.Server{Handler: hub.Relay.TLSHandler(), ReadHeaderTimeout: readHeaderTimeout}
		closeUnusedOnShutdown(relayServer)
		defer relayServer.Close() //nolint:errcheck // bounds requests on every early-return path
		if err := write(stdout, "relay TLS listening on %s\n", relayListener.Addr().String()); err != nil {
			return err
		}
	}

	reaper := &nodes.Reaper{Store: hubStore, Registry: registry, TTL: opts.nodeTTL}
	reaper.OnForget = func(ctx context.Context, id string) {
		if hub.Relay != nil {
			hub.Relay.End("", "", id)
		}
	}
	background.Go(func() { reaper.Run(ctx) })

	if err := write(stdout, "%s", announcement(opts, listener.Addr().String(), backlog)); err != nil {
		return err
	}

	var handler http.Handler = root
	if hub.Relay != nil {
		handler = hub.Relay.Router(handler)
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	closeUnusedOnShutdown(server)
	defer server.Close() //nolint:errcheck // releases requests if either server fails

	errc := make(chan error, 2)
	go func() { errc <- server.Serve(listener) }()
	if relayServer != nil {
		go func() { errc <- relayServer.Serve(relayListener) }()
	}

	select {
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("serve: %w", err)
		}
	case <-ctx.Done():
	}

	// The tunnels go first: a node holds its socket open indefinitely, so
	// waiting on them would be waiting forever.
	if hub.Relay != nil {
		hub.Relay.Close()
	}
	registry.CloseAll()

	// WithoutCancel, because by this point ctx is usually already cancelled —
	// that is why we are shutting down — and the grace period still needs to run.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()

	var relayShutdown error
	if relayServer != nil {
		relayShutdown = relayServer.Shutdown(shutdownCtx)
	}
	if err := errors.Join(server.Shutdown(shutdownCtx), relayShutdown); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}

	// After the listener and before the database: a drain outlives the answer
	// that started it, so this waits for the last one rather than closing the
	// store underneath it.
	hub.Stop()
	stop()
	background.Wait()

	if err := hubStore.Close(); err != nil {
		return fmt.Errorf("close the database: %w", err)
	}

	return nil
}

// introduce sets this hub up on its very first run by minting a password and
// printing it once.
//
// It is never printed again and never stored in the clear. An operator who
// misses it does not have to start over, though: `distributed-hubd password`
// sets a new one against the same database, which is what makes losing this line
// a nuisance rather than the end of the fleet.
func introduce(ctx context.Context, hubStore *store.Store, stdout io.Writer) error {
	known, err := hubStore.HasOperator(ctx)
	if err != nil {
		return fmt.Errorf("read the operator: %w", err)
	}
	if known {
		return nil
	}

	password, err := auth.GeneratePassword()
	if err != nil {
		return fmt.Errorf("mint a password: %w", err)
	}

	hashed, err := auth.HashPassword(password)
	if err != nil {
		return fmt.Errorf("hash the password: %w", err)
	}

	if err := hubStore.SetOperatorPassword(ctx, hashed); err != nil {
		return fmt.Errorf("set the password: %w", err)
	}

	return write(stdout, "\n  This hub's password, shown once:  %s\n\n", password)
}

// startupBacklog is the announcement's line about work the last run left
// undelivered, or empty when there is none. An unreadable queue is said out
// loud rather than counted as nothing: a hub that cannot read its own delivery
// queue is a hub whose operations are going nowhere, and silence there is the
// worst of the three answers.
func startupBacklog(ctx context.Context, hubStore *store.Store) string {
	pending, err := hubStore.PendingLifecycleDeliveries(ctx)
	if err != nil {
		return fmt.Sprintf("the delivery queue could not be read: %v", err)
	}
	if len(pending) == 0 {
		return ""
	}

	return fmt.Sprintf(
		"%d operation(s) left undelivered by the last run; asking their nodes now", len(pending),
	)
}

// announcement is what the hub tells the operator on the way up: what it is
// doing, and — more usefully — what it is not.
//
// It is built whole and written once, so that what an operator reads is one
// announcement rather than lines arriving among the first node's log entries.
func announcement(opts options, addr, backlog string) string {
	lines := []string{
		fmt.Sprintf("hub %s serving on http://%s", version, addr),
		fmt.Sprintf("nodes enrol at ws://%s%s", addr, nodes.Path),
		fmt.Sprintf("database %s", opts.db),
		fmt.Sprintf("data directory %s", opts.dataDir),
	}
	if backlog != "" {
		lines = append(lines, backlog)
	}
	if opts.relay.Host == "" {
		lines = append(lines, "relay off")
	} else {
		lines = append(lines, "relay "+opts.relay.Scheme+"://*."+opts.relay.Host+
			": route wildcard DNS and, for HTTPS, a wildcard certificate to hubd; local HTTP Secure-cookie support depends on the browser")
	}

	// The two misconfigurations nothing else reports until an operator is
	// staring at a screen that cannot talk to anything.
	if len(opts.origins) == 0 {
		lines = append(lines, "no origins configured: only the desktop app can reach this hub. "+
			"Pass --origins only for a self-served build of the web bundle.")
	} else {
		lines = append(lines, "answering browser origins "+strings.Join(opts.origins, ", "))
	}

	if opts.publicURL == "" {
		lines = append(lines, "no public URL configured: the app cannot show an operator "+
			"how to enrol a node. Pass --public-url with the address this hub "+
			"answers on from outside.")
	} else {
		lines = append(lines, "public URL "+opts.publicURL)
	}

	return strings.Join(lines, "\n") + "\n"
}

// headers are true of every answer this hub gives, so they are said once here
// rather than by each of them: no guessing at content types, no hub URL handed
// to whatever a page links to, and no putting this hub inside another page.
func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")

		next.ServeHTTP(w, r)
	})
}

// write puts a line in front of the operator, treating a failed write as fatal:
// a daemon whose output is going nowhere should not silently carry on.
func write(w io.Writer, format string, args ...any) error {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}

// list splits a comma-separated flag, ignoring the empty pieces a trailing
// comma or a stray space leaves behind.
func list(value string) []string {
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			items = append(items, trimmed)
		}
	}

	return items
}

// loadCipher builds the column cipher from the DEK file, or returns nil when
// there is no key to load. A named file that does not exist yet is the
// not-yet-bootstrapped hub — nil, run degraded — while a named file the hub
// cannot read or that is the wrong size is an error, because an operator who
// pointed at a key meant for it to work.
func loadCipher(path string) (*crypt.Cipher, error) {
	if path == "" {
		return nil, nil //nolint:nilnil // no key configured is a real, non-error state
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil //nolint:nilnil // the file is not there yet; run degraded
	}

	cipher, err := crypt.LoadDEKFile(path)
	if err != nil {
		return nil, fmt.Errorf("load DEK: %w", err)
	}

	return cipher, nil
}

// dekFileDefault is where the DEK is read from when the flag and its environment
// variable say nothing: the credential systemd unseals for the unit, if the hub
// is running under one. Empty otherwise, which is a hub with no key.
func dekFileDefault() string {
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		return filepath.Join(dir, "hub-dek")
	}

	return ""
}

// registryOrigins turns the `host=origin` settings into the map the API reads.
// A malformed entry stops the daemon: a hub that quietly ignored one would ask
// the real registry with a credential meant for somewhere else.
//
// The credential travels on these requests, so an origin has to be https —
// except on loopback, where the fixtures that stand a registry on 127.0.0.1
// live and nothing leaves the machine. A plaintext origin anywhere else would
// put the operator's registry PAT on the wire in the clear.
func registryOrigins(settings []string) (map[string]string, error) {
	if len(settings) == 0 {
		return nil, nil
	}
	origins := make(map[string]string, len(settings))
	for _, setting := range settings {
		host, origin, ok := strings.Cut(setting, "=")
		if !ok || host == "" || origin == "" {
			return nil, fmt.Errorf("registry origin %q is not host=origin", setting)
		}
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return nil, fmt.Errorf("registry origin %q is not a URL", origin)
		}
		if parsed.Scheme != "https" && !loopbackOrigin(parsed) {
			return nil, fmt.Errorf(
				"registry origin %q is not https: the registry credential would travel in the clear", origin,
			)
		}
		origins[host] = origin
	}

	return origins, nil
}

// loopbackOrigin is whether a URL names this machine, which is the one place
// a plaintext registry origin is allowed.
func loopbackOrigin(origin *url.URL) bool {
	host := origin.Hostname()
	if host == "localhost" {
		return true
	}
	address, err := netip.ParseAddr(host)

	return err == nil && address.IsLoopback()
}

// env is an environment variable, or a fallback when it is unset or empty.

// envList is the comma-separated form of a repeatable setting, for the
// environment file an installed hub is configured by. Unset is no entries.
func envList(name string) []string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return nil
	}
	entries := []string{}
	for entry := range strings.SplitSeq(value, ",") {
		if entry = strings.TrimSpace(entry); entry != "" {
			entries = append(entries, entry)
		}
	}

	return entries
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}

	return fallback
}

// envDuration is the same, for a setting that is one. Unset is the fallback;
// set to something that is not a duration is an error, because the alternative
// is a hub that quietly runs with a setting its operator did not ask for.
func envDuration(name string, fallback time.Duration) (time.Duration, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}

	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}

	return parsed, nil
}

// requireAbsoluteDatabase refuses a relative database path.
//
// It defends the disk: the database, and the encryption key files when no data
// directory is set, would land wherever the command happened to run from — the
// operator's shell one day, / under a unit the next — so a hub would serve from
// one directory and a `reset` or a `password` run from elsewhere would work on
// another, or make one. Every verb that opens or deletes the database goes
// through this: serve, reset, setup, and password and recover through
// databaseFor.
func requireAbsoluteDatabase(db string) error {
	if filepath.IsAbs(db) {
		return nil
	}

	return fmt.Errorf(
		"the database path %q is relative: --db (or DISTRIBUTED_DB) must be an absolute path",
		db,
	)
}

// dataDirectory is where the hub keeps its encryption key files:
// the configured data directory, or the database's directory when none is set.
// The database path must already be absolute.
//
// A relative data directory is refused for the reason requireAbsoluteDatabase
// gives: it would resolve against whatever directory the command ran from.
func dataDirectory(dataDir, db string) (string, error) {
	if dataDir == "" {
		return filepath.Dir(db), nil
	}
	if !filepath.IsAbs(dataDir) {
		return "", fmt.Errorf(
			"the data directory %q is relative: --data-dir (or DISTRIBUTED_DATA_DIR) must be an absolute path",
			dataDir,
		)
	}

	return filepath.Clean(dataDir), nil
}

// defaultDatabasePath is where the hub remembers everything. Under the
// operator's home directory, beside the node daemon's state, because that is
// what a hub started by hand runs as; a packaged one is pointed elsewhere by its
// unit file.
func defaultDatabasePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		// No home directory and no --db is a hub with nowhere of its own to put
		// a database. This relative name is
		// refused by serve, which says which flag to set.
		return "hub.db"
	}

	return filepath.Join(home, ".distributed", "hub.db")
}

// reset throws away this hub's database.
//
// Everything the hub is: the operator's password, the linked GitHub account,
// every node's record and credential, and every topic. The nodes are not told —
// there is nobody left to tell them — so each one has to be reset and enrolled
// again, which is what `distributed-node reset` is for.
//
// It is an operator's deliberate wipe, not an upgrade step. It was one once:
// v2.0.0 moved topics off the daemons that used to own them, and rather than
// carry two shapes of everything for one change of mind about who owns a word,
// that release's upgrade was stop both daemons, reset both, enrol again. That
// is not how upgrades work now — the schema is migrated forward and a release
// that discards anything says so — so nothing but an operator should reach for
// this.
//
// The daemon must not be running: SQLite would let the file go and the process
// would carry on writing to a handle nobody can find.
func reset(db string, stdout io.Writer) error {
	// An empty --db is as unnamed as a stray argument. It is what a unit file or
	// a script produces from an unset variable, and it does not mean "the
	// default": every path below is built from it, so it would delete `-wal`
	// and `-shm` in whatever directory this was run from, report that the hub
	// will start empty, and leave the real database exactly where it was.
	if db == "" {
		return errors.New("no database to delete: name one with --db")
	}

	if err := requireAbsoluteDatabase(db); err != nil {
		return err
	}

	// The journal and the write-ahead log go too. Leaving them behind a deleted
	// database is how a "fresh" hub comes up with somebody's old rows in it.
	deleted := false
	for _, path := range []string{db, db + "-wal", db + "-shm", db + "-journal"} {
		switch err := os.Remove(path); {
		case err == nil:
			deleted = true
			if _, err := fmt.Fprintf(stdout, "deleted %s\n", path); err != nil {
				return fmt.Errorf("write output: %w", err)
			}
		case errors.Is(err, iofs.ErrNotExist):
		default:
			return fmt.Errorf("delete %s: %w", path, err)
		}
	}

	// Said out loud, because "nothing was there" and "it is gone" look the same
	// from the outside and mean opposite things: an operator who mistyped --db
	// would otherwise restart the hub and meet their old database.
	if !deleted {
		if _, err := fmt.Fprintf(stdout, "nothing at %s\n", db); err != nil {
			return fmt.Errorf("write output: %w", err)
		}
	}

	if _, err := fmt.Fprintf(stdout,
		"this hub will start empty: set a password, enrol the nodes again\n"); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}
