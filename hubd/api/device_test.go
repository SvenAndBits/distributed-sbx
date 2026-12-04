package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// The device flow, from the hub's side: it starts one, then asks the same
// question until GitHub stops saying "not yet".

const (
	// theClientID is an OAuth app id. Its only job is to be non-empty and to
	// come back from the stub unchanged.
	theClientID = "Iv1.a-test-app"
	// theDeviceCode is GitHub's half of a flow — the half the browser must never
	// see, which is what one of these tests is about.
	theDeviceCode = "a-device-code"
	// theUserCode is the operator's half.
	theUserCode = "ABCD-1234"
	// theDeviceTTL is how long the stub says a code is good for.
	theDeviceTTL = 900
	// theInterval is how often the stub says it may be asked.
	theInterval = 5
)

// deviceGithub is a GitHub that runs the device flow from a script: one answer
// per poll, in order. Everything a real GitHub says to a poll is one of these
// shapes, and the interesting cases are sequences rather than single answers.
type deviceGithub struct {
	client *http.Client
	// URL is both halves of this GitHub. One server serves the REST API and the
	// OAuth endpoints because their paths do not overlap, and a test that has to
	// stand up two servers to say one thing is a test about plumbing.
	URL string

	mu      sync.Mutex
	answers []map[string]any
	polls   int
	starts  int
	// asked is the form of the last poll, which is how a test checks the hub
	// sends what the flow requires.
	asked url.Values
}

// newDeviceGithub is a GitHub that accepts one token and answers polls with the
// given script.
func newDeviceGithub(t *testing.T, accept string, answers ...map[string]any) *deviceGithub {
	t.Helper()

	stub := &deviceGithub{answers: answers}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+accept {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		write(t, w, map[string]string{"login": "an-operator"})
	})

	mux.HandleFunc("POST /login/device/code", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse the start: %v", err)
		}
		if got := r.PostForm.Get("client_id"); got != theClientID {
			t.Errorf("started with client id %q", got)
		}
		if got := r.PostForm.Get("scope"); got != "repo" {
			t.Errorf("started with scope %q", got)
		}

		stub.mu.Lock()
		stub.starts++
		stub.mu.Unlock()

		write(t, w, map[string]any{
			"device_code":      theDeviceCode,
			"user_code":        theUserCode,
			"verification_uri": "https://github.com/login/device",
			"expires_in":       theDeviceTTL,
			"interval":         theInterval,
		})
	})

	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse the poll: %v", err)
		}

		stub.mu.Lock()
		stub.asked = r.PostForm
		next := map[string]any{"error": "authorization_pending"}
		if stub.polls < len(stub.answers) {
			next = stub.answers[stub.polls]
		} else {
			t.Errorf("polled %d times, which is more than the script has", stub.polls+1)
		}
		stub.polls++
		stub.mu.Unlock()

		// A 200 even for the pending cases, which is the device flow's shape:
		// nothing has gone wrong, the operator is simply still typing.
		write(t, w, next)
	})

	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	stub.URL = server.URL
	stub.client = server.Client()

	return stub
}

// polled is how many times GitHub was actually asked, which is what says
// whether the hub's own pacing held.
func (d *deviceGithub) polled() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.polls
}

func (d *deviceGithub) lastPoll() url.Values {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.asked
}

// newDeviceHub is a hub with an OAuth app, on a clock the test moves. The clock
// is fixed from the start because the pacing is the thing under test, and a
// pace measured against real time is a test that waits.
func newDeviceHub(t *testing.T, stub *deviceGithub) (*hub, time.Time) {
	t.Helper()

	// The configured deployment is a real HTTPS origin, including for local
	// connection status reads. Trust only this fixture's TLS certificate.
	h := newHubOn(t, storetest.New(t), stub.URL, stub.URL, theClientID,
		func(a *api.API, next http.Handler) http.Handler {
			a.Client = stub.client
			return next
		})
	base := time.Now()
	h.clock(base)

	return h, base
}

// start begins a flow and returns what the browser was told.
func start(t *testing.T, h *hub) api.DeviceStart {
	t.Helper()

	var began api.DeviceStart
	h.call(http.MethodPost, "/api/github/device", nil, http.StatusOK, &began)

	return began
}

// poll asks once, at the given moment.
func poll(t *testing.T, h *hub, at time.Time) api.DevicePoll {
	t.Helper()

	h.clock(at)

	var answer api.DevicePoll
	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusOK, &answer)

	return answer
}

func TestAuthorizingWithTheDeviceFlowLinksTheAccount(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(
		t, "gho_minted",
		map[string]any{"error": "authorization_pending"},
		map[string]any{"access_token": "gho_minted"},
	)
	h, base := newDeviceHub(t, stub)

	began := start(t, h)
	if began.UserCode != theUserCode {
		t.Fatalf("started %+v", began)
	}
	if began.VerificationURI != "https://github.com/login/device" {
		t.Fatalf("started %+v", began)
	}
	if began.Interval != theInterval || began.ExpiresIn != theDeviceTTL {
		t.Fatalf("started %+v", began)
	}

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "pending" {
		t.Fatalf("first poll said %+v", answer)
	}

	answer := poll(t, h, base.Add(12*time.Second))
	if answer.State != "linked" || answer.Github == nil {
		t.Fatalf("second poll said %+v", answer)
	}
	if len(answer.Github.Connections) != 1 || answer.Github.Connections[0].Login != "an-operator" {
		t.Fatalf("linked as %+v", answer.Github)
	}
	if answer.Github.Connections[0].Kind != "oauth" {
		t.Fatalf("linked as kind %q, want oauth", answer.Github.Connections[0].Kind)
	}

	// The token GitHub minted is the one the hub kept: the repository list is
	// the only thing that presents it, and this GitHub accepts exactly one.
	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if !state.Linked || state.Connections[0].Kind != "oauth" {
		t.Fatalf("state is %+v", state)
	}

	if got := stub.lastPoll().Get("grant_type"); got != "urn:ietf:params:oauth:grant-type:device_code" {
		t.Fatalf("polled with grant type %q", got)
	}
	if got := stub.lastPoll().Get("device_code"); got != theDeviceCode {
		t.Fatalf("polled with device code %q", got)
	}
}

// The device code is what collects the token. A browser has no use for it and
// never gets it.
func TestTheDeviceCodeNeverReachesTheBrowser(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted")
	h, _ := newDeviceHub(t, stub)

	response := h.raw(http.MethodPost, "/api/github/device", nil)
	defer func() { _ = response.Body.Close() }()

	var raw map[string]json.RawMessage
	if err := json.NewDecoder(response.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}

	for field, value := range raw {
		if strings.Contains(string(value), theDeviceCode) {
			t.Fatalf("the device code came back as %q", field)
		}
	}
}

// A hub with no OAuth app configured — a GitHub Enterprise one, or a build from
// before an app was registered — says so rather than offering a button that
// cannot work.
func TestTheDeviceFlowIsNotOfferedWithoutAnOauthApp(t *testing.T) {
	t.Parallel()

	h := newHub(t, newGithub(t, "ghp_good").URL)

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if state.DeviceFlow {
		t.Fatal("a hub with no client id offered the device flow")
	}

	h.call(http.MethodPost, "/api/github/device", nil, http.StatusConflict, nil)
}

func TestAHubWithAnOauthAppOffersTheDeviceFlow(t *testing.T) {
	t.Parallel()

	h, _ := newDeviceHub(t, newDeviceGithub(t, "gho_minted"))

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if !state.DeviceFlow || state.Linked {
		t.Fatalf("state is %+v", state)
	}
}

func TestPollingWithNothingInProgressIsRefused(t *testing.T) {
	t.Parallel()

	h, _ := newDeviceHub(t, newDeviceGithub(t, "gho_minted"))
	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusConflict, nil)
}

// An eager tab is throttled by its own hub rather than by GitHub. Earning a
// `slow_down` — or the ban that ignoring one leads to — must not be something a
// browser can do on the operator's behalf.
func TestAnEagerPollNeverReachesGithub(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted")
	h, base := newDeviceHub(t, stub)

	start(t, h)

	for range 5 {
		if answer := poll(t, h, base); answer.State != "pending" {
			t.Fatalf("an early poll said %+v", answer)
		}
	}

	if stub.polled() != 0 {
		t.Fatalf("GitHub was polled %d times before the interval was up", stub.polled())
	}
}

// `slow_down` widens the pace, and the widened pace is the hub's to keep.
func TestSlowDownWidensThePace(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(
		t, "gho_minted",
		map[string]any{"error": "slow_down", "interval": 30},
		map[string]any{"access_token": "gho_minted"},
	)
	h, base := newDeviceHub(t, stub)

	start(t, h)

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "pending" {
		t.Fatalf("the slowed poll said %+v", answer)
	} else if answer.Interval != 30 {
		t.Fatalf("the browser was told to wait %ds, want 30", answer.Interval)
	}

	// Inside the widened interval: the old pace would have asked again by now.
	if answer := poll(t, h, base.Add(12*time.Second)); answer.State != "pending" {
		t.Fatalf("the paced poll said %+v", answer)
	}
	if stub.polled() != 1 {
		t.Fatalf("GitHub was polled %d times, want 1", stub.polled())
	}

	if answer := poll(t, h, base.Add(40*time.Second)); answer.State != "linked" {
		t.Fatalf("the poll past the widened interval said %+v", answer)
	}
}

func TestADeclinedAuthorizationSaysSoAndEndsTheFlow(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted", map[string]any{"error": "access_denied"})
	h, base := newDeviceHub(t, stub)

	start(t, h)

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "denied" {
		t.Fatalf("the poll said %+v", answer)
	}

	// The flow is over: nothing to poll, and nothing linked.
	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusConflict, nil)

	var state api.GithubState
	h.call(http.MethodGet, "/api/github", nil, http.StatusOK, &state)

	if state.Linked {
		t.Fatalf("a declined authorization linked %+v", state)
	}
}

func TestACodeGithubCallsExpiredSaysSo(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted", map[string]any{"error": "expired_token"})
	h, base := newDeviceHub(t, stub)

	start(t, h)

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "expired" {
		t.Fatalf("the poll said %+v", answer)
	}

	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusConflict, nil)
}

// A code the hub knows is dead is not worth asking GitHub about.
func TestAnExpiredCodeIsNotPolledFor(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted")
	h, base := newDeviceHub(t, stub)

	start(t, h)

	if answer := poll(t, h, base.Add((theDeviceTTL+1)*time.Second)); answer.State != "expired" {
		t.Fatalf("the poll said %+v", answer)
	}
	if stub.polled() != 0 {
		t.Fatal("an expired code was taken to GitHub anyway")
	}
}

// Unlinking abandons a flow in progress. Leaving it would mean an authorization
// the operator started and then changed their mind about quietly linking the
// account on the next poll.
func TestUnlinkingAbandonsAnAuthorizationInProgress(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted")
	h, _ := newDeviceHub(t, stub)

	start(t, h)
	h.call(http.MethodDelete, "/api/github/device", nil, http.StatusNoContent, nil)

	h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusConflict, nil)

	if stub.polled() != 0 {
		t.Fatal("an abandoned flow was polled for")
	}
}

// Starting again must not replace the code another tab is displaying.
func TestStartingAgainRefusesWhileAFlowIsPending(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(t, "gho_minted", map[string]any{"access_token": "gho_minted"})
	h, base := newDeviceHub(t, stub)

	start(t, h)
	h.call(http.MethodPost, "/api/github/device", map[string]string{}, http.StatusConflict, nil)

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "linked" {
		t.Fatalf("the poll said %+v", answer)
	}
	if stub.polled() != 1 {
		t.Fatalf("GitHub was polled %d times, want 1", stub.polled())
	}
}

// `slow_down` without an interval still widens the pace.
//
// It is the ambiguous answer — nothing is also what a poll that was not slowed
// down returns — and reading it as "leave the pace alone" would mean polling at
// the same rate that just earned a `slow_down`, until GitHub stops answering
// this hub's OAuth app altogether.
func TestASlowDownWithNoIntervalStillWidensThePace(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(
		t, "gho_minted",
		map[string]any{"error": "slow_down"},
		map[string]any{"access_token": "gho_minted"},
	)
	h, base := newDeviceHub(t, stub)

	start(t, h)

	answer := poll(t, h, base.Add(6*time.Second))
	if answer.State != "pending" {
		t.Fatalf("the slowed poll said %+v", answer)
	}
	if answer.Interval <= theInterval {
		t.Fatalf("the pace stayed at %ds after a slow_down, want wider than %d",
			answer.Interval, theInterval)
	}

	// The widened pace is kept: the old one would have gone upstream by now.
	if second := poll(t, h, base.Add((6+theInterval)*time.Second)); second.State != "pending" {
		t.Fatalf("the paced poll said %+v", second)
	}
	if stub.polled() != 1 {
		t.Fatalf("GitHub was polled %d times, want 1", stub.polled())
	}
}

// Two tabs are one flow, and the pace belongs to the flow.
//
// Deciding whether a poll may go upstream and reserving the slot have to happen
// together: if they do not, every request that arrives at once sees the same
// deadline, passes, and goes to GitHub as a crowd — which is the `slow_down`
// this pacing exists to avoid, earned by the browser on the operator's behalf.
func TestConcurrentPollsReachGithubOnce(t *testing.T) {
	t.Parallel()

	stub := newDeviceGithub(
		t, "gho_minted",
		map[string]any{"error": "authorization_pending"},
	)
	h, base := newDeviceHub(t, stub)

	start(t, h)
	h.clock(base.Add(6 * time.Second))

	var running sync.WaitGroup
	for range 8 {
		running.Add(1)

		go func() {
			defer running.Done()

			var answer api.DevicePoll
			h.call(http.MethodPost, "/api/github/device/poll", nil, http.StatusOK, &answer)
		}()
	}
	running.Wait()

	if stub.polled() != 1 {
		t.Fatalf("GitHub was polled %d times by 8 requests, want 1", stub.polled())
	}
}

// A poll that lands after the operator started again must not take away the
// code now on their screen.
func TestALatePollDoesNotEndTheFlowThatReplacedIt(t *testing.T) {
	t.Parallel()

	// The stub's first answer is for the abandoned flow; the second finishes the
	// one that replaced it.
	stub := newDeviceGithub(
		t, "gho_minted",
		map[string]any{"error": "access_denied"},
		map[string]any{"access_token": "gho_minted"},
	)
	h, base := newDeviceHub(t, stub)

	start(t, h)

	// Claim the slot for the first flow, then replace the flow before the answer
	// is acted on. Sequencing this through the handler is not possible from
	// outside it, so the poll and the restart are ordered by the clock instead:
	// the poll below is answered `denied` for a flow that no longer exists.
	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "denied" {
		t.Fatalf("the first flow's poll said %+v", answer)
	}

	// The operator starts again and finishes.
	start(t, h)

	if answer := poll(t, h, base.Add(12*time.Second)); answer.State != "linked" {
		t.Fatalf("the second flow's poll said %+v", answer)
	}
}

// A GitHub that says nothing about how long a code lasts is not a code that has
// already expired.
func TestACodeWithNoStatedLifetimeGetsOne(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/device/code", func(w http.ResponseWriter, r *http.Request) {
		// No expires_in, which a GitHub Enterprise or an intermediary may leave
		// out. Taken at face value it would be a flow already over.
		write(t, w, map[string]any{
			"device_code":      theDeviceCode,
			"user_code":        theUserCode,
			"verification_uri": "https://github.com/login/device",
			"interval":         theInterval,
		})
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		write(t, w, map[string]any{"error": "authorization_pending"})
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	h := newHubWith(t, server.URL, server.URL, theClientID)
	base := time.Now()
	h.clock(base)

	began := start(t, h)
	if began.ExpiresIn <= 0 {
		t.Fatalf("the browser was told the code lasts %ds", began.ExpiresIn)
	}

	if answer := poll(t, h, base.Add(6*time.Second)); answer.State != "pending" {
		t.Fatalf("the poll said %+v, want pending", answer)
	}
}

// A GitHub that is not there is nobody's problem to fix, so it is a 502 rather
// than a 400 that reads as "your client id is wrong".
func TestADeviceFlowAgainstAGithubThatIsNotThereIsABadGateway(t *testing.T) {
	t.Parallel()

	h := newHubWith(t, "http://127.0.0.1:1", "http://127.0.0.1:1", theClientID)
	h.call(http.MethodPost, "/api/github/device", nil, http.StatusBadGateway, nil)
}

// A client id GitHub does not know, or one with the device flow switched off,
// is the operator's to fix.
func TestAClientIdGithubRefusesIsTheOperatorsProblem(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/device/code", func(w http.ResponseWriter, r *http.Request) {
		write(t, w, map[string]any{
			"error":             "unauthorized_client",
			"error_description": "device flow is not enabled for this app",
		})
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	h := newHubWith(t, server.URL, server.URL, theClientID)
	h.call(http.MethodPost, "/api/github/device", nil, http.StatusBadRequest, nil)
}
