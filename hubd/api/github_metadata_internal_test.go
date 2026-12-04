package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestGithubMetadataDoesNotCacheFailuresOrUnacceptedMoves(t *testing.T) {
	for _, mode := range []string{"denied", "invalid endpoints", "missing endpoints", "renamed"} {
		t.Run(mode, func(t *testing.T) {
			rig := newGithubRig(t)
			rig.linked(t)
			id := int64(7)
			project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
			if err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Path != "/repositories/7" {
					t.Errorf("unexpected upstream request: %s", r.URL.Path)
				}
				if mode == "denied" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				namespace, clone, ssh := "acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git"
				switch mode {
				case "invalid endpoints":
					clone = "https://other.example/acme/api.git"
				case "missing endpoints":
					clone, ssh = "", ""
				case "renamed":
					namespace, clone, ssh = "acme/renamed", GithubWeb+"/acme/renamed.git", "git@github.com:acme/renamed.git"
				}
				writeGithubDiscoveryMetadata(t, w, 7, namespace, GithubWeb+"/"+namespace, clone, ssh)
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			for range 2 {
				if result, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err == nil || result.source != nil {
					t.Fatalf("invalid metadata became source authority: %+v, %v", result.source, err)
				}
			}
			if got := requests.Load(); got != 2 {
				t.Fatalf("failed validation was cached: %d requests, want 2", got)
			}
		})
	}
}

func TestGithubMetadataCredentialReplacementAndRemoval(t *testing.T) {
	rig := newGithubRig(t)
	link, err := rig.store.SaveGithub(t.Context(), 0, store.GithubPAT, "first", "operator", "")
	if err != nil {
		t.Fatal(err)
	}
	id := int64(7)
	project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.SaveGithub(t.Context(), link.ID, store.GithubPAT, "replacement", "operator", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("replacement reused old authority: %d requests, want 2", got)
	}
	if err := rig.store.DeleteGithub(t.Context(), link.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); !errors.Is(err, errRepositoryCredentialsMissing) {
		t.Fatalf("removed credential reused cached authority: %v", err)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("removed credential made an upstream request: %d", got)
	}
	if len(rig.api.githubMetadataEntries) != 0 {
		t.Fatal("removed account retained cached entries")
	}
}

// Done records the point at which a reader has joined the shared flight and is
// selecting its cancellation channel. This avoids scheduling sleeps in tests.
type metadataWaitingContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *metadataWaitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestGithubMetadataCoalescesAndIsolatesWaiterCancellation(t *testing.T) {
	for _, bound := range []bool{false, true} {
		for _, cancelFirst := range []bool{false, true} {
			t.Run(map[bool]string{false: "unbound/", true: "bound/"}[bound]+map[bool]string{false: "shared success", true: "cancelled waiter"}[cancelFirst], func(t *testing.T) {
				rig := newGithubRig(t)
				link := addGithubConnection(t, rig, "account")
				id := int64(7)
				project := store.Project{Descriptor: projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id}}
				if bound {
					var err error
					project, err = rig.store.ResolveProject(t.Context(), project.Descriptor)
					if err != nil {
						t.Fatal(err)
					}
				}
				var requests atomic.Int32
				entered := make(chan struct{}, 4)
				var gate atomic.Pointer[chan struct{}]
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					release := *gate.Load()
					entered <- struct{}{}
					<-release
					writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
				}))
				t.Cleanup(server.Close)
				rig.api.GithubAPI = server.URL
				scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
				for acquisition := range 2 {
					release := make(chan struct{})
					gate.Store(&release)
					var releaseOnce sync.Once
					t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
					ctx, cancel := context.WithCancel(t.Context())
					first := &metadataWaitingContext{Context: ctx, waiting: make(chan struct{})}
					second := &metadataWaitingContext{Context: t.Context(), waiting: make(chan struct{})}
					results := make(chan error, 2)
					read := func(ctx context.Context) {
						repo, found, err := rig.api.githubRepositoryMetadata(ctx, scope, "account", project)
						if err == nil && (!found || repo.ID != 7) {
							err = errors.New("shared acquisition lost repository")
						}
						results <- err
					}
					go read(first)
					<-entered
					<-first.waiting
					go read(second)
					<-second.waiting
					if cancelFirst {
						cancel()
						if err := <-results; !errors.Is(err, context.Canceled) {
							t.Fatalf("cancelled reader: %v", err)
						}
					}
					releaseOnce.Do(func() { close(release) })
					if err := <-results; err != nil {
						t.Fatal(err)
					}
					if !cancelFirst {
						if err := <-results; err != nil {
							t.Fatal(err)
						}
					}
					cancel()
					if got := requests.Load(); got != int32(acquisition+1) {
						t.Fatalf("shared acquisition %d sent %d requests", acquisition, got)
					}
					rig.when = rig.when.Add(githubMetadataFreshness)
				}
			})
		}
	}
}

func TestGithubMetadataProjectPATIsolationAndPruning(t *testing.T) {
	rig := newGithubRig(t)
	projects := make([]store.Project, 2)
	for i, namespace := range []string{"acme/one", "acme/two"} {
		id := int64(i + 1)
		project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: namespace, UpstreamID: &id})
		if err != nil {
			t.Fatal(err)
		}
		projects[i] = project
		if _, err := rig.store.SetProjectCredential(t.Context(), "pat-"+namespace, store.ProjectCredentialMeta{ProjectID: project.ProjectID, Read: true, Valid: true}); err != nil {
			t.Fatal(err)
		}
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		index := 0
		if r.URL.Path == "/repositories/2" {
			index = 1
		} else if r.URL.Path != "/repositories/1" {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		project := projects[index]
		expected := "Bearer pat-" + project.Namespace
		if index == 0 && requests.Load() > 2 {
			expected = "Bearer replacement"
		}
		if r.Header.Get("Authorization") != expected {
			t.Error("project credential crossed a cache scope")
		}
		writeGithubDiscoveryMetadata(t, w, *project.UpstreamID, project.Namespace, GithubWeb+"/"+project.Namespace, GithubWeb+"/"+project.Namespace+".git", "git@github.com:"+project.Namespace+".git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	for range 2 {
		for _, project := range projects {
			if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	if requests.Load() != 2 || len(rig.api.githubMetadataEntries) != 2 {
		t.Fatalf("project PATs did not retain isolated successes: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
	if _, err := rig.store.SetProjectCredential(t.Context(), "replacement", store.ProjectCredentialMeta{ProjectID: projects[0].ProjectID, Read: true, Valid: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), projects[0].ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 || len(rig.api.githubMetadataEntries) != 2 {
		t.Fatalf("replacement retained obsolete PAT scope: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
	if err := rig.store.ClearProjectCredential(t.Context(), projects[0].ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), projects[0].ProjectID, nil, true); !errors.Is(err, errRepositoryCredentialsMissing) {
		t.Fatalf("removed PAT reused authority: %v", err)
	}
	if requests.Load() != 3 || len(rig.api.githubMetadataEntries) != 1 {
		t.Fatalf("removed PAT not pruned locally: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
}

func TestGithubMetadataMoveAndDeploymentFences(t *testing.T) {
	rig := newGithubRig(t)
	addGithubConnection(t, rig, "account")
	id := int64(7)
	project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var renamed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		namespace := "acme/api"
		if renamed.Load() {
			namespace = "acme/renamed"
		}
		writeGithubDiscoveryMetadata(t, w, 7, namespace, GithubWeb+"/"+namespace, GithubWeb+"/"+namespace+".git", "git@github.com:"+namespace+".git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	renamed.Store(true)
	// Move validation remains fresh despite ordinary read reuse.
	repo, err := rig.api.projectRepository(t.Context(), project)
	if err != nil || repo.Namespace != "acme/renamed" || requests.Load() != 2 {
		t.Fatalf("Move validation accepted cached identity: %+v %v requests=%d", repo, err, requests.Load())
	}
	if err := rig.store.RecordProjectMove(t.Context(), project.ProjectID, "acme/renamed", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.MoveProject(t.Context(), project.ProjectID, nil, repo.Source); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 3 || len(rig.api.githubMetadataEntries) != 1 {
		t.Fatalf("accepted Move reused old binding: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
	rig.api.GithubWeb = "https://other.example/root"
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); !errors.Is(err, errRepositoryCredentialsMissing) {
		t.Fatalf("changed deployment reused authority: %v", err)
	}
	if requests.Load() != 3 || len(rig.api.githubMetadataEntries) != 0 {
		t.Fatalf("changed deployment retained authority: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
}

func TestGithubMetadataLateCredentialResponseCannotPublish(t *testing.T) {
	for _, projectPAT := range []bool{false, true} {
		t.Run(map[bool]string{false: "account revision", true: "project PAT"}[projectPAT], func(t *testing.T) {
			rig := newGithubRig(t)
			id := int64(7)
			project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
			if err != nil {
				t.Fatal(err)
			}
			var link store.GithubLink
			save := func(token string) {
				t.Helper()
				if projectPAT {
					if _, err := rig.store.SetProjectCredential(t.Context(), token, store.ProjectCredentialMeta{ProjectID: project.ProjectID, Read: true, Valid: true}); err != nil {
						t.Fatal(err)
					}
				} else {
					var err error
					link, err = rig.store.SaveGithub(t.Context(), link.ID, store.GithubPAT, token, "operator", "")
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			save("old")
			entered, release := make(chan struct{}), make(chan struct{})
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Header.Get("Authorization") == "Bearer old" {
					close(entered)
					<-release
				}
				writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			old := make(chan error, 1)
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
			go func() {
				_, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true)
				old <- err
			}()
			<-entered
			save("new")
			if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
				t.Fatal(err)
			}
			releaseOnce.Do(func() { close(release) })
			if err := <-old; err == nil {
				t.Fatal("old credential response published after replacement")
			}
			if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
				t.Fatal(err)
			}
			if requests.Load() != 2 || len(rig.api.githubMetadataEntries) != 1 || len(rig.api.githubMetadataFlights) != 0 {
				t.Fatalf("late response corrupted replacement: requests=%d entries=%d flights=%d", requests.Load(), len(rig.api.githubMetadataEntries), len(rig.api.githubMetadataFlights))
			}
		})
	}
}

func TestGithubMetadataExpiredRefreshFailureIsNotHidden(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	id := int64(7)
	project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	var denied atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if denied.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	denied.Store(true)
	rig.when = rig.when.Add(githubMetadataFreshness)
	for range 2 {
		if result, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err == nil || result.source != nil {
			t.Fatalf("expired success hid a refresh refusal: %+v %v", result.source, err)
		}
	}
	if requests.Load() != 3 || len(rig.api.githubMetadataEntries) != 0 {
		t.Fatalf("refresh failure was cached or hidden: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
}

func TestGithubMetadataPauseAllowsOnlyFreshMatchingAuthority(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	id := int64(7)
	project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	reset := strconv.FormatInt(rig.when.Add(10*time.Minute).Unix(), 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.Header().Set("X-Ratelimit-Resource", githubCore)
		w.Header().Set("X-Ratelimit-Reset", reset)
		writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	for range 2 {
		if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
	if !rig.api.githubPaused(scope) || requests.Load() != 1 {
		t.Fatal("fixture did not reuse fresh metadata during an active REST pause")
	}
	newID := int64(8)
	other := store.Project{Descriptor: projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/new", UpstreamID: &newID}}
	if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", other); err == nil {
		t.Fatal("fresh metadata authorized a different repository during REST pause")
	}
	rig.when = rig.when.Add(githubMetadataFreshness)
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err == nil {
		t.Fatal("ordinary read used expired metadata during REST pause")
	}
	if requests.Load() != 1 || len(rig.api.githubMetadataEntries) != 0 {
		t.Fatalf("pause bypassed freshness or sent a request: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
}

func TestGithubMetadataUnboundResponseRejectsIdentityHeldElsewhere(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	id := int64(7)
	if _, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/renamed", UpstreamID: &id}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeGithubDiscoveryMetadata(t, w, 7, "acme/api", GithubWeb+"/acme/api", GithubWeb+"/acme/api.git", "git@github.com:acme/api.git")
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
	unbound := store.Project{Descriptor: projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/api"}}
	if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", unbound); !errors.Is(err, store.ErrProjectIdentityConflict) {
		t.Fatalf("unbound response published an identity held under another namespace: %v", err)
	}
	if requests.Load() != 1 || len(rig.api.githubMetadataEntries) != 0 {
		t.Fatalf("conflicting upstream identity was cached: requests=%d entries=%d", requests.Load(), len(rig.api.githubMetadataEntries))
	}
}
