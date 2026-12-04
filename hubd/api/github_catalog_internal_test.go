package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

type githubCatalogRow struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	WebURL   string `json:"html_url"`
	CloneURL string `json:"clone_url"`
	SSHURL   string `json:"ssh_url"`
}

type catalogWindowResult struct {
	catalog Catalog
	err     error
}

func catalogResponse(ctx context.Context, a *API) (Catalog, error) {
	w := httptest.NewRecorder()
	a.listRepositories(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/repositories", nil))
	if w.Code != http.StatusOK {
		return Catalog{}, fmt.Errorf("catalog HTTP %d: %s", w.Code, w.Body.String())
	}
	var catalog Catalog
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		return Catalog{}, fmt.Errorf("decode catalog: %w", err)
	}
	return catalog, nil
}

func TestGithubCatalogConcurrentWindowsAndCancellation(t *testing.T) {
	for _, cancelFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("cancel=", cancelFirst), func(t *testing.T) {
			rig := newGithubRig(t)
			logger, logs := githubObservationLogger()
			rig.api.Logger = logger
			rig.linked(t)
			var requests atomic.Int32
			var gate atomic.Pointer[chan struct{}]
			entered := make(chan struct{}, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				rows := []githubCatalogRow{catalogRow(101)}
				if r.URL.Query().Get("page") == "1" {
					release := *gate.Load()
					entered <- struct{}{}
					<-release
					rows = make([]githubCatalogRow, 100)
					for i := range rows {
						rows[i] = catalogRow(int64(i + 1))
					}
				}
				writeCatalogRows(t, w, rows)
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			for acquisition := range 2 {
				release := make(chan struct{})
				gate.Store(&release)
				var releaseOnce sync.Once
				t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
				joined := make(chan struct{})
				var observeSecond atomic.Bool
				var observations atomic.Int32
				rig.api.Now = func() time.Time {
					// The second request first synchronizes scopes, then enters the
					// actual catalog lookup. Both clocks run under githubCatalogMu;
					// holding the HTTP response until this point proves flight sharing.
					if observeSecond.Load() && observations.Add(1) == 2 {
						close(joined)
					}
					return rig.when
				}
				ctx, cancel := context.WithCancel(t.Context())
				first, second := make(chan error, 1), make(chan error, 1)
				read := func(ctx context.Context, result chan<- error) {
					catalog, err := catalogResponse(ctx, rig.api)
					if err == nil && (catalog.State != "ready" || len(catalog.Repositories) != 101) {
						err = fmt.Errorf("incomplete shared catalog: state=%s rows=%d", catalog.State, len(catalog.Repositories))
					}
					result <- err
				}
				go read(ctx, first)
				<-entered
				observeSecond.Store(true)
				go read(t.Context(), second)
				<-joined
				if cancelFirst {
					cancel()
					if err := <-first; err == nil {
						t.Fatal("cancelled window published a catalog")
					}
				}
				releaseOnce.Do(func() { close(release) })
				if err := <-second; err != nil {
					t.Fatal(err)
				}
				if !cancelFirst {
					if err := <-first; err != nil {
						t.Fatal(err)
					}
				}
				cancel()
				if got := requests.Load(); got != int32(2*(acquisition+1)) {
					t.Fatalf("concurrent windows fetched %d pages in acquisition %d", got, acquisition)
				}
				if got := rig.api.githubRequests[githubCatalog].Load(); got != uint64(2*(acquisition+1)) || githubObservationAcquisitions(t, logs, "catalog") != acquisition+1 {
					t.Fatalf("shared catalog logged waiter acquisitions: attempts=%d logs=%s", got, logs.String())
				}
				before := logs.String()
				if cached := readCatalog(t, rig.api); cached.State != "ready" || len(cached.Repositories) != 101 {
					t.Fatalf("cached window lost rows: %+v", cached)
				}
				if requests.Load() != int32(2*(acquisition+1)) || logs.String() != before {
					t.Fatal("cached catalog window added an HTTP attempt or acquisition summary")
				}
				rig.when = rig.when.Add(5 * time.Minute)
			}
		})
	}
}

func TestGithubCatalogFailedRefreshNeverPublishesPartialOrExpiredRows(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	var failSecond atomic.Bool
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Query().Get("page") == "2" {
			if failSecond.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			writeCatalogRows(t, w, []githubCatalogRow{catalogRow(101)})
			return
		}
		rows := make([]githubCatalogRow, 100)
		for i := range rows {
			rows[i] = catalogRow(int64(i + 1))
		}
		writeCatalogRows(t, w, rows)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	if catalog := readCatalog(t, rig.api); catalog.State != "ready" || len(catalog.Repositories) != 101 {
		t.Fatalf("warm catalog failed: %+v", catalog)
	}
	failSecond.Store(true)
	rig.when = rig.when.Add(5 * time.Minute)
	for range 2 {
		catalog := readCatalog(t, rig.api)
		if catalog.State != "failed" || len(catalog.Repositories) != 0 || len(catalog.Errors) != 1 {
			t.Fatalf("failed page exposed partial or expired catalog: %+v", catalog)
		}
	}
	if requests.Load() != 6 || len(rig.api.githubCatalogEntries) != 0 {
		t.Fatalf("failed refresh was cached: pages=%d entries=%d", requests.Load(), len(rig.api.githubCatalogEntries))
	}
}

func TestGithubCatalogSeedsOnlyExactCredentialAndProviderWebEvidence(t *testing.T) {
	for _, web := range []string{"provider", "missing", "wrong"} {
		t.Run(web, func(t *testing.T) {
			rig := newGithubRig(t)
			logger, logs := githubObservationLogger()
			rig.api.Logger = logger
			link := addGithubConnection(t, rig, "account")
			var metadata atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				row := catalogRow(7)
				if r.URL.Path == "/user/repos" {
					if web == "missing" {
						row.WebURL = ""
					}
					if web == "wrong" {
						row.WebURL = "https://other.example/acme/repo-7"
					}
					writeCatalogRows(t, w, []githubCatalogRow{row})
					return
				}
				metadata.Add(1)
				writeGithubDiscoveryMetadata(t, w, row.ID, row.FullName, row.WebURL, row.CloneURL, row.SSHURL)
			}))
			t.Cleanup(server.Close)
			rig.api.GithubAPI = server.URL
			catalog := readCatalog(t, rig.api)
			if catalog.State != "ready" || len(catalog.Repositories) != 1 {
				t.Fatalf("catalog failed: %+v", catalog)
			}
			project, err := rig.store.Project(t.Context(), catalog.Repositories[0].ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
			metadataRepo, found, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", project)
			if err != nil {
				t.Fatal(err)
			}
			if !found || metadataRepo.WebURL != catalogRow(7).WebURL {
				t.Fatalf("metadata reader accepted fabricated or missing web evidence: %+v", metadataRepo)
			}
			want := int32(0)
			if web != "provider" {
				want = 1
			}
			if metadata.Load() != want {
				t.Fatalf("catalog fabricated provider web evidence: lookups=%d want=%d", metadata.Load(), want)
			}
			if githubObservationAcquisitions(t, logs, "catalog") != 1 || githubObservationAcquisitions(t, logs, "repository_metadata") != int(want) || rig.api.githubRequests[githubMetadata].Load() != uint64(want) {
				t.Fatalf("seeded metadata emitted an acquisition: %s", logs.String())
			}
			before := logs.String()
			if _, found, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", project); err != nil || !found {
				t.Fatalf("cached metadata disappeared: found=%t err=%v", found, err)
			}
			if logs.String() != before || metadata.Load() != want {
				t.Fatal("metadata cache hit added an HTTP attempt or acquisition summary")
			}
			other := addGithubConnection(t, rig, "other-account")
			otherScope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: other.ID, Revision: other.Revision})
			if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), otherScope, "other-account", project); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.store.SetProjectCredential(t.Context(), "project-pat", store.ProjectCredentialMeta{ProjectID: project.ProjectID, Read: true, Valid: true}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), githubProjectScope(project, "project-pat"), "project-pat", project); err != nil {
				t.Fatal(err)
			}
			if metadata.Load() != want+2 {
				t.Fatalf("catalog permission set crossed credentials: lookups=%d", metadata.Load())
			}
		})
	}
}

func TestGithubCatalogCredentialFencesAndPruning(t *testing.T) {
	for _, remove := range []bool{false, true} {
		for _, pending := range []bool{false, true} {
			t.Run(fmt.Sprintf("remove=%t/pending=%t", remove, pending), func(t *testing.T) {
				rig := newGithubRig(t)
				link := addGithubConnection(t, rig, "old")
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					id := int64(8)
					if r.Header.Get("Authorization") == "Bearer old" {
						id = 7
						if pending {
							close(entered)
							<-release
						}
					}
					writeCatalogRows(t, w, []githubCatalogRow{catalogRow(id)})
				}))
				t.Cleanup(server.Close)
				t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
				rig.api.GithubAPI = server.URL
				old := make(chan catalogWindowResult, 1)
				if pending {
					go func() {
						catalog, err := catalogResponse(t.Context(), rig.api)
						old <- catalogWindowResult{catalog, err}
					}()
					<-entered
				} else if catalog := readCatalog(t, rig.api); len(catalog.Repositories) != 1 || *catalog.Repositories[0].UpstreamID != 7 {
					t.Fatalf("warm catalog failed: %+v", catalog)
				}
				if remove {
					if err := rig.store.DeleteGithub(t.Context(), link.ID); err != nil {
						t.Fatal(err)
					}
				} else if _, err := rig.store.SaveGithub(t.Context(), link.ID, store.GithubPAT, "new", "octo", "old"); err != nil {
					t.Fatal(err)
				}
				current := readCatalog(t, rig.api)
				if remove {
					if current.State != "no-connections" || len(current.Repositories) != 0 {
						t.Fatalf("removed account exposed old rows: %+v", current)
					}
				} else if current.State != "ready" || len(current.Repositories) != 1 || *current.Repositories[0].UpstreamID != 8 {
					t.Fatalf("replacement exposed old rows: %+v", current)
				}
				if pending {
					releaseOnce.Do(func() { close(release) })
					if result := <-old; result.err != nil || result.catalog.State != "failed" || len(result.catalog.Repositories) != 0 {
						t.Fatalf("late old response published: %+v", result)
					}
				}
				wantRequests, wantEntries := int32(2), 1
				if remove {
					wantRequests, wantEntries = 1, 0
				}
				if requests.Load() != wantRequests || len(rig.api.githubCatalogEntries) != wantEntries || len(rig.api.githubCatalogFlights) != 0 {
					t.Fatalf("obsolete scope retained: requests=%d entries=%d flights=%d", requests.Load(), len(rig.api.githubCatalogEntries), len(rig.api.githubCatalogFlights))
				}
			})
		}
	}
}

func TestGithubCatalogMoveInvalidatesOnlyAffectedCatalogs(t *testing.T) {
	rig := newGithubRig(t)
	unrelatedID := int64(99)
	if _, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/unrelated", UpstreamID: &unrelatedID}); err != nil {
		t.Fatal(err)
	}
	addGithubConnection(t, rig, "affected")
	addGithubConnection(t, rig, "other")
	var moved atomic.Bool
	var affected, other atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := catalogRow(8)
		if r.Header.Get("Authorization") == "Bearer affected" {
			affected.Add(1)
			row = catalogRow(7)
			if moved.Load() {
				row.FullName = "acme/renamed"
				row.WebURL = GithubWeb + "/acme/renamed"
				row.CloneURL = row.WebURL + ".git"
				row.SSHURL = "git@github.com:acme/renamed.git"
			}
		} else {
			other.Add(1)
		}
		writeCatalogRows(t, w, []githubCatalogRow{row})
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	catalog := readCatalog(t, rig.api)
	if catalog.State != "ready" || len(catalog.Repositories) != 2 {
		t.Fatalf("initial catalogs failed: %+v", catalog)
	}
	var project store.Project
	for _, row := range catalog.Repositories {
		if *row.UpstreamID == 7 {
			project = row.Project
		}
	}
	if _, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := rig.store.RecordProjectMove(t.Context(), project.ProjectID, "acme/renamed", 7); err != nil {
		t.Fatal(err)
	}
	moves, err := rig.store.ProjectMoves(t.Context())
	if err != nil || len(moves) != 1 || moves[0].ProjectID != project.ProjectID || moves[0].ID == project.ProjectID {
		t.Fatalf("fixture must use distinct recorded Move and project IDs: %+v project=%d err=%v", moves, project.ProjectID, err)
	}
	source := protocol.RepositorySource{HTTPSCloneURL: GithubWeb + "/acme/renamed.git", SSHCloneURL: "git@github.com:acme/renamed.git"}
	if _, err := rig.store.MoveProject(t.Context(), moves[0].ID, nil, &source); err != nil {
		t.Fatal(err)
	}
	moved.Store(true)
	catalog = readCatalog(t, rig.api)
	if catalog.State != "ready" || len(catalog.Repositories) != 2 {
		t.Fatalf("post-Move catalogs failed: %+v", catalog)
	}
	for _, row := range catalog.Repositories {
		if *row.UpstreamID == 7 && (row.ProjectID != project.ProjectID || row.Namespace != "acme/renamed") {
			t.Fatalf("old binding was reused after accepted Move: %+v", row)
		}
	}
	if affected.Load() != 2 || other.Load() != 1 {
		t.Fatalf("Move invalidation crossed catalog scopes: affected=%d other=%d", affected.Load(), other.Load())
	}
	discovery, err := rig.api.discoverRepositorySourceMetadata(t.Context(), project.ProjectID, nil, true)
	if err != nil || discovery.source == nil || discovery.source.HTTPSCloneURL != source.HTTPSCloneURL {
		t.Fatalf("accepted Move reused old seeded endpoints: %+v %v", discovery.source, err)
	}
}

func TestGithubCatalogPendingMoveFencesLateAcquisition(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	id := int64(7)
	project, err := rig.store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: GithubWeb, Namespace: "acme/repo-7", UpstreamID: &id})
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		row := catalogRow(7)
		if requests.Add(1) == 1 {
			close(entered)
			<-release
		} else {
			row.FullName = "acme/renamed"
			row.WebURL = GithubWeb + "/acme/renamed"
			row.CloneURL = row.WebURL + ".git"
			row.SSHURL = "git@github.com:acme/renamed.git"
		}
		writeCatalogRows(t, w, []githubCatalogRow{row})
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	rig.api.GithubAPI = server.URL
	old := make(chan catalogWindowResult, 1)
	go func() {
		catalog, err := catalogResponse(t.Context(), rig.api)
		old <- catalogWindowResult{catalog, err}
	}()
	<-entered
	if err := rig.store.RecordProjectMove(t.Context(), project.ProjectID, "acme/renamed", 7); err != nil {
		t.Fatal(err)
	}
	moves, err := rig.store.ProjectMoves(t.Context())
	if err != nil || len(moves) != 1 || moves[0].ProjectID != project.ProjectID {
		t.Fatalf("recorded Move missing: %+v %v", moves, err)
	}
	source := protocol.RepositorySource{HTTPSCloneURL: GithubWeb + "/acme/renamed.git", SSHCloneURL: "git@github.com:acme/renamed.git"}
	if _, err := rig.store.MoveProject(t.Context(), moves[0].ID, nil, &source); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	current, err := catalogResponse(ctx, rig.api)
	if err != nil || current.State != "ready" || len(current.Repositories) != 1 || current.Repositories[0].Namespace != "acme/renamed" {
		t.Fatalf("post-Move reader joined old acquisition: %+v %v", current, err)
	}
	releaseOnce.Do(func() { close(release) })
	if result := <-old; result.err != nil || result.catalog.State != "failed" || len(result.catalog.Repositories) != 0 {
		t.Fatalf("late pre-Move catalog published: %+v", result)
	}
	if requests.Load() != 2 {
		t.Fatalf("post-Move reader did not acquire fresh catalog: %d", requests.Load())
	}
}

func TestGithubCatalogKeepsLocalProjectStateLive(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		writeCatalogRows(t, w, []githubCatalogRow{catalogRow(7)})
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	catalog := readCatalog(t, rig.api)
	projectID := catalog.Repositories[0].ProjectID
	if _, err := rig.store.SetProjectFavorite(t.Context(), projectID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.SetProjectIcon(t.Context(), projectID, "data:image/svg+xml;base64,PHN2Zy8+"); err != nil {
		t.Fatal(err)
	}
	for _, saved := range []bool{true, false} {
		catalog = readCatalog(t, rig.api)
		if len(catalog.Repositories) != 1 || catalog.Repositories[0].ProjectID != projectID {
			t.Fatalf("catalog lost local project identity: %+v", catalog)
		}
		w := httptest.NewRecorder()
		rig.api.listProjects(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/projects", nil))
		var projects struct {
			Projects []APIProject `json:"projects"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &projects); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(projects.Projects) != 1 || projects.Projects[0].Saved != saved {
			t.Fatalf("cached catalog hid local saved state: %s", w.Body.String())
		}
		if saved {
			if err := rig.store.ClearProjectFavorite(t.Context(), projectID); err != nil {
				t.Fatal(err)
			}
			if err := rig.store.ClearProjectIcon(t.Context(), projectID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("local state change refetched catalog: %d", requests.Load())
	}
}

func TestGithubCatalogSeedCannotExtendListingFreshness(t *testing.T) {
	rig := newGithubRig(t)
	link := addGithubConnection(t, rig, "account")
	var metadata atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user/repos" {
			writeCatalogRows(t, w, []githubCatalogRow{catalogRow(7)})
			return
		}
		metadata.Add(1)
		http.Error(w, "permission denied", http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	catalog := readCatalog(t, rig.api)
	project, err := rig.store.Project(t.Context(), catalog.Repositories[0].ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	scope := githubAccountScope(catalogConnection{Instance: GithubWeb, ID: link.ID, Revision: link.Revision})
	rig.when = rig.when.Add(4 * time.Minute)
	if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", project); err != nil {
		t.Fatal(err)
	}
	rig.when = rig.when.Add(time.Minute)
	if _, _, err := rig.api.githubRepositoryMetadata(t.Context(), scope, "account", project); err == nil {
		t.Fatal("catalog seed extended expired authority")
	}
	if metadata.Load() != 1 {
		t.Fatalf("expired seed did not require a fresh metadata read: %d", metadata.Load())
	}
}

func TestGithubCatalogDeploymentChangePrunesPreviousAuthority(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	var instance atomic.Value
	instance.Store(GithubWeb)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		row := catalogRow(7)
		row.WebURL = instance.Load().(string) + "/" + row.FullName
		row.CloneURL = row.WebURL + ".git"
		writeCatalogRows(t, w, []githubCatalogRow{row})
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	first := readCatalog(t, rig.api)
	if first.State != "ready" || len(first.Repositories) != 1 {
		t.Fatalf("initial catalog failed: %+v", first)
	}
	rig.api.GithubWeb = "https://enterprise.example/root"
	instance.Store(rig.api.GithubWeb)
	current := readCatalog(t, rig.api)
	if current.State != "ready" || len(current.Repositories) != 1 || current.Repositories[0].Instance != rig.api.GithubWeb || current.Repositories[0].ProjectID == first.Repositories[0].ProjectID {
		t.Fatalf("deployment reused old catalog identity: %+v", current)
	}
	if requests.Load() != 2 || len(rig.api.githubCatalogEntries) != 1 {
		t.Fatalf("deployment retained old scope: requests=%d entries=%d", requests.Load(), len(rig.api.githubCatalogEntries))
	}
}

func catalogRow(id int64) githubCatalogRow {
	namespace := fmt.Sprintf("acme/repo-%d", id)
	return githubCatalogRow{ID: id, FullName: namespace, WebURL: GithubWeb + "/" + namespace, CloneURL: GithubWeb + "/" + namespace + ".git", SSHURL: "git@github.com:" + namespace + ".git"}
}

func writeCatalogRows(t *testing.T, w http.ResponseWriter, rows []githubCatalogRow) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(rows); err != nil {
		t.Error(err)
	}
}

func TestGithubCatalogSharedAcrossWindowsAndExpiry(t *testing.T) {
	rig := newGithubRig(t)
	rig.linked(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/user/repos" {
			t.Errorf("unexpected catalog request: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		rows := []githubCatalogRow{catalogRow(101)}
		if r.URL.Query().Get("page") == "1" {
			rows = make([]githubCatalogRow, 100)
			for i := range rows {
				rows[i] = catalogRow(int64(i + 1))
			}
		}
		writeCatalogRows(t, w, rows)
	}))
	t.Cleanup(server.Close)
	rig.api.GithubAPI = server.URL
	for window := range 2 {
		catalog := readCatalog(t, rig.api)
		if catalog.State != "ready" || len(catalog.Repositories) != 101 {
			t.Fatalf("window %d did not receive complete catalog: %+v", window, catalog)
		}
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("two windows fetched %d pages, want 2", got)
	}
	rig.when = rig.when.Add(5 * time.Minute)
	if catalog := readCatalog(t, rig.api); catalog.State != "ready" || len(catalog.Repositories) != 101 {
		t.Fatalf("expired catalog did not refresh: %+v", catalog)
	}
	if got := requests.Load(); got != 4 {
		t.Fatalf("expiry fetched %d total pages, want 4", got)
	}
}
