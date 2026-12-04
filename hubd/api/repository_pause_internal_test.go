package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
)

func TestProjectMetadataSharesRevisionScopedCatalogRatePauses(t *testing.T) {
	for _, provider := range []projectidentity.Provider{projectidentity.GitHub, projectidentity.GitLab} {
		for _, catalogFirst := range []bool{false, true} {
			t.Run(string(provider)+"/catalog-first="+strconv.FormatBool(catalogFirst), func(t *testing.T) {
				a := catalogAPI(t)
				now := time.Date(2026, 10, 19, 12, 0, 0, 0, time.UTC)
				a.Now = func() time.Time { return now }
				var limitedCalls, healthyMetadata atomic.Int32
				var server *httptest.Server
				server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					token := r.Header.Get("PRIVATE-TOKEN")
					if provider == projectidentity.GitHub {
						token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
					}
					if strings.HasPrefix(token, "limited") {
						limitedCalls.Add(1)
						w.Header().Set("Retry-After", "120")
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
					if token != "healthy" {
						t.Errorf("unexpected metadata credential")
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					if r.URL.Path == "/api/v4/projects" || r.URL.Path == "/user/repos" {
						if _, err := w.Write([]byte("[]")); err != nil {
							t.Error(err)
						}
						return
					}
					id, err := strconv.ParseInt(r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], 10, 64)
					if err != nil || id < 1 || id > 3 {
						t.Errorf("unexpected metadata path: %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					healthyMetadata.Add(1)
					namespace := "group/project" + strconv.FormatInt(id, 10)
					var response map[string]any
					if provider == projectidentity.GitLab {
						response = map[string]any{"id": id, "path_with_namespace": namespace, "web_url": server.URL + "/" + namespace, "ssh_url_to_repo": "git@source.example:" + namespace + ".git", "http_url_to_repo": server.URL + "/" + namespace + ".git"}
					} else {
						response = map[string]any{"id": id, "full_name": namespace, "ssh_url": "git@source.example:" + namespace + ".git", "clone_url": server.URL + "/" + namespace + ".git"}
					}
					if err := json.NewEncoder(w).Encode(response); err != nil {
						t.Error(err)
					}
				}))
				t.Cleanup(server.Close)
				a.Client = server.Client()
				a.GithubAPI, a.GithubWeb = server.URL, server.URL
				save := func(id int64, token, login string) int64 {
					t.Helper()
					if provider == projectidentity.GitLab {
						userID := int64(1)
						if login == "healthy" {
							userID = 2
						}
						link, err := a.Store.SaveGitlab(t.Context(), id, server.URL, token, userID, login, login)
						if err != nil {
							t.Fatal(err)
						}
						return link.ID
					}
					link, err := a.Store.SaveGithub(t.Context(), id, store.GithubPAT, token, login, login)
					if err != nil {
						t.Fatal(err)
					}
					return link.ID
				}
				limitedID := save(0, "limited", "limited")
				save(0, "healthy", "healthy")
				for id := int64(1); id <= 3; id++ {
					project, err := a.Store.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: provider, Instance: server.URL, Namespace: "group/project" + strconv.FormatInt(id, 10), UpstreamID: &id})
					if err != nil {
						t.Fatal(err)
					}
					if _, err := a.Store.SetProjectFavorite(t.Context(), project.ProjectID); err != nil {
						t.Fatal(err)
					}
				}
				if catalogFirst {
					catalog := readCatalog(t, a)
					if catalog.State != "partial" || len(catalog.Repositories) != 0 || len(catalog.Errors) != 1 {
						t.Fatalf("catalog mixed failed and successful connections: %+v", catalog)
					}
				}
				refresh := func() {
					t.Helper()
					if err := a.refreshProjectMoves(t.Context(), map[string]bool{string(provider) + "\x00" + server.URL: true}, nil); err != nil {
						t.Fatal(err)
					}
				}
				refresh()
				if limitedCalls.Load() != 1 || healthyMetadata.Load() < 3 {
					t.Fatalf("metadata ignored pause or healthy fallback: limited=%d healthy=%d", limitedCalls.Load(), healthyMetadata.Load())
				}
				refresh()
				if limitedCalls.Load() != 1 {
					t.Fatalf("metadata retried before Retry-After: %d", limitedCalls.Load())
				}
				now = now.Add(121 * time.Second)
				refresh()
				if limitedCalls.Load() != 2 {
					t.Fatalf("metadata did not retry after Retry-After: %d", limitedCalls.Load())
				}
				save(limitedID, "limited-replaced", "limited")
				refresh()
				if limitedCalls.Load() != 3 {
					t.Fatalf("replacement credential retained old revision pause: %d", limitedCalls.Load())
				}
				refresh()
				if limitedCalls.Load() != 3 {
					t.Fatalf("replacement metadata failure was not paused: %d", limitedCalls.Load())
				}
			})
		}
	}
}
