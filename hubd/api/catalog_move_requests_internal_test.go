package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestCatalogRefreshFetchesOnlyMissingRetainedIdentities(t *testing.T) {
	for _, provider := range []projectidentity.Provider{projectidentity.GitHub, projectidentity.GitLab} {
		t.Run(string(provider), func(t *testing.T) {
			t.Parallel()
			a := catalogAPI(t)
			when := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
			a.Now = func() time.Time { return when }
			var mode, lists, lookups atomic.Int32
			var server *httptest.Server
			server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer selected" && r.Header.Get("PRIVATE-TOKEN") != "selected" {
					t.Error("catalog metadata credential missing")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				entry := func(id int, namespace string) map[string]any {
					if provider == projectidentity.GitLab {
						return map[string]any{"id": id, "path_with_namespace": namespace, "web_url": server.URL + "/" + namespace, "ssh_url_to_repo": "git@source.example:" + namespace + ".git", "http_url_to_repo": server.URL + "/" + namespace + ".git"}
					}
					return map[string]any{"id": id, "full_name": namespace, "ssh_url": "git@source.example:" + namespace + ".git", "clone_url": server.URL + "/" + namespace + ".git"}
				}
				var answer any
				switch r.URL.Path {
				case "/user/repos", "/api/v4/projects":
					lists.Add(1)
					batch := []map[string]any{}
					for id := 1; id <= 5; id++ {
						if (mode.Load() == 1 || mode.Load() == 2) && id <= 2 {
							continue
						}
						namespace := "group/project" + strconv.Itoa(id)
						if mode.Load() == 3 && id == 1 {
							namespace = "moved/project1"
						}
						batch = append(batch, entry(id, namespace))
					}
					if mode.Load() == 2 {
						batch = append(batch, entry(6, "group/project1"))
					}
					answer = batch
				case "/repositories/1", "/api/v4/projects/1":
					lookups.Add(1)
					answer = entry(1, "moved/project1")
				default:
					t.Errorf("catalog issued an unnecessary metadata lookup: %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if err := json.NewEncoder(w).Encode(answer); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			a.Client = server.Client()
			a.GithubAPI, a.GithubWeb = server.URL, server.URL
			if provider == projectidentity.GitLab {
				if _, err := a.Store.SaveGitlab(t.Context(), 0, server.URL, "selected", 1, "operator", "account"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := a.Store.SaveGithub(t.Context(), 0, store.GithubPAT, "selected", "operator", "account"); err != nil {
				t.Fatal(err)
			}
			first := readCatalog(t, a)
			if first.State != "ready" || len(first.Repositories) != 5 {
				t.Fatalf("incomplete initial catalog: %+v", first)
			}
			var retainedID int64
			for _, repo := range first.Repositories {
				if *repo.UpstreamID == 1 {
					retainedID = repo.ProjectID
				}
			}
			if retainedID == 0 {
				t.Fatal("initial catalog omitted project 1")
			}
			for range 2 {
				if catalog := readCatalog(t, a); catalog.State != "ready" || len(catalog.Repositories) != 5 {
					t.Fatalf("repeat catalog lost listed identities: %+v", catalog)
				}
			}
			wantLists := int32(3)
			if provider == projectidentity.GitHub {
				wantLists = 1
			}
			if lookups.Load() != 0 || lists.Load() != wantLists {
				t.Fatalf("N listed projects triggered metadata reads: lists=%d lookups=%d", lists.Load(), lookups.Load())
			}
			if _, err := a.Store.SetProjectFavorite(t.Context(), retainedID); err != nil {
				t.Fatal(err)
			}
			readCatalog(t, a)
			if lookups.Load() != 0 {
				t.Fatal("fully listed retained project was fetched individually")
			}
			mode.Store(3)
			when = when.Add(githubCatalogFreshness)
			readCatalog(t, a)
			listedMoves, err := a.Store.ProjectMoves(t.Context())
			if err != nil || len(listedMoves) != 1 || listedMoves[0].ProjectID != retainedID || listedMoves[0].To != "moved/project1" || lookups.Load() != 0 {
				t.Fatalf("listed rename required metadata or lost Move evidence: %+v lookups=%d %v", listedMoves, lookups.Load(), err)
			}
			mode.Store(0)
			when = when.Add(githubCatalogFreshness)
			readCatalog(t, a)
			if lookups.Load() != 0 {
				t.Fatal("restored fully listed identity was fetched individually")
			}
			mode.Store(1)
			when = when.Add(githubCatalogFreshness)
			catalog := readCatalog(t, a)
			if catalog.State != "ready" || len(catalog.Repositories) != 3 || lookups.Load() != 1 {
				t.Fatalf("missing retained and discovery-only rows were not distinguished: %+v lookups=%d", catalog, lookups.Load())
			}
			moves, err := a.Store.ProjectMoves(t.Context())
			if err != nil || len(moves) != 1 || moves[0].ProjectID != retainedID || moves[0].From != "group/project1" || moves[0].To != "moved/project1" {
				t.Fatalf("numeric lookup lost retained Move: %+v %v", moves, err)
			}
			// Cached upstream rows do not cache retained-project Move settlement.
			readCatalog(t, a)
			if lookups.Load() != 2 {
				t.Fatalf("cached catalog skipped fresh retained Move lookup: %d", lookups.Load())
			}
			mode.Store(2)
			when = when.Add(githubCatalogFreshness)
			catalog = readCatalog(t, a)
			if len(catalog.Repositories) != 4 || lookups.Load() != 3 {
				t.Fatalf("replacement catalog lost retained numeric lookup: %+v lookups=%d", catalog, lookups.Load())
			}
			for _, repo := range catalog.Repositories {
				if *repo.UpstreamID == 6 && repo.ProjectID == retainedID {
					t.Fatal("replacement namespace adopted historical project ID")
				}
			}
			retained, err := a.Store.Project(t.Context(), retainedID)
			if err != nil || retained.UpstreamID == nil || *retained.UpstreamID != 1 || retained.Namespace != "group/project1" {
				t.Fatalf("discovery silently accepted Move or replacement: %+v %v", retained, err)
			}
			projects, err := a.Store.Projects(t.Context())
			if err != nil || len(projects) != 6 {
				t.Fatalf("catalog absence deleted historical discovery identities: %+v %v", projects, err)
			}
		})
	}
}
