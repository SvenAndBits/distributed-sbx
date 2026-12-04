package claudedesktop

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A 424 names the cause the hub sent: the node's message when hubd passed
// it through, else the hub's message whole, never a fixed guess.
func TestConnectRefusalNamesTheImageDefect(t *testing.T) {
	t.Parallel()
	const topic = "tpc_0123456789abcdef"
	for message, want := range map[string]string{
		"start the guest sshd in topic " + topic + `: node returned HTTP 424: {"error":"start guest sshd in topic ` + topic + `: sandbox image has no sshd; install openssh-server in the image"}` + "\n": "the sandbox image of topic " + topic + " cannot run the SSH server: sandbox image has no sshd; install openssh-server in the image",
		"start the guest sshd in topic " + topic + `: node returned HTTP 424: {"error":"start guest sshd in topic ` + topic + `: the image's login user agent is locked for SSH login"}`:                  "the sandbox image of topic " + topic + " cannot run the SSH server: the image's login user agent is locked for SSH login",
		"start the guest sshd in topic " + topic + ": node returned HTTP 424: not json":                                                                                                                   "the sandbox image of topic " + topic + " cannot run the SSH server: start the guest sshd in topic " + topic + ": node returned HTTP 424: not json",
		"the login user is locked": "the sandbox image of topic " + topic + " cannot run the SSH server: the login user is locked",
		"":                         "the sandbox image of topic " + topic + " cannot run the SSH server: the hub named no cause",
	} {
		got := connectRefusal(topic, &HubError{Status: http.StatusFailedDependency, Message: message})
		if got.Error() != want {
			t.Errorf("message %q:\n got  %q\n want %q", message, got, want)
		}
	}
}

// A 502 whose nested node message says the sshd cannot listen prints that
// cause in one line; any other 502 keeps the hub's whole message.
func TestConnectRefusalNamesTheHeldPort(t *testing.T) {
	t.Parallel()
	const topic = "tpc_0123456789abcdef"
	held := "start the guest sshd in topic " + topic + `: node returned HTTP 500: {"error":"start guest sshd in topic ` + topic + `: start guest sshd: exit status 1: sshd cannot listen on 127.0.0.1:29022: another process in the sandbox holds the port"}` + "\n"
	got := connectRefusal(topic, &HubError{Status: http.StatusBadGateway, Message: held})
	if want := "the SSH server of topic " + topic + " cannot start: sshd cannot listen on 127.0.0.1:29022: another process in the sandbox holds the port"; got.Error() != want {
		t.Errorf("held port:\n got  %q\n want %q", got, want)
	}
	other := "start the guest sshd in topic " + topic + `: node returned HTTP 500: {"error":"exec failed"}`
	got = connectRefusal(topic, &HubError{Status: http.StatusBadGateway, Message: other})
	if want := "connect to topic " + topic + ": the hub answered HTTP 502: " + other; got.Error() != want {
		t.Errorf("other 502:\n got  %q\n want %q", got, want)
	}
}

// testHostKey is a fresh Ed25519 public key as one authorized_keys line.
func testHostKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// A hub that accepts the stream's connection and never answers the upgrade
// fails connect after the dial bound; the stream itself has no bound.
func TestConnectBoundsTheStreamDial(t *testing.T) {
	t.Parallel()
	const topic = "tpc_stalled"
	hostKey := testHostKey(t)
	stalled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case sshdPath(topic):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.GuestSSHDAccess{User: DefaultUser, HostKeys: []string{hostKey}}) // a failed write fails the test's connect
		case sshdPath(topic) + "/stream":
			close(stalled)
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	paths := testPaths(t)
	loggedIn(t, paths, server.URL)
	if err := ensureKey(paths); err != nil {
		t.Fatal(err)
	}
	const bound = 200 * time.Millisecond
	started := time.Now()
	var out bytes.Buffer
	err := connect(t.Context(), paths, topic, DefaultUser, strings.NewReader(""), &out, bound)
	if err == nil || !strings.Contains(err.Error(), "open the SSH stream to topic "+topic) {
		t.Fatalf("connect to a stalled hub: %v", err)
	}
	select {
	case <-stalled:
	default:
		t.Fatal("precondition: the hub never received the stream request")
	}
	if elapsed := time.Since(started); elapsed > hubTimeout/2 {
		t.Fatalf("connect returned after %v, want about %v", elapsed, bound)
	}
}

// recordAccess writes only what the hub's answer may hold: each host key one
// bare public key, and a valid login user. Anything else would add lines or
// markers to known_hosts or a value to ssh_config.
func TestRecordAccessRefusesWhatIsNotOneKeyOrUser(t *testing.T) {
	t.Parallel()
	hostKey, other := testHostKey(t), testHostKey(t)
	for name, access := range map[string]protocol.GuestSSHDAccess{
		"newline in a key":    {User: DefaultUser, HostKeys: []string{hostKey + "\n" + other}},
		"two keys on a line":  {User: DefaultUser, HostKeys: []string{hostKey + " " + other}},
		"cert-authority":      {User: DefaultUser, HostKeys: []string{"@cert-authority " + hostKey}},
		"revoked marker":      {User: DefaultUser, HostKeys: []string{"@revoked " + hostKey}},
		"no key":              {User: DefaultUser},
		"user with a space":   {User: "agent x", HostKeys: []string{hostKey}},
		"user with a newline": {User: "agent\nProxyCommand x", HostKeys: []string{hostKey}},
		"empty user":          {User: "", HostKeys: []string{hostKey}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			paths := testPaths(t)
			loggedIn(t, paths, "https://hub.example.com")
			if err := recordAccess(paths, "dsbx-abcd0123-tpc_one", "tpc_one", access); err == nil {
				t.Fatalf("recordAccess accepted %q", access)
			}
			for _, written := range []string{paths.KnownHosts(), paths.Users()} {
				if _, err := os.Stat(written); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("%s written for a refused answer: %v", written, err)
				}
			}
		})
	}
	paths := testPaths(t)
	loggedIn(t, paths, "https://hub.example.com")
	if err := recordAccess(paths, "dsbx-abcd0123-tpc_one", "tpc_one", protocol.GuestSSHDAccess{User: "dev", HostKeys: []string{hostKey}}); err != nil {
		t.Fatalf("precondition: a valid answer was refused: %v", err)
	}
	if got, want := readFile(t, paths.KnownHosts()), "dsbx-abcd0123-tpc_one "+hostKey+"\n"; got != want {
		t.Fatalf("known_hosts = %q, want %q", got, want)
	}
}

// A hub that answers 3xx is not followed: the bearer reaches only the hub
// the operator named, on hub requests and on the stream's dial.
func TestHubRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	const topic = "tpc_redirected"
	hostKey := testHostKey(t)
	reached := make(chan string, 8)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- r.URL.Path + " " + r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(target.Close)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == sshdPath(topic) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(protocol.GuestSSHDAccess{User: DefaultUser, HostKeys: []string{hostKey}}) // a failed write fails the test's connect
			return
		}
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(hub.Close)
	paths := testPaths(t)
	creds := loggedIn(t, paths, hub.URL)
	if err := ensureKey(paths); err != nil {
		t.Fatal(err)
	}

	_, err := newHubClient(creds.Hub, creds.Token).topics(t.Context())
	var refused *HubError
	if !errors.As(err, &refused) || refused.Status != http.StatusTemporaryRedirect {
		t.Fatalf("overview through a redirect: %v, want the hub's 307", err)
	}
	var out bytes.Buffer
	if err := Connect(t.Context(), paths, topic, DefaultUser, strings.NewReader(""), &out); err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("connect through a redirected stream: %v, want the hub's 307", err)
	}
	select {
	case request := <-reached:
		t.Fatalf("the redirect target received %q", request)
	default:
	}
}
