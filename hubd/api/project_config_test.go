package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

func TestProjectConfigAPIRejectsStaleAndInvalidWrites(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	path := "/api/project-config/1"
	var cfg store.ProjectConfig
	h.call(http.MethodGet, path, nil, http.StatusNotFound, nil)
	h.call(http.MethodPut, path, map[string]any{"yaml": "network: {}", "generation": 0}, http.StatusNotFound, nil)
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/app")); err != nil {
		t.Fatal(err)
	}
	path = h.projectPath("/api/project-config/", "acme/app")
	h.call(http.MethodGet, path, nil, http.StatusOK, &cfg)
	if cfg.Present || cfg.Generation != 0 {
		t.Fatalf("new project config = %+v", cfg)
	}
	h.call(http.MethodPut, path, map[string]any{"yaml": "network:\n  unknown: true\n", "generation": 0}, http.StatusBadRequest, nil)
	h.call(http.MethodPut, path, map[string]any{"yaml": "network: {}"}, http.StatusBadRequest, nil)
	h.call(http.MethodDelete, path, nil, http.StatusBadRequest, nil)
	h.call(http.MethodPut, path, map[string]any{"yaml": "# note\nnetwork:\n  allow: [example.com]\n", "generation": 0}, http.StatusOK, &cfg)
	if !cfg.Present || cfg.Generation == 0 {
		t.Fatalf("saved = %+v", cfg)
	}
	h.call(http.MethodPut, path, map[string]any{"yaml": "network: {}", "generation": 0}, http.StatusConflict, nil)
	h.call(http.MethodPut, path+"/allow", map[string]any{"hosts": []string{"second.example.com"}}, http.StatusOK, &cfg)
	if !strings.Contains(cfg.YAML, "# note") || !strings.Contains(cfg.YAML, "second.example.com") {
		t.Fatalf("allow = %+v", cfg)
	}
	h.call(http.MethodDelete, path, map[string]any{"generation": cfg.Generation}, http.StatusOK, &cfg)
	if cfg.Present {
		t.Fatalf("deleted = %+v", cfg)
	}
	h.call(http.MethodGet, "/api/sandbox-config-schema", nil, http.StatusOK, nil)
}

func TestProjectConfigAPIPersistsCompanionAndEscapedDocumentBounds(t *testing.T) {
	h := newHub(t, "")
	if _, err := h.store.SetProjectFavorite(t.Context(), h.projectID(t, "acme/bundle")); err != nil {
		t.Fatal(err)
	}
	path := h.projectPath("/api/project-config/", "acme/bundle")
	var saved store.ProjectConfig
	// JSON escaping expands these bytes well past the former 64 KiB body limit.
	bundle := store.ProjectConfig{YAML: "build: {dockerfile: build/Recipe}\nharnesses: [claude-code]\n", Dockerfile: strings.Repeat("\t", store.MaxProjectConfigDocumentBytes), DockerfileEnabled: false}
	h.call(http.MethodPut, path, bundle, http.StatusOK, &saved)
	if saved.Dockerfile != bundle.Dockerfile || saved.DockerfileEnabled || !saved.Present {
		t.Fatalf("saved bundle = %+v", saved)
	}
	bundle.Generation, bundle.DockerfileEnabled = saved.Generation, true
	h.call(http.MethodPut, path, bundle, http.StatusBadRequest, nil)
	bundle.Dockerfile = "FROM alpine\n"
	h.call(http.MethodPut, path, bundle, http.StatusOK, &saved)
	var loaded store.ProjectConfig
	h.call(http.MethodGet, path, nil, http.StatusOK, &loaded)
	if loaded != saved || !loaded.DockerfileEnabled {
		t.Fatalf("loaded = %+v", loaded)
	}
	bundle.Generation, bundle.Dockerfile = saved.Generation, strings.Repeat("x", store.MaxProjectConfigDocumentBytes+1)
	h.call(http.MethodPut, path, bundle, http.StatusBadRequest, nil)
	h.call(http.MethodGet, path, nil, http.StatusOK, &loaded)
	if loaded != saved {
		t.Fatal("invalid write changed bundle")
	}
}
