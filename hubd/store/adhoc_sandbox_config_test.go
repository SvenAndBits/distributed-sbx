package store

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
)

func TestAdhocSandboxConfigRoundTrip(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	// A fixed clock proves that writes in one tick still advance generations.
	s.now = func() time.Time { return time.UnixMilli(1000) }
	absent, err := s.AdhocSandboxConfig(ctx)
	if err != nil || absent != (AdhocSandboxConfig{}) {
		t.Fatalf("unsaved = %+v, %v", absent, err)
	}
	deleted, err := s.DeleteAdhocSandboxConfig(ctx, 0)
	if err != nil || deleted != absent {
		t.Fatalf("delete unsaved = %+v, %v", deleted, err)
	}
	first, err := s.PutAdhocSandboxConfig(ctx, AdhocSandboxConfig{YAML: "# retain this comment\nnetwork:\n  allow: [example.com]\nsetup: [echo ready]\n"})
	if err != nil || !first.Present || first.Generation != 1000 {
		t.Fatalf("put = %+v, %v", first, err)
	}
	assertStored := func(want AdhocSandboxConfig) {
		t.Helper()
		got, err := s.AdhocSandboxConfig(ctx)
		if err != nil || got != want {
			t.Fatalf("get = %+v, %v; want %+v", got, err, want)
		}
		var runtime int64
		if err := s.writer.QueryRowContext(ctx, "SELECT runtime_changed_at FROM adhoc_sandbox_config WHERE id = 1").Scan(&runtime); err != nil || runtime != want.Generation {
			t.Fatalf("runtime revision = %d, %v; want %d", runtime, err, want.Generation)
		}
	}
	assertStored(first)
	noop, err := s.PutAdhocSandboxConfig(ctx, first)
	if err != nil || noop != first {
		t.Fatalf("no-op = %+v, %v", noop, err)
	}
	if _, err := s.PutAdhocSandboxConfig(ctx, AdhocSandboxConfig{YAML: "network: {}"}); !errors.Is(err, ErrAdhocSandboxConfigConflict) {
		t.Fatalf("stale put = %v", err)
	}
	allowed, err := s.AppendAdhocSandboxAllow(ctx, []string{"example.com:443", "new.example.com"})
	if err != nil || allowed.Generation <= first.Generation || !strings.Contains(allowed.YAML, "# retain this comment") || !strings.Contains(allowed.YAML, "echo ready") || strings.Count(allowed.YAML, "example.com") != 2 {
		t.Fatalf("allow = %+v, %v", allowed, err)
	}
	assertStored(allowed)
	noop, err = s.AppendAdhocSandboxAllow(ctx, []string{"new.example.com"})
	if err != nil || noop != allowed {
		t.Fatalf("repeated allow = %+v, %v", noop, err)
	}
	if _, err := s.DeleteAdhocSandboxConfig(ctx, first.Generation); !errors.Is(err, ErrAdhocSandboxConfigConflict) {
		t.Fatalf("stale delete = %v", err)
	}
	deleted, err = s.DeleteAdhocSandboxConfig(ctx, allowed.Generation)
	if err != nil || deleted.Present || deleted.YAML != "" || deleted.Generation <= allowed.Generation {
		t.Fatalf("delete = %+v, %v", deleted, err)
	}
	assertStored(deleted)
	if _, err := s.PutAdhocSandboxConfig(ctx, AdhocSandboxConfig{YAML: "network: {}"}); !errors.Is(err, ErrAdhocSandboxConfigConflict) {
		t.Fatalf("stale recreation = %v", err)
	}
	recreated, err := s.PutAdhocSandboxConfig(ctx, AdhocSandboxConfig{YAML: "network: {}", Generation: deleted.Generation})
	if err != nil || !recreated.Present || recreated.Generation <= deleted.Generation {
		t.Fatalf("recreation = %+v, %v", recreated, err)
	}
	assertStored(recreated)
}

func TestAdhocSandboxConfigValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, document, key string }{
		{"build", "build: {dockerfile: Dockerfile}", "build"},
		{"empty build", "build: {}", "build"},
		{"null build", "build: null", "build"},
		{"host expose", "host: {expose: [README.md]}", "host.expose"},
		{"empty expose", "host: {expose: []}", "host.expose"},
		{"env files", "env: {files: [{path: .env}]}", "env.files"},
		{"empty files", "env: {files: []}", "env.files"},
		{"secret sources", "secrets: {sources: [.env]}", "secrets.sources"},
		{"null sources", "secrets: {sources: null}", "secrets.sources"},
		{"merged key", "env: {<<: {files: []}}", "env.files"},
		{"computed image", `image: {$concat: ["example.org/admin:", "v1"]}
harnesses: [opencode]`, "image"},
		{"checkout image", `image: {$hashFiles: {files: [Dockerfile]}}
harnesses: [opencode]`, "image"},
		{"empty", "", "empty"},
		{"unknown", "unknown: true", "unknown"},
		{"invalid YAML", "network: [", "YAML"},
		{"invalid host", "network: {allow: ['https://example.com']}", "allow"},
		{"size", strings.Repeat("#", MaxProjectConfigDocumentBytes+1), "bytes"},
		{"encoding", string([]byte{255}), "UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			_, err := s.PutAdhocSandboxConfig(t.Context(), AdhocSandboxConfig{YAML: tc.document})
			if !errors.Is(err, ErrInvalidAdhocSandboxConfig) || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("put = %v; want invalid config naming %q", err, tc.key)
			}
			got, err := s.AdhocSandboxConfig(t.Context())
			if err != nil || got != (AdhocSandboxConfig{}) {
				t.Fatalf("invalid write persisted = %+v, %v", got, err)
			}
		})
	}
	for _, document := range []string{"{}", "network: {allow: [example.com], silence: [quiet.example.com]}", "env: {vars: {MODE: admin}}\nsetup: [echo ready]\ncpus: 2\nmemory: 2048", "image: example.org/admin:v1\nharnesses: [opencode]", "image: {$const: 'example.org/admin:v1'}\nharnesses: [opencode]"} {
		if err := ValidateAdhocSandboxConfig(AdhocSandboxConfig{YAML: document}); err != nil {
			t.Errorf("valid config %q: %v", document, err)
		}
	}
}

func TestAdhocSandboxConfigConcurrentAllow(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	if _, err := s.AppendAdhocSandboxAllow(ctx, []string{"https://invalid.example.com"}); !errors.Is(err, ErrInvalidAdhocSandboxConfig) {
		t.Fatalf("invalid allow = %v", err)
	}
	const writers = 8
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			if _, err := s.AppendAdhocSandboxAllow(ctx, []string{fmt.Sprintf("host-%d.example.com", i)}); err != nil {
				t.Errorf("append: %v", err)
			}
		})
	}
	wg.Wait()
	got, err := s.AdhocSandboxConfig(ctx)
	if err != nil || !got.Present {
		t.Fatalf("get = %+v, %v", got, err)
	}
	cfg, err := sandbox.Merge(nil, []byte(got.YAML))
	if err != nil || len(cfg.Network.Allow) != writers {
		t.Fatalf("allowed = %+v, %v", cfg, err)
	}
}

func TestAdhocSandboxConfigAllowFromDefaults(t *testing.T) {
	t.Parallel()
	for _, document := range []string{"", "# defaults\n", "null", "network: null", "network: {allow: null}"} {
		t.Run(document, func(t *testing.T) {
			s, _ := open(t)
			if document != "" {
				if _, err := s.PutAdhocSandboxConfig(t.Context(), AdhocSandboxConfig{YAML: document}); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.AppendAdhocSandboxAllow(t.Context(), []string{"example.com"})
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := sandbox.Merge(nil, []byte(got.YAML))
			if err != nil || len(cfg.Network.Allow) != 1 || cfg.Network.Allow[0] != "example.com" {
				t.Fatalf("allowed = %+v, %v", cfg, err)
			}
		})
	}
}
