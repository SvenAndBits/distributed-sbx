package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

func TestGithubOperatorCheckFeedsCore(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	var rest atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(rig.when.Add(time.Hour).Unix()))
		rest.Add(1)
		_, _ = w.Write([]byte(`{"login":"operator"}`))
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	check := func() *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/github/check", nil)
		r.SetPathValue("id", fmt.Sprint(link.ID))
		w := httptest.NewRecorder()
		rig.api.checkGithub(w, r)
		return w
	}
	if w := check(); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "operator") {
		t.Fatalf("fresh Check failed: %d %s", w.Code, w.Body.String())
	}
	if w := check(); w.Code != http.StatusBadGateway || rest.Load() != 1 {
		t.Fatalf("successful last-budget Check did not gate subsequent REST: %d %s", w.Code, w.Body.String())
	}
}

func TestGithubOperatorCheckExhaustionGatesREST(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	var rest atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rest.Add(1)
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(rig.when.Add(time.Hour).Unix()))
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	for range 2 {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/github/check", nil)
		r.SetPathValue("id", fmt.Sprint(link.ID))
		w := httptest.NewRecorder()
		rig.api.checkGithub(w, r)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("Check throttle not reported: %d %s", w.Code, w.Body.String())
		}
	}
	if rest.Load() != 1 {
		t.Fatal("Check pause failed to gate REST")
	}
}

func TestGithubOperatorStoredProjectProbeUsesExactScope(t *testing.T) {
	rig := newGithubRig(t)
	projects := make([]store.Project, 2)
	for i, name := range []string{"acme/one", "acme/two"} {
		project, err := rig.store.Project(t.Context(), testProjectID(t, rig.store, name))
		if err != nil {
			t.Fatal(err)
		}
		projects[i] = project
		if _, err := rig.store.SetProjectCredential(t.Context(), name, store.ProjectCredentialMeta{ProjectID: project.ProjectID, Valid: true}); err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	var healthy atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") == "Bearer acme/one" && !healthy.Load() {
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if r.URL.Path == "/user" {
			w.Header().Set(scopesHeader, "repo")
			_, _ = w.Write([]byte(`{"login":"operator"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":2,"full_name":"acme/one"}`))
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	rig.api.recheckProjectCredential(t.Context(), projects[0].ProjectID)
	rig.api.recheckProjectCredential(t.Context(), projects[0].ProjectID)
	if _, err := rig.api.projectRepository(t.Context(), projects[0]); err == nil || calls.Load() != 1 {
		t.Fatal("stored probe did not pause matching metadata acquisition")
	}
	rig.api.recheckProjectCredential(t.Context(), projects[1].ProjectID)
	if calls.Load() != 2 {
		t.Fatal("two zero-ID project PATs shared a pause")
	}
	healthy.Store(true)
	// Pasted validation never matches even the exact stored token to its pause.
	if capability, err := rig.api.probeProjectCredential(t.Context(), rig.api.gitHub(), "acme/one", projects[0]); err != nil || !capability.Valid || calls.Load() != 3 {
		t.Fatal("new project token validation inherited stored pause", err)
	}
	old := githubProjectScope(projects[0], "acme/one")
	if _, err := rig.store.SetProjectCredential(t.Context(), "replacement", store.ProjectCredentialMeta{ProjectID: projects[0].ProjectID, Valid: true}); err != nil {
		t.Fatal(err)
	}
	rig.api.recheckProjectCredential(t.Context(), projects[0].ProjectID)
	if calls.Load() != 4 {
		t.Fatal("replacement probe inherited old pause")
	}
	if _, present := rig.api.githubPauses[old]; present {
		t.Fatal("replacement retained obsolete private scope")
	}
	if err := rig.store.ClearProjectCredential(t.Context(), projects[0].ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rig.api.githubProjectCredential(t.Context(), projects[0].ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.githubScoped(old).login(t.Context(), "acme/one"); err == nil || calls.Load() != 4 {
		t.Fatal("removed project scope sent a request")
	}
}

func TestGithubOperatorFineGrainedProbeClassifiesThrottleWithoutRetainingNewToken(t *testing.T) {
	rig := newGithubRig(t)
	project, err := rig.store.Project(t.Context(), testProjectID(t, rig.store, "acme/api"))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"operator"}`))
			return
		}
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	for range 2 {
		capability, err := rig.api.probeProjectCredential(t.Context(), rig.api.gitHub(), "new-token", project)
		var limited *githubRateLimit
		if !errors.As(err, &limited) || capability.Valid {
			t.Fatal("fine-grained throttle became a valid powerless credential")
		}
	}
	if calls.Load() != 4 || len(rig.api.githubPauses) != 0 {
		t.Fatal("new-token probe retained pause state or skipped fresh validation")
	}
}

func TestGithubOperatorAnonymousSweepStopsPagesAndOAuthIsExempt(t *testing.T) {
	for _, returnedKeys := range []int{-1, 1, perPage} {
		t.Run(fmt.Sprint("returnedKeys=", returnedKeys), func(t *testing.T) {
			rig := newGithubRig(t)
			link := addGithubConnection(t, rig, "account")
			account := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
			public, _, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			key, err := ssh.NewPublicKey(public)
			if err != nil {
				t.Fatal(err)
			}
			keys := []sshkeys.Key{{ID: "key", PublicKey: string(ssh.MarshalAuthorizedKey(key))}}
			var anonymous, oauth, authenticated atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/login/device/code":
					oauth.Add(1)
					_, _ = w.Write([]byte(`{"device_code":"private-device","user_code":"code","verification_uri":"https://github.com/login/device","expires_in":900,"interval":5}`))
				case "/login/oauth/access_token":
					oauth.Add(1)
					_, _ = w.Write([]byte(`{"access_token":"minted-token"}`))
				case "/user":
					authenticated.Add(1)
					_, _ = w.Write([]byte(`{"login":"operator"}`))
				default:
					anonymous.Add(1)
					if r.Header.Get("Authorization") != "" || !strings.HasPrefix(r.URL.Path, "/users/first/") {
						t.Error("public sweep sent a credential or continued to another login")
					}
					w.Header().Set("X-Ratelimit-Remaining", "0")
					w.Header().Set("X-Ratelimit-Reset", fmt.Sprint(rig.when.Add(time.Hour).Unix()))
					if returnedKeys < 0 {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					page := make([]map[string]string, returnedKeys)
					for i := range page {
						page[i] = map[string]string{"key": keys[0].PublicKey}
					}
					if err := json.NewEncoder(w).Encode(page); err != nil {
						t.Error(err)
					}
				}
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			g := rig.api.gitHub()
			g.web = server.URL
			for attempt := range 2 {
				registration := rig.api.sshRegistration(t.Context(), []string{"first", "second"}, keys)
				wantAuthentication := "unknown"
				if returnedKeys == 1 && attempt == 0 {
					wantAuthentication = "registered"
				}
				if registration["key"].Authentication != wantAuthentication || registration["key"].Signing != "unknown" {
					t.Fatal("paused registration was not unknown")
				}
			}
			if anonymous.Load() != 1 || rig.api.githubPaused(account) {
				t.Fatal("anonymous sweep ignored pause or paused account")
			}
			if _, err := rig.api.githubScoped(account).login(t.Context(), "account"); err != nil {
				t.Fatal("anonymous pause blocked account", err)
			}
			// Even a shared account pause must not gate OAuth web endpoints.
			if rig.api.observeGithub(account, githubCore, http.Header{"Retry-After": {"60"}}, http.StatusTooManyRequests, nil) == nil {
				t.Fatal("shared account pause precondition failed")
			}
			if _, err := g.startDevice(t.Context(), "client"); err != nil {
				t.Fatal(err)
			}
			if token, _, err := g.deviceToken(t.Context(), "client", "private-device"); err != nil || token != "minted-token" {
				t.Fatal("OAuth exchange blocked by API pause", err)
			}
			if oauth.Load() != 2 || authenticated.Load() != 1 {
				t.Fatal("unexpected OAuth/account request counts")
			}
		})
	}
}
