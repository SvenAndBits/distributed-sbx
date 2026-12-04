package doctor_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/doctor"
	"github.com/SvenAndBits/distributed-sbx/v2/setup"
)

// The comparison between what a hub last heard and what this machine shows.
//
// A real HTTP server on loopback, answering the routes the hub answers, because
// what is under test is a client: the login it performs, the token it presents
// afterwards, the logout it owes, and the document it reads. What is deliberately *not* here is a whole hubd — this
// package's business is the comparison, and standing up a database and an
// enrolled fleet to test a version mismatch would be testing hubd.
//
// The shape those routes answer with is pinned in `hub_internal_test.go`, which
// reflects over the doctor's own type and hubd's together — in package, because
// checking only hubd's side would pass a typo in the doctor's own tags.

// hubServer is a stand-in hub: it accepts one password and lists one fleet.
func hubServer(t *testing.T, password string, fleet []map[string]any) (string, <-chan struct{}) {
	t.Helper()

	const token = "tok_test_session"

	// Every logout the client performs, so a test can assert it happened.
	loggedOut := make(chan struct{}, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hub/hello", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{"hub": "test"})
	})

	mux.HandleFunc("POST /api/auth/password", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			w.WriteHeader(http.StatusBadRequest)

			return
		}
		if asked.Password != password {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		writeJSON(t, w, map[string]any{"token": token})
	})

	mux.HandleFunc("POST /api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		select {
		case loggedOut <- struct{}{}:
		default:
		}
		writeJSON(t, w, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/nodes", func(w http.ResponseWriter, r *http.Request) {
		// The fleet is behind the session — so a client that failed to present
		// the token gets a 401 here rather than a listing, which is the failure
		// this route is worth having in the fake for.
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}
		writeJSON(t, w, fleet)
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	return server.URL, loggedOut
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Errorf("write the answer: %v", err)
	}
}

// enrolledNode is a node installed here, claimed, at the version given.
func enrolledNode(t *testing.T, f *fixture, version, nodeID string) {
	t.Helper()

	f.installs(setup.Node, version)
	f.installs(setup.Hub, version)
	for _, scope := range []setup.Scope{setup.System, setup.User} {
		f.unit(setup.Node, scope)
		f.turnedOn(setup.Node, scope, scope == setup.User)
		f.turnedOn(setup.Hub, scope, false)
	}
	f.env(setup.Node, setup.User, map[string]string{"DISTRIBUTED_PROJECT_DIR": f.home})

	f.write(filepath.Join(f.home, ".distributed", "credentials.json"),
		`{"version":1,"hub":"wss://hub.example/enroll","nodeId":"`+nodeID+`","credential":"ndc_x"}`)
}

// checkAgainst runs the doctor with the hub tier switched on.
func checkAgainst(t *testing.T, f *fixture, hubURL, password string) doctor.Report {
	t.Helper()

	report, err := doctor.CheckWithHub(t.Context(), f.machine(), doctor.Hub{URL: hubURL, Password: password})
	if err != nil {
		t.Fatalf("check: %v", err)
	}

	return report
}

// The finding that exists nowhere else: the package on disk was upgraded and
// the daemon is still running the binary it started from, so every file on this
// machine agrees with itself and only the hub knows.
func TestTheDaemonToldTheHubAnOlderVersionThanIsInstalled(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, _ := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_abc", "version": "7.1.0", "connected": true, "lastSeenAt": time.Now().Format(time.RFC3339)},
	})

	got := result(t, checkAgainst(t, f, url, "hunter2"), "hub.node.version")
	wantStatus(t, got, doctor.Fail)

	for _, version := range []string{"7.2.0", "7.1.0"} {
		if !strings.Contains(got.Observed, version) {
			t.Errorf("the finding does not name %s: %s", version, got.Observed)
		}
	}
	if got.Repair == nil || !got.Repair.EndsTerminals {
		t.Error("restarting the daemon does not say it ends terminals")
	}
}

func TestTheHubAndTheMachineAgreeOnTheVersion(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, _ := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_abc", "version": "7.2.0", "connected": true, "lastSeenAt": time.Now().Format(time.RFC3339)},
	})

	report := checkAgainst(t, f, url, "hunter2")
	wantStatus(t, result(t, report, "hub.node.version"), doctor.Pass)
	wantStatus(t, result(t, report, "hub.sees-node"), doctor.Pass)
}

// A node the hub has forgotten is running perfectly and reaching nobody: its
// credential is refused on every reconnection, forever.
func TestTheHubHasForgottenThisNode(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, _ := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_somebody_else", "version": "7.2.0", "connected": true},
	})

	got := result(t, checkAgainst(t, f, url, "hunter2"), "hub.sees-node")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "nod_abc") {
		t.Errorf("the finding does not name this machine's node: %s", got.Observed)
	}
}

// Every finding built from the hub's record has to say when the hub last heard
// from the node. A hub keeps what an unreachable node last said, so a record
// can be months old and look exactly like a fresh one.
func TestFindingsFromTheHubsMemorySayWhenItWasHeard(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	longAgo := time.Now().Add(-90 * 24 * time.Hour).Format(time.RFC3339)
	url, _ := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_abc", "version": "7.1.0", "connected": false, "lastSeenAt": longAgo},
	})

	report := checkAgainst(t, f, url, "hunter2")

	for _, check := range []string{"hub.sees-node", "hub.connected", "hub.node.version"} {
		got := result(t, report, check)
		if !strings.Contains(strings.Join(got.Evidence, " "), "last heard") {
			t.Errorf("%s does not say when the hub last heard from the node: %v", check, got.Evidence)
		}
	}
}

// The same rule on the branches that pass. A finding that reads "the hub has
// this machine as X and is connected to it now" is half memory, and a reader
// cannot tell which half unless it says.
func TestThePassingFindingsAlsoSayWhenItWasHeard(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, _ := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_abc", "version": "7.2.0", "connected": true, "lastSeenAt": time.Now().Format(time.RFC3339)},
	})

	report := checkAgainst(t, f, url, "hunter2")
	for _, check := range []string{"hub.sees-node", "hub.connected", "hub.node.version"} {
		got := result(t, report, check)
		wantStatus(t, got, doctor.Pass)
		if !strings.Contains(strings.Join(got.Evidence, " "), "last heard") {
			t.Errorf("%s passes without saying when the hub last heard: %v", check, got.Evidence)
		}
	}
}

// A wrong password is a different sentence from a hub that is not there, and
// neither may read as a healthy comparison.
func TestAHubThatRefusesThePassword(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, _ := hubServer(t, "hunter2", nil)

	got := result(t, checkAgainst(t, f, url, "not the password"), "hub.reachable")
	wantStatus(t, got, doctor.Fail)

	// The distinguishing half, not the word "password" — which the message
	// carries whatever went wrong, so an assertion on it passes for a hub that
	// is not there and for an implementation that never told the two apart.
	if !strings.Contains(got.Observed, "refused the password") {
		t.Errorf("a refused password does not say so: %s", got.Observed)
	}
}

// And a hub that is not there says that instead. The login does an
// unauthenticated hello first precisely so these are two sentences; without
// this test, one message covering both would pass.
func TestAHubThatIsNotThere(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	// A port nothing is listening on: the server is created and closed, so the
	// address is real and refuses rather than being routed somewhere else.
	dead := httptest.NewServer(http.NewServeMux())
	address := dead.URL
	dead.Close()

	got := result(t, checkAgainst(t, f, address, "hunter2"), "hub.reachable")
	wantStatus(t, got, doctor.Fail)
	if !strings.Contains(got.Observed, "did not answer") {
		t.Errorf("a hub that is not there reads as something else: %s", got.Observed)
	}
}

// An operator session lives for a month and opens the whole fleet. A diagnostic
// meant to be run repeatedly must not leave one behind on every run.
func TestTheDoctorLogsOutAgain(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	url, loggedOut := hubServer(t, "hunter2", []map[string]any{
		{"id": "nod_abc", "version": "7.2.0", "connected": true, "lastSeenAt": time.Now().Format(time.RFC3339)},
	})

	checkAgainst(t, f, url, "hunter2")

	select {
	case <-loggedOut:
	default:
		t.Error("the doctor left its operator session open")
	}
}

// Without a password the local diagnosis is complete and the comparison simply
// did not run — it must not be reported as having passed.
func TestWithoutAHubTheComparisonDoesNotRun(t *testing.T) {
	f := newFixture(t)
	enrolledNode(t, f, "7.2.0", "nod_abc")

	report := f.check()
	for _, check := range []string{"hub.reachable", "hub.sees-node", "hub.connected", "hub.node.version"} {
		if _, ok := report.Find(check); ok {
			t.Errorf("%s was reported without a hub to ask", check)
		}
	}

	// And the local half is still there.
	if _, ok := report.Find("node.service.scope"); !ok {
		t.Error("the local diagnosis did not run either")
	}
}
