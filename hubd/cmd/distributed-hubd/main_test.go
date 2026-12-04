package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
)

// The command is the only place the hub is assembled, so this is where the
// assembled thing is proved: a real daemon on a real port, a real login with the
// password it printed, and a real enrollment socket answering on the side.

// A first start hashes the minted password with scrypt before it says
// anything, and the package runs its hubs in parallel, so nine of those hashes
// contend at once. Under the race detector on a loaded machine that is well
// past ten seconds — the whole `make test` has missed it — so a start waits on
// a budget of its own.
const startBudget = 60 * time.Second

// Shutdown is bounded by the product's own grace, five seconds, after which
// the daemon is expected to have stopped whatever the load: a shutdown that
// takes longer is the product's failure, and this deadline is there to see it.
const shutdownBudget = 10 * time.Second

const appOrigin = "http://localhost:5173"

func TestVersionFlagPrintsVersion(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	if err := run(t.Context(), []string{"--version"}, &stdout, &stderr); err != nil {
		t.Fatalf("run: %v", err)
	}

	if got := strings.TrimSpace(stdout.String()); got != version {
		t.Errorf("stdout = %q, want %q", got, version)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

// The bare binary is help and nothing else, and it says so successfully: the
// root has no Run, so there is no daemon behind it any more.
//
// Worth pinning because it is the one quiet way this break can bite. A wrong
// flag fails loudly, but an ExecStart or a supervisor entry still running the
// binary with no verb now exits 0 without serving, which looks like health to
// whatever is watching. If that is ever to change, it should change on purpose.
func TestTheBareBinaryPrintsHelpAndDoesNotServe(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if err := run(t.Context(), []string{}, &stdout, &stderr); err != nil {
		t.Fatalf("run with no arguments: %v", err)
	}

	said := stdout.String()
	for _, want := range []string{"serve", "setup", "password", "reset", "Usage:"} {
		if !strings.Contains(said, want) {
			t.Errorf("help did not mention %q; it said %q", want, said)
		}
	}
	// Nothing was served, so nothing announced an address or a token.
	if strings.Contains(said, "serving on") {
		t.Errorf("the bare binary served: %q", said)
	}
}

func TestUnknownFlagIsAnError(t *testing.T) {
	t.Parallel()

	if err := run(t.Context(), []string{"serve", "--nope"}, io.Discard, io.Discard); err == nil {
		t.Fatal("run with an unknown flag: got nil, want failure")
	}
}

func TestPositionalArgumentsAreAnError(t *testing.T) {
	t.Parallel()

	args := []string{"serve", "--addr", "127.0.0.1:0", "--", "please"}
	if err := run(t.Context(), args, io.Discard, io.Discard); err == nil {
		t.Fatal("run with positional arguments: got nil, want failure")
	}
}

func TestAnUnusableAddressIsAnError(t *testing.T) {
	t.Parallel()

	args := append([]string{"serve", "--addr", "127.0.0.1:not-a-port"}, hubdArgs(t, storetest.New(t))...)
	if err := run(t.Context(), args, io.Discard, io.Discard); err == nil {
		t.Fatal("serve on a bad address: got nil, want failure")
	}
}

func TestALogLevelThatIsNotOneIsAnError(t *testing.T) {
	t.Parallel()

	args := append([]string{"serve", "--log-level", "chatty"}, hubdArgs(t, storetest.New(t))...)
	err := run(t.Context(), args, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("serve with a log level that is not one: got nil, want failure")
	}
	if !strings.Contains(err.Error(), "chatty") {
		t.Errorf("error = %v, want it to name the level it refused", err)
	}
}

// A Homebrew hub is configured by the file its service names with --env-file,
// and what that file says reaches the flags the way an environment would: a
// level that is not one is refused naming the file's word. The environment and
// an explicit flag each win over it, in that order.
//
// Not parallel: loading the file sets environment variables, which the whole
// process shares. t.Setenv puts each back afterwards.
func TestServeReadsTheEnvFileItIsNamed(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "hubd.env")
	if err := os.WriteFile(envFile, []byte("DISTRIBUTED_LOG=chatty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	database := hubdArgs(t, storetest.New(t))

	for _, tc := range []struct {
		name, environment string
		flags             []string
		want              string
	}{
		{name: "the file", want: "chatty"},
		{name: "the environment over the file", environment: "noisy", want: "noisy"},
		{name: "a flag over both", environment: "noisy", flags: []string{"--log-level", "loud"}, want: "loud"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DISTRIBUTED_LOG", tc.environment)

			// An address nothing can bind, so a level that went unread fails
			// here rather than serving.
			args := append(append([]string{"serve", "--env-file", envFile, "--addr", "127.0.0.1:not-a-port"}, database...),
				tc.flags...)
			err := run(t.Context(), args, io.Discard, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("serve refused with %v, want the level %q named", err, tc.want)
			}
		})
	}
}

// A packaged hub is configured by the environment — its unit reads an
// `EnvironmentFile`, its container is handed `-e` — so a setting given there and
// misspelled has to be heard. Silently keeping the built-in value would leave a
// hub forgetting nodes on a schedule its operator did not choose and cannot see.
//
// Not parallel: it sets an environment variable, which the whole process shares.
func TestADurationTheEnvironmentGotWrongIsAnError(t *testing.T) {
	t.Setenv("DISTRIBUTED_NODE_TTL", "a fortnight")

	err := run(t.Context(), append([]string{"serve"}, hubdArgs(t, storetest.New(t))...),
		io.Discard, io.Discard)
	if err == nil {
		t.Fatal("got nil, want a refusal")
	}
	if !strings.Contains(err.Error(), "DISTRIBUTED_NODE_TTL") {
		t.Fatalf("failed with %v, want the variable named", err)
	}
}

// And the other verbs still work with the same broken variable, which is the
// half that is easy to lose: `serve`'s flags are declared on every invocation,
// so the value is parsed whatever was asked for, and only the daemon is
// supposed to care that it did not parse.
//
// A reset with nothing to delete is enough — it reaches the verb's own output
// rather than failing at the parse, which is the distinction being drawn.
//
// Not parallel: it sets an environment variable, which the whole process shares.
func TestADurationTheEnvironmentGotWrongStopsOnlyTheDaemon(t *testing.T) {
	t.Setenv("DISTRIBUTED_NODE_TTL", "a fortnight")

	var out bytes.Buffer
	db := filepath.Join(t.TempDir(), "hub.db")
	if err := run(t.Context(), []string{"reset", "--db", db}, &out, io.Discard); err != nil {
		t.Fatalf("reset refused to run over a bad TTL: %v", err)
	}
	if !strings.Contains(out.String(), "nothing at "+db) {
		t.Errorf("reset said %q, want it to have looked for the database", out.String())
	}
}

// An origin that is not one is refused before the hub opens a socket, because
// a hub that starts and then answers nobody is worse than one that says why.
func TestAnOriginThatIsNotOneIsRefused(t *testing.T) {
	t.Parallel()

	err := run(t.Context(), append([]string{
		"serve",
		"--addr", "127.0.0.1:0",
		"--origins", "app.example",
	}, hubdArgs(t, storetest.New(t))...), io.Discard, io.Discard)
	if err == nil {
		t.Fatal("got nil, want a refusal")
	}
	if !strings.Contains(err.Error(), "needs an http or https scheme") {
		t.Fatalf("failed with %v, want the scheme to be the complaint", err)
	}
}

// syncBuffer collects the daemon's stdout while it runs on another goroutine.
type syncBuffer struct {
	writes chan string
}

func newSyncBuffer() *syncBuffer { return &syncBuffer{writes: make(chan string, 16)} }

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.writes <- string(p)

	return len(p), nil
}

var (
	listening = regexp.MustCompile(`serving on http://(\S+)`)
	minted    = regexp.MustCompile(`shown once:\s+(\S+)`)
)

// waitUntilListening reads stdout until the hub says where it is, and returns
// everything it said on the way. Both the address and the password default to
// something the operator cannot know in advance, so this announcement is the
// only way either is learnt — by a person or by this test.
func (b *syncBuffer) waitUntilListening(t *testing.T) (addr, said string) {
	t.Helper()

	var seen strings.Builder
	for {
		select {
		case chunk := <-b.writes:
			seen.WriteString(chunk)
			if match := listening.FindStringSubmatch(seen.String()); match != nil {
				return match[1], seen.String()
			}
		case <-time.After(startBudget):
			t.Fatalf("timed out waiting for the hub to listen; saw %q", seen.String())

			return "", ""
		}
	}
}

// hub is a running daemon and what it told the operator.
type hub struct {
	t        *testing.T
	addr     string
	client   *http.Client
	said     string
	password string
	stop     context.CancelFunc
	done     chan error
	stopped  bool
	// database is the --db argument the hub was started with, or empty.
	database string
}

// start runs the daemon against a database of the test's choosing, so that a
// second start can be given the first one's.
func start(t *testing.T, database []string, extra ...string) *hub {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	stdout := newSyncBuffer()
	done := make(chan error, 1)

	args := append(append([]string{
		"serve",
		"--addr", "127.0.0.1:0",
		"--origins", appOrigin,
		"--public-url", "https://hub.example",
	}, database...), extra...)

	go func() { done <- run(ctx, args, stdout, io.Discard) }()

	addr, said := stdout.waitUntilListening(t)

	// A transport of its own: closing any httptest.Server closes the idle
	// connections of http.DefaultTransport under parallel tests.
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	h := &hub{database: databaseArgument(database), t: t, addr: addr, client: &http.Client{Transport: transport}, said: said, stop: cancel, done: done}
	if match := minted.FindStringSubmatch(said); match != nil {
		h.password = match[1]
	}

	t.Cleanup(h.shutDown)

	return h
}

// hubdArgs names d to a hubd run in this process. run reads the process
// environment, which parallel tests share, so a database that needs environment
// entries cannot be handed to it this way.
func hubdArgs(t *testing.T, d storetest.Database) []string {
	t.Helper()
	args, env := d.Hubd()
	if len(env) != 0 {
		t.Fatalf("the hub test database needs the environment %q, which a hubd run in process cannot be given", env)
	}
	return args
}

// shutDown signals the daemon the way a service manager does, and insists it
// goes. A test may call it to hand the database to a second start; the cleanup
// then has nothing left to do.
func (h *hub) shutDown() {
	h.t.Helper()

	if h.stopped {
		return
	}
	h.stopped = true

	h.stop()

	select {
	case err := <-h.done:
		if err != nil {
			h.t.Errorf("run returned %v, want nil after cancellation", err)
		}
		// A store query made after the store closed recreates these two
		// files, so finding one means background work outlived run.
		if h.database != "" {
			for _, suffix := range []string{"-wal", "-shm"} {
				if _, err := os.Stat(h.database + suffix); err == nil {
					h.t.Errorf("%s exists after run returned: a query ran after the store closed",
						filepath.Base(h.database+suffix))
				}
			}
		}
	case <-time.After(shutdownBudget):
		h.t.Fatal("the hub did not stop when it was told to")
	}
}

// logIn is the whole way in, over a cross-origin request, exactly as the app
// makes it.
func (h *hub) logIn(password string) (string, int) {
	h.t.Helper()

	body := strings.NewReader(`{"password":` + quote(password) + `}`)

	request, err := http.NewRequestWithContext(h.t.Context(), http.MethodPost,
		"http://"+h.addr+"/api/auth/password", body)
	if err != nil {
		h.t.Fatalf("build the login: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", appOrigin)

	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatalf("log in: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	var session struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(response.Body).Decode(&session)

	return session.Token, response.StatusCode
}

func quote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}

	return string(encoded)
}

// get makes an authenticated cross-origin request, the way the app does.
func (h *hub) get(path, token string, into any) int {
	h.t.Helper()

	request, err := http.NewRequestWithContext(h.t.Context(), http.MethodGet,
		"http://"+h.addr+path, nil)
	if err != nil {
		h.t.Fatalf("build the request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	response, err := h.client.Do(request)
	if err != nil {
		h.t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = response.Body.Close() }()

	if into != nil {
		if err := json.NewDecoder(response.Body).Decode(into); err != nil {
			h.t.Fatalf("GET %s: unreadable answer: %v", path, err)
		}
	}

	return response.StatusCode
}

func TestAFirstRunMintsAPasswordThatOpensTheAPI(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))

	if h.password == "" {
		t.Fatalf("no password was printed; the hub said %q", h.said)
	}

	// Closed to a caller with nothing, which is what makes a hub safe to put
	// behind a proxy at all.
	if status := h.get("/api/nodes", "", nil); status != http.StatusUnauthorized {
		t.Errorf("GET /api/nodes without a token = %d, want 401", status)
	}

	token, status := h.logIn(h.password)
	if status != http.StatusOK || token == "" {
		t.Fatalf("logging in with the printed password = %d", status)
	}

	var listed []api.NodeView
	if status := h.get("/api/nodes", token, &listed); status != http.StatusOK {
		t.Fatalf("GET /api/nodes = %d, want 200", status)
	}
	if len(listed) != 0 {
		t.Errorf("a fresh hub already knows nodes: %+v", listed)
	}
}

// A client may open a connection and send nothing on it: a browser preconnects,
// and Go's HTTP transport keeps a connection it dialled for a request another
// connection served. net/http's Shutdown counts such a connection as active
// for five seconds, the whole shutdown grace, so the daemon must close it.
func TestAnUnusedConnectionDoesNotHoldUpShutdown(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))
	var dialer net.Dialer
	connection, err := dialer.DialContext(t.Context(), "tcp", h.addr)
	if err != nil {
		t.Fatalf("dial the hub: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	// The server accepts connections in order, so an answer on a later
	// connection means the unused one was accepted before shutdown starts.
	if status := h.get("/api/nodes", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/nodes without a token = %d, want 401", status)
	}

	h.shutDown()
}

// The password is minted once, not once per start. A hub that reset its
// password on every restart would be a hub whose password is whatever is in the
// last log.
func TestASecondStartKeepsTheFirstOnesPassword(t *testing.T) {
	t.Parallel()

	db := hubdArgs(t, storetest.New(t))

	first := start(t, db)
	password := first.password
	// Stopped here rather than at cleanup: the second start opens the same
	// database, and two hubs holding one file is not what this is about.
	first.shutDown()

	second := start(t, db)

	if strings.Contains(second.said, "shown once") {
		t.Errorf("the second start printed a password: %q", second.said)
	}
	if _, status := second.logIn(password); status != http.StatusOK {
		t.Errorf("the first password no longer works: %d", status)
	}
}

// The public URL is the operator's to give, and the app's to display. Nothing
// derives it, which is the point: the address the browser used to get here may
// be a proxy's and mean nothing to a node.
func TestTheAppIsToldWhereANodeEnrols(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))
	token, _ := h.logIn(h.password)

	var described api.Hub
	if status := h.get("/api/hub", token, &described); status != http.StatusOK {
		t.Fatalf("GET /api/hub = %d, want 200", status)
	}

	if described.EnrollURL != "wss://hub.example/enroll" {
		t.Errorf("enrollUrl = %q", described.EnrollURL)
	}
	if described.Version != version {
		t.Errorf("version = %q, want %q", described.Version, version)
	}
}

// A page the hub does not answer is refused before it reaches anything, token
// or no token.
func TestAPageOnAnotherOriginIsRefused(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))
	token, _ := h.logIn(h.password)

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+h.addr+"/api/nodes", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	request.Header.Set("Origin", "https://not-this-hub.example")
	request.Header.Set("Authorization", "Bearer "+token)

	response, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusForbidden {
		t.Errorf("a foreign origin got %d, want 403", response.StatusCode)
	}
}

// A node is not a browser. Its enrollment endpoint is mounted outside the CORS
// wrapper and outside the operator's gate, and it answers on its own terms:
// nothing presented, nothing doing.
func TestANodeEnrolsSomewhereNoBrowserGateStands(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+h.addr+"/enroll", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}

	response, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("GET /enroll: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("GET /enroll with no credential = %d, want 401", response.StatusCode)
	}
	if got := response.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want the enroller's own answer", got)
	}
}

// Said once, in front of everything, rather than by each handler.
func TestEveryAnswerCarriesTheHeadersThatAreTrueOfAllOfThem(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+h.addr+"/api/nodes", nil)
	if err != nil {
		t.Fatalf("build the request: %v", err)
	}
	request.Header.Set("Origin", appOrigin)

	response, err := h.client.Do(request)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "same-origin",
		"Content-Security-Policy": "frame-ancestors 'none'",
	}
	for header, value := range want {
		if got := response.Header.Get(header); got != value {
			t.Errorf("%s = %q, want %q", header, got, value)
		}
	}
}

// A hub nobody told about the app still runs — nodes do not need one — and says
// so, because the alternative is an operator staring at a login screen that
// cannot reach anything.
func TestAHubWithNoOriginsSaysNoBrowserCanReachIt(t *testing.T) {
	t.Parallel()

	database := hubdArgs(t, storetest.New(t))
	ctx, cancel := context.WithCancel(t.Context())
	stdout := newSyncBuffer()
	done := make(chan error, 1)

	go func() {
		done <- run(ctx, append([]string{
			"serve",
			"--addr", "127.0.0.1:0",
		}, database...), stdout, io.Discard)
	}()

	_, said := stdout.waitUntilListening(t)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run returned %v", err)
		}
	case <-time.After(shutdownBudget):
		t.Fatal("the hub did not stop when it was told to")
	}

	for _, warning := range []string{"no origins configured", "no public URL configured"} {
		if !strings.Contains(said, warning) {
			t.Errorf("the hub did not say %q; it said %q", warning, said)
		}
	}
}

// Reset throws the hub's database away, which is the whole of the upgrade
// story: this schema has no down path and its topics have no migration from
// the daemons that used to own them.
func TestResetDeletesTheDatabaseAndItsJournals(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")

	// The journals matter as much as the file: leaving one behind a deleted
	// database is how a "fresh" hub comes up with somebody's old rows in it.
	for _, path := range []string{db, db + "-wal", db + "-shm", db + "-journal"} {
		if err := os.WriteFile(path, []byte("rows"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"reset", "--db", db}, &stdout, io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}

	for _, path := range []string{db, db + "-wal", db + "-shm", db + "-journal"} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s survived the reset: %v", path, err)
		}
	}
	if !strings.Contains(stdout.String(), "enrol the nodes again") {
		t.Errorf("output = %q, want it to say what the operator has to do next", stdout.String())
	}
}

// The path goes after --db, not after the word. Taking it as a positional would
// delete the default database — the operator's real hub — while the one they
// named sat there untouched.
func TestResetRefusesAPathItWasNotAskedFor(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	if err := os.WriteFile(db, []byte("rows"), 0o600); err != nil {
		t.Fatalf("write %s: %v", db, err)
	}

	err := run(t.Context(), []string{"reset", db}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("reset with a stray argument succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "--db") {
		t.Errorf("error = %v, want it to say how to name the database", err)
	}

	if _, err := os.Stat(db); err != nil {
		t.Errorf("the named database was deleted anyway: %v", err)
	}
}

// An empty --db is as unnamed as a stray argument, and it is what an unset
// variable in a unit file produces. Every path is built from it, so taking it
// would delete "-wal" and "-shm" in whatever directory this ran from, say the
// hub will start empty, and leave the real database where it was.
func TestResetRefusesAnEmptyDatabasePath(t *testing.T) {
	dir := t.TempDir()
	beside := []string{filepath.Join(dir, "-wal"), filepath.Join(dir, "-shm")}
	for _, path := range beside {
		if err := os.WriteFile(path, []byte("not the hub's"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	// Run from that directory, because the paths an empty --db builds are
	// relative to wherever this is.
	t.Chdir(dir)

	err := run(t.Context(), []string{"reset", "--db", ""}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("reset with an empty --db succeeded, want a refusal")
	}
	if !strings.Contains(err.Error(), "--db") {
		t.Errorf("error = %v, want it to say how to name the database", err)
	}

	for _, path := range beside {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s was deleted anyway: %v", path, err)
		}
	}
}

// And a hub with nowhere to keep anything does not start. SQLite opens an empty
// path as a private temporary database: a hub that comes up, mints a password,
// prints it, keeps none of it, and looks like a working one until it restarts.
func TestAHubWithNoDatabaseRefusesToStart(t *testing.T) {
	err := run(t.Context(), []string{"serve", "--db", "", "--addr", "127.0.0.1:0"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--db") {
		t.Fatalf("error = %v, want a refusal that names the flag", err)
	}
}

// Reset deletes the database alone: a hub started by hand shares its directory
// with the node daemon, whose files stay.
func TestResetLeavesTheFilesBesideTheDatabase(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")
	if err := os.WriteFile(db, []byte("rows"), 0o600); err != nil {
		t.Fatalf("write %s: %v", db, err)
	}
	neighbour := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(neighbour, []byte("the node daemon's"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run(t.Context(), []string{"reset", "--db", db}, io.Discard, io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("the database survived the reset: %v", err)
	}
	if _, err := os.Stat(neighbour); err != nil {
		t.Errorf("reset deleted a file that was not the hub's: %v", err)
	}
}

// A hub keeps no payload store: started in an empty directory, it leaves its
// database there and no hubd-files folder beside it.
func TestAHubStartedInAnEmptyDirectoryMakesNoHubFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")
	h := start(t, []string{"--db", db})
	h.shutDown()

	if _, err := os.Stat(db); err != nil {
		t.Fatalf("no database at %s after the hub ran: %v", db, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "hubd-files")); !os.IsNotExist(err) {
		t.Errorf("the hub made hubd-files in %s: %v", dir, err)
	}
}

// A relative --db is refused before anything is opened: the database would land
// wherever the hub was started from, and rows written under one working
// directory would be missing under the next.
func TestAHubWithARelativeDatabasePathRefusesToStart(t *testing.T) {
	t.Chdir(t.TempDir())

	err := run(t.Context(), []string{"serve", "--db", "hub.db", "--addr", "127.0.0.1:0"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--db") {
		t.Fatalf("error = %v, want a refusal that names the flag", err)
	}
	if _, err := os.Stat("hub.db"); !os.IsNotExist(err) {
		t.Errorf("the hub made a database in the working directory anyway: %v", err)
	}
}

// A hub that was never started has nothing to delete, and says so: "nothing
// was there" and "it is gone" look the same from the outside and mean opposite
// things, so an operator who mistyped --db would otherwise restart and meet
// their old database.
func TestResettingAHubThatWasNeverStartedSaysThereWasNothing(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")

	var stdout bytes.Buffer
	if err := run(t.Context(), []string{"reset", "--db", db}, &stdout, io.Discard); err != nil {
		t.Fatalf("reset: %v", err)
	}

	if !strings.Contains(stdout.String(), "nothing at "+db) {
		t.Errorf("output = %q, want it to say the database was not there", stdout.String())
	}
}

// loadCipher yields no cipher and no error for a hub with no key configured or
// a key file that is not there yet — the not-yet-bootstrapped hub runs degraded
// rather than refusing to start — and a real cipher for a key file that exists.
func TestLoadCipher(t *testing.T) {
	if cipher, err := loadCipher(""); err != nil || cipher != nil {
		t.Fatalf("no key configured: cipher %v err %v, want nil, nil", cipher, err)
	}

	absent := filepath.Join(t.TempDir(), "not-yet")
	if cipher, err := loadCipher(absent); err != nil || cipher != nil {
		t.Fatalf("absent key file: cipher %v err %v, want nil, nil", cipher, err)
	}

	path := filepath.Join(t.TempDir(), "hub-dek")
	if err := os.WriteFile(path, make([]byte, 32), 0o600); err != nil {
		t.Fatalf("write DEK file: %v", err)
	}
	cipher, err := loadCipher(path)
	if err != nil {
		t.Fatalf("present key file: %v", err)
	}
	if cipher == nil {
		t.Fatal("present key file gave no cipher")
	}

	// A key file of the wrong size is an operator error, not a silent degrade.
	bad := filepath.Join(t.TempDir(), "bad-dek")
	if err := os.WriteFile(bad, []byte("short"), 0o600); err != nil {
		t.Fatalf("write bad DEK: %v", err)
	}
	if _, err := loadCipher(bad); err == nil {
		t.Fatal("loadCipher accepted a key file of the wrong size")
	}
}

// SBX-07.12: a hub that committed an operation and died before delivering it
// sees that backlog on the way up, before anybody makes a request.
//
// What this proves is the wiring, which is what nothing was exercising: every
// other test of the drain calls KickDrain itself. Starting the real `serve`
// over a database holding an undelivered accepted operation, and reading what
// the daemon says about it, proves `serve` read the queue and said so — the
// delivery that follows is `KickDrain`'s, covered against a node at
// `hubd/api` (`TestDeliveryWaitsForTheNodeAndCatchesUp`), and no node
// connects here.
func TestServeSeesTheBacklogTheLastRunLeftBehind(t *testing.T) {
	t.Parallel()

	db := storetest.New(t)

	// The last run's commit: a project topic whose prepare was accepted and
	// never delivered, exactly what a crash between the two leaves.
	crashed := db.Open(t)
	if _, err := crashed.CreateTopicLifecycle(t.Context(), store.Topic{
		ID: "top_stranded", NodeID: "nod_gone", Name: "stranded work",
		Repo: "acme/payments-api", Dir: "/srv/projects/payments-api", NameSource: store.NameUser,
	}, "opn_stranded", store.ExecutionProfile{}); err != nil {
		t.Fatalf("commit the operation the last run died on: %v", err)
	}
	pending, err := crashed.PendingLifecycleDeliveries(t.Context())
	if err != nil || len(pending) != 1 {
		t.Fatalf("the fixture left %d pending deliveries, err %v; want exactly one", len(pending), err)
	}
	if err := crashed.Close(); err != nil {
		t.Fatalf("close the store: %v", err)
	}

	h := start(t, hubdArgs(t, db))

	if !strings.Contains(h.said, "1 operation(s) left undelivered by the last run") {
		t.Fatalf("the hub said nothing about the backlog it started with: %q", h.said)
	}
}

// And a hub with nothing stranded says nothing about it, so the line above is
// news rather than furniture.
func TestServeSaysNothingAboutAnEmptyBacklog(t *testing.T) {
	t.Parallel()

	h := start(t, hubdArgs(t, storetest.New(t)))

	if strings.Contains(h.said, "left undelivered") {
		t.Fatalf("a hub with no backlog announced one: %q", h.said)
	}
}

// A relative --data-dir is refused before anything is opened, for the reason a
// relative --db is.
func TestAHubWithARelativeDataDirectoryRefusesToStart(t *testing.T) {
	t.Chdir(t.TempDir())
	db := filepath.Join(t.TempDir(), "hub.db")

	err := run(t.Context(), []string{"serve", "--db", db, "--data-dir", "data", "--addr", "127.0.0.1:0"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--data-dir") {
		t.Fatalf("error = %v, want a refusal that names the flag", err)
	}
	if _, err := os.Stat("data"); !os.IsNotExist(err) {
		t.Errorf("the hub made a data directory in the working directory anyway: %v", err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("the hub opened its database anyway: %v", err)
	}
}

// databaseArgument is the value of --db in args, or empty when it has none.
func databaseArgument(args []string) string {
	for i, a := range args {
		if a == "--db" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}
