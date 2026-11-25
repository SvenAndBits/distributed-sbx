package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/protocol"
)

func TestProjectConfigWritesFenceDeletionAndPreserveAllowComments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub, _ := open(t)
	if _, err := hub.PutProjectConfig(ctx, -1, ProjectConfig{YAML: "network: {}\n"}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("unknown project: %v", err)
	}
	project := testProject(t, hub, "acme/app")
	if _, err := hub.SetProjectFavorite(ctx, project); err != nil {
		t.Fatal(err)
	}
	first, err := hub.PutProjectConfig(ctx, project, ProjectConfig{YAML: "# keep this comment\nnetwork:\n  allow: [example.com]\n"})
	if err != nil || !first.Present || first.Generation == 0 {
		t.Fatalf("first config = %+v, %v", first, err)
	}
	if _, err := hub.PutProjectConfig(ctx, project, ProjectConfig{YAML: "network: {}\n"}); !errors.Is(err, ErrProjectConfigConflict) {
		t.Fatalf("stale update: %v", err)
	}
	added, err := hub.AppendProjectAllow(ctx, project, []string{"example.com:443", "new.example.com"})
	if err != nil || !strings.Contains(added.YAML, "# keep this comment") || strings.Count(added.YAML, "example.com") != 2 {
		t.Fatalf("appended = %+v, %v", added, err)
	}
	if _, err := hub.DeleteProjectConfig(ctx, project, first.Generation); !errors.Is(err, ErrProjectConfigConflict) {
		t.Fatalf("stale deletion: %v", err)
	}
	deleted, err := hub.DeleteProjectConfig(ctx, project, added.Generation)
	if err != nil || deleted.Present || deleted.Generation <= added.Generation {
		t.Fatalf("deleted = %+v, %v", deleted, err)
	}
	if _, err := hub.PutProjectConfig(ctx, project, ProjectConfig{YAML: "network: {}\n"}); !errors.Is(err, ErrProjectConfigConflict) {
		t.Fatalf("stale recreation: %v", err)
	}
	if _, err := hub.PutProjectConfig(ctx, project, ProjectConfig{YAML: "network: {}\n", Generation: deleted.Generation}); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if err := hub.ClearProjectFavorite(ctx, project); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.writer.ExecContext(ctx, "DELETE FROM projects WHERE id = ?", project); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := hub.writer.QueryRowContext(ctx, "SELECT count(*) FROM project_configs").Scan(&count); err != nil || count != 0 {
		t.Fatalf("cascade left %d configs: %v", count, err)
	}
}

func TestProjectConfigDisabledDraftDoesNotWarnSandboxHealth(t *testing.T) {
	s, _ := open(t)
	ready := storageReady(t, s, "draft-health")
	project := testProject(t, s, "acme/api")
	bundle, err := s.PutProjectConfig(t.Context(), project, ProjectConfig{YAML: "network: {}", Dockerfile: "FROM alpine"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTopicNetworkApplied(t.Context(), ready.TopicID, protocol.TopicNetworkApplied{TopicID: ready.TopicID, EnvironmentGeneration: ready.Generation, FleetAllow: []string{}, Generation: bundle.Generation, AppliedAt: time.Now().UTC(), Allow: []string{}}); err != nil {
		t.Fatal(err)
	}
	assertPending := func(want bool) {
		t.Helper()
		facts, err := s.SandboxHealthFacts(t.Context(), nil)
		if err != nil || facts[ready.TopicID].ConfigPending != want {
			t.Fatalf("pending = %v, want %v, error %v", facts[ready.TopicID].ConfigPending, want, err)
		}
	}
	assertPending(false)
	bundle.Dockerfile = "FROM debian"
	bundle, err = s.PutProjectConfig(t.Context(), project, bundle)
	if err != nil {
		t.Fatal(err)
	}
	assertPending(false)
	bundle.YAML = "network: {allow: [new.example.com]}"
	if _, err := s.PutProjectConfig(t.Context(), project, bundle); err != nil {
		t.Fatal(err)
	}
	assertPending(true)
}

func TestProjectConfigBundleDraftRevisionAndAllowRetention(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	project := testProject(t, s, "acme/bundle")
	if _, err := s.SetProjectFavorite(ctx, project); err != nil {
		t.Fatal(err)
	}
	first, err := s.PutProjectConfig(ctx, project, ProjectConfig{YAML: "build: {dockerfile: build/Recipe}\nharnesses: [claude-code]\n", Dockerfile: "FROM alpine\n"})
	if err != nil {
		t.Fatal(err)
	}
	readRuntime := func() int64 {
		t.Helper()
		var value int64
		if err := s.writer.QueryRowContext(ctx, "SELECT runtime_changed_at FROM project_configs").Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	initialRuntime := readRuntime()
	noop, err := s.PutProjectConfig(ctx, project, first)
	if err != nil || noop != first {
		t.Fatalf("no-op = %+v, %v", noop, err)
	}
	draft := first
	draft.Dockerfile = "FROM debian\n"
	draft, err = s.PutProjectConfig(ctx, project, draft)
	if err != nil || draft.Generation <= first.Generation || readRuntime() != initialRuntime {
		t.Fatalf("draft = %+v, %v", draft, err)
	}
	if _, err := s.PutProjectConfig(ctx, project, first); !errors.Is(err, ErrProjectConfigConflict) {
		t.Fatalf("stale bundle = %v", err)
	}
	draft.DockerfileEnabled = true
	enabled, err := s.PutProjectConfig(ctx, project, draft)
	if err != nil || readRuntime() != enabled.Generation {
		t.Fatalf("enabled = %+v, %v", enabled, err)
	}
	allowed, err := s.AppendProjectAllow(ctx, project, []string{"api.example.com"})
	if err != nil || allowed.Dockerfile != enabled.Dockerfile || !allowed.DockerfileEnabled {
		t.Fatalf("allow lost bundle = %+v, %v", allowed, err)
	}
	deleted, err := s.DeleteProjectConfig(ctx, project, allowed.Generation)
	if err != nil || deleted.Dockerfile != "" || deleted.DockerfileEnabled || deleted.Present {
		t.Fatalf("delete = %+v, %v", deleted, err)
	}
}

func TestProjectConfigCompanionValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, yaml, recipe string
		enabled, valid     bool
	}{
		{"partial", "build: {args: {VERSION: one}}", "draft", false, true},
		{"custom path", "build: {dockerfile: build/Recipe}\nharnesses: [claude-code]", "FROM alpine", true, true},
		{"missing path", "harnesses: [claude-code]", "FROM alpine", true, false},
		{"blank path", "build: {dockerfile: ' '}\nharnesses: [claude-code]", "FROM alpine", true, false},
		{"missing harness", "build: {dockerfile: Dockerfile}", "FROM alpine", true, false},
		{"invalid harness", "build: {dockerfile: Dockerfile}\nharnesses: [unknown]", "FROM alpine", true, false},
		{"invalid path", "build: {dockerfile: ../Dockerfile}\nharnesses: [claude-code]", "FROM alpine", true, false},
		{"empty recipe", "build: {dockerfile: Dockerfile}\nharnesses: [claude-code]", " \n", true, false},
		{"recipe limit", "network: {}", strings.Repeat("a", MaxProjectConfigDocumentBytes+1), false, false},
		{"yaml limit", strings.Repeat("#", MaxProjectConfigDocumentBytes+1), "", false, false},
		{"utf8", "network: {}", string([]byte{255}), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateProjectConfig(ProjectConfig{YAML: tc.yaml, Dockerfile: tc.recipe, DockerfileEnabled: tc.enabled})
			if (err == nil) != tc.valid {
				t.Fatalf("validation = %v, valid %v", err, tc.valid)
			}
		})
	}
}
