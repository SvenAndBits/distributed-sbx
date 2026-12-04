package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/auth"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
)

type adhocSandboxConfigWrite struct {
	YAML       string `json:"yaml"`
	Generation int64  `json:"generation"`
}

func TestAdhocSandboxConfigAPIRoundTrip(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const path = "/api/adhoc-sandbox-config"
	var cfg store.AdhocSandboxConfig
	h.call(http.MethodGet, path, nil, http.StatusOK, &cfg)
	if cfg != (store.AdhocSandboxConfig{}) {
		t.Fatalf("unsaved config = %+v", cfg)
	}
	initial := adhocSandboxConfigWrite{YAML: "# administrative tasks\nnetwork:\n  allow: [example.com]\n"}
	h.call(http.MethodPut, path, initial, http.StatusOK, &cfg)
	if !cfg.Present || cfg.Generation <= 0 || cfg.YAML != initial.YAML {
		t.Fatalf("saved config = %+v", cfg)
	}
	var loaded store.AdhocSandboxConfig
	h.call(http.MethodGet, path, nil, http.StatusOK, &loaded)
	if loaded != cfg {
		t.Fatalf("loaded = %+v; want %+v", loaded, cfg)
	}
	h.call(http.MethodPut, path, initial, http.StatusConflict, nil)
	h.call(http.MethodDelete, path, json.RawMessage(`{"generation":0}`), http.StatusConflict, nil)
	previous := cfg.Generation
	h.call(http.MethodPut, path+"/allow", json.RawMessage(`{"hosts":["second.example.com"]}`), http.StatusOK, &cfg)
	if cfg.Generation <= previous || !cfg.Present || !strings.Contains(cfg.YAML, "# administrative tasks") || !strings.Contains(cfg.YAML, "second.example.com") || !strings.Contains(cfg.YAML, "example.com") {
		t.Fatalf("appended config = %+v", cfg)
	}
	h.call(http.MethodDelete, path, cfg, http.StatusOK, &cfg)
	if cfg.Present || cfg.YAML != "" || cfg.Generation <= previous {
		t.Fatalf("deleted config = %+v", cfg)
	}
	h.call(http.MethodGet, path, nil, http.StatusOK, &loaded)
	if loaded != cfg {
		t.Fatalf("deleted config read = %+v; want %+v", loaded, cfg)
	}
	h.call(http.MethodPut, path, initial, http.StatusConflict, nil)
	h.call(http.MethodPut, path+"/allow", json.RawMessage(`{"hosts":["fresh.example.com"]}`), http.StatusOK, &cfg)
	if !cfg.Present || !strings.Contains(cfg.YAML, "fresh.example.com") {
		t.Fatalf("allow from defaults = %+v", cfg)
	}
}

func TestAdhocSandboxConfigAPIRejectsInvalidWrites(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const path = "/api/adhoc-sandbox-config"
	var saved store.AdhocSandboxConfig
	h.call(http.MethodPut, path, adhocSandboxConfigWrite{YAML: "network: {}\n"}, http.StatusOK, &saved)
	for _, tc := range []struct {
		name, yaml string
	}{
		{"build", "build: {}\n"},
		{"host.expose", "host:\n  expose: []\n"},
		{"env.files", "env:\n  files: []\n"},
		{"secrets.sources", "secrets:\n  sources: {}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var problem auth.Problem
			h.call(http.MethodPut, path, adhocSandboxConfigWrite{YAML: tc.yaml, Generation: saved.Generation}, http.StatusBadRequest, &problem)
			if !strings.Contains(problem.Error, tc.name) {
				t.Fatalf("error = %q; want refused key %s", problem.Error, tc.name)
			}
		})
	}
	for _, tc := range []struct {
		name, method, suffix, body string
	}{
		{"missing generation", http.MethodPut, "", `{"yaml":"network: {}"}`},
		{"negative generation", http.MethodPut, "", `{"yaml":"network: {}","generation":-1}`},
		{"empty yaml", http.MethodPut, "", `{"yaml":"","generation":0}`},
		{"invalid yaml", http.MethodPut, "", `{"yaml":"network: [broken","generation":0}`},
		{"invalid key", http.MethodPut, "", `{"yaml":"unknown: true","generation":0}`},
		{"dockerfile", http.MethodPut, "", `{"yaml":"network: {}","generation":0,"dockerfile":"FROM alpine"}`},
		{"empty dockerfile", http.MethodPut, "", `{"yaml":"network: {}","generation":0,"dockerfile":""}`},
		{"dockerfile enabled", http.MethodPut, "", `{"yaml":"network: {}","generation":0,"dockerfileEnabled":true}`},
		{"dockerfile disabled", http.MethodPut, "", `{"yaml":"network: {}","generation":0,"dockerfileEnabled":false}`},
		{"dockerfile null", http.MethodPut, "", `{"yaml":"network: {}","generation":0,"dockerfile":null}`},
		{"empty delete", http.MethodDelete, "", `{}`},
		{"negative delete", http.MethodDelete, "", `{"generation":-1}`},
		{"empty hosts", http.MethodPut, "/allow", `{"hosts":[]}`},
		{"invalid host", http.MethodPut, "/allow", `{"hosts":["https://example.com"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.call(tc.method, path+tc.suffix, json.RawMessage(tc.body), http.StatusBadRequest, nil)
		})
	}
	var loaded store.AdhocSandboxConfig
	h.call(http.MethodGet, path, nil, http.StatusOK, &loaded)
	if loaded != saved {
		t.Fatalf("invalid write changed config: %+v; want %+v", loaded, saved)
	}
}

func TestAdhocSandboxConfigAPIEscapedDocumentBounds(t *testing.T) {
	t.Parallel()
	h := newHub(t, "")
	const path = "/api/adhoc-sandbox-config"
	// JSON escaping expands valid YAML well beyond the ordinary request body limit.
	cfg := adhocSandboxConfigWrite{YAML: "#" + strings.Repeat("\t", store.MaxProjectConfigDocumentBytes-2) + "\n"}
	var saved store.AdhocSandboxConfig
	h.call(http.MethodPut, path, cfg, http.StatusOK, &saved)
	if !saved.Present || saved.YAML != cfg.YAML {
		t.Fatalf("escaped YAML did not round-trip: %+v", saved)
	}
	cfg.Generation, cfg.YAML = saved.Generation, cfg.YAML+"\n"
	h.call(http.MethodPut, path, cfg, http.StatusBadRequest, nil)
}
