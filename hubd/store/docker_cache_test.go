package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestDockerCacheAdHocDeletionDoesNotRetainCacheContext(t *testing.T) {
	s, _ := open(t)
	node := enrol(t, s, "ad-hoc node").Node.ID
	if _, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: "sandbox", NodeID: node}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	if deleted, err := s.ForgetTopic(t.Context(), "sandbox", node); err != nil || !deleted {
		t.Fatalf("delete ad-hoc topic: %v %v", deleted, err)
	}
	errands, err := s.Forget(t.Context(), "sandbox")
	if err != nil || errands.GoldenContext != nil {
		t.Fatalf("ad-hoc topic retained project cache inputs: %+v %v", errands.GoldenContext, err)
	}
}

func TestDockerCacheHookUsesStoredDeclarationsAndRetainedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, hub, file    string
		otherNode, deleted bool
		report             *protocol.DockerCacheReport
		want               bool
	}{
		{name: "no declaration"},
		{name: "hub images", hub: "docker: {cache: {images: [redis:7]}}", want: true},
		{name: "hub compose", hub: "docker: {cache: {compose: [{file: compose.yaml}]}}", want: true},
		{name: "exclusions only", hub: "docker: {cache: {exclude: ['private/']}}"},
		{name: "applied checkout", file: "docker: {cache: {images: [redis:7]}}", want: true},
		{name: "applied compose", file: "docker: {cache: {compose: [{file: compose.yaml}]}}", want: true},
		{name: "whole key override after removal", file: "docker: {cache: {images: [redis:7]}}", hub: "docker: {cache: {images: []}}", report: &protocol.DockerCacheReport{State: "current"}},
		{name: "removed declaration without report", file: "docker: {cache: {images: [redis:7]}}", hub: "docker: {cache: {images: []}}", want: true},
		{name: "unrelated hub key", file: "docker: {cache: {images: [redis:7]}}", hub: "network: {}", want: true},
		{name: "other node", file: "docker: {cache: {images: [redis:7]}}", otherNode: true},
		{name: "retained disk after removal", hub: "docker: {cache: {images: []}}", report: &protocol.DockerCacheReport{State: "current", GoldenID: "disk-1"}, want: true},
		{name: "pending build", report: &protocol.DockerCacheReport{State: "building"}, want: true},
		{name: "completed empty cache", report: &protocol.DockerCacheReport{State: "current"}},
		{name: "last topic cached inputs", file: "docker: {cache: {images: [redis:7]}}", deleted: true, want: true},
		{name: "deleted topic without cache", file: "network: {}", deleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			node := enrol(t, s, "cache node").Node.ID
			project := testProject(t, s, "acme/cache")
			if tc.hub != "" {
				if _, err := s.PutProjectConfig(t.Context(), project, ProjectConfig{YAML: tc.hub}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.file != "" {
				topicNode := node
				if tc.otherNode {
					topicNode = enrol(t, s, "other node").Node.ID
				}
				if _, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: "topic", NodeID: topicNode, ProjectID: project, Dir: "/work/cache"}, "prepare", ExecutionProfile{}); err != nil {
					t.Fatal(err)
				}
				// The predicate reads an applied stamp; promotion itself is covered
				// by the lifecycle tests and needs no VM in this read-only test.
				data, err := json.Marshal(AppliedSandboxConfig{Stamp: &protocol.EffectiveSandboxConfig{YAML: []byte(tc.file)}, ResourceGeneration: 1})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.writer.ExecContext(t.Context(), `UPDATE topic_lifecycles SET applied_sandbox_config=? WHERE topic_id='topic'`, string(data)); err != nil {
					t.Fatal(err)
				}
				if tc.deleted {
					if gone, err := s.ForgetTopic(t.Context(), "topic", topicNode); err != nil || !gone {
						t.Fatalf("delete last topic: %v %v", gone, err)
					}
				}
			}
			if tc.report != nil {
				report := *tc.report
				report.Project = project
				report.Node = node
				if err := s.PutDockerCacheReport(t.Context(), report); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.HasDockerCacheDeclaration(t.Context(), project, node)
			if err != nil || got != tc.want {
				t.Fatalf("cache hook eligibility = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestAutomaticCacheHooksRequireDeclarationOrRetainedDisk(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	node := enrol(t, s, "cache node").Node.ID
	other := enrol(t, s, "other node").Node.ID
	project := testProject(t, s, "acme/cache")
	check := func(node string, want bool) {
		t.Helper()
		got, err := s.HasDockerCacheDeclaration(ctx, project, node)
		if err != nil || got != want {
			t.Fatalf("cache hook on %s = %v, want %v: %v", node, got, want, err)
		}
	}
	check(node, false)
	hub, err := s.PutProjectConfig(ctx, project, ProjectConfig{YAML: "docker:\n  cache:\n    images: [redis:7]\n"})
	if err != nil {
		t.Fatal(err)
	}
	check(node, true)
	if _, err := s.PutProjectConfig(ctx, project, ProjectConfig{YAML: "network: {}\n", Generation: hub.Generation}); err != nil {
		t.Fatal(err)
	}
	check(node, false)
	if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: "checkout-cache", NodeID: node, ProjectID: project, Dir: "/work/cache"}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	makeReady(t, s, "checkout-cache", "prepare")
	applied := AppliedSandboxConfig{Stamp: &protocol.EffectiveSandboxConfig{YAML: []byte("docker:\n  cache:\n    compose: [{file: compose.yaml}]\n")}, OperationID: "prepare", ResourceGeneration: 1, BuildKnown: true}
	raw, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, "UPDATE topic_lifecycles SET applied_sandbox_config=? WHERE topic_id='checkout-cache'", string(raw)); err != nil {
		t.Fatal(err)
	}
	check(node, true)
	check(other, false)
	if _, err := s.ForgetTopic(ctx, "checkout-cache", node); err != nil {
		t.Fatal(err)
	}
	errands, err := s.UnfinishedForgets(ctx)
	if err != nil || len(errands) != 1 || errands[0].GoldenContext == nil || errands[0].GoldenContext.AppliedConfig == "" {
		t.Fatalf("last-topic cleanup lost declaration: %+v: %v", errands, err)
	}
	var retained AppliedSandboxConfig
	if err := json.Unmarshal([]byte(errands[0].GoldenContext.AppliedConfig), &retained); err != nil || !reflect.DeepEqual(retained, applied) {
		t.Fatalf("last-topic cleanup changed applied declaration: %+v: %v", retained, err)
	}
	check(node, true)
	if err := s.SettleForget(ctx, "checkout-cache"); err != nil {
		t.Fatal(err)
	}
	check(node, false)
	if err := s.PutDockerCacheReport(ctx, protocol.DockerCacheReport{Project: project, Node: node, GoldenID: "retained", State: "current"}); err != nil {
		t.Fatal(err)
	}
	check(node, true)
	check(other, false)
}

func TestDockerCacheReportAndDeletedTopicInputsRoundTrip(t *testing.T) {
	s, _ := open(t)
	ctx := t.Context()
	node := enrol(t, s, "cache node").Node.ID
	project := testProject(t, s, "acme/cache")
	at := time.Now().UTC()
	want := protocol.DockerCacheReport{Project: project, Node: node, GoldenID: "disk-1", Refs: []string{"redis:7"}, BuiltAt: &at, SizeBytes: 1 << 20, AllocatedBytes: 4096, State: "current", Skipped: []string{}}
	if err := s.PutDockerCacheReport(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.DockerCacheReports(ctx, project)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("reports = %+v, %v", got, err)
	}
	if _, err := s.CreateTopicLifecycle(ctx, Topic{ID: "cache-topic", NodeID: node, ProjectID: project, Dir: "/work/cache", ImageTag: "test"}, "prepare", ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	ready := makeReady(t, s, "cache-topic", "prepare")
	if _, err := s.writer.ExecContext(ctx, `UPDATE topic_lifecycles SET digest='sha256:ready', image='registry.example/vm:1' WHERE topic_id='cache-topic'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		claimed, err := s.ClaimGoldenCheck(ctx, "cache-topic", ready.Op.ID)
		if err != nil || claimed != (i == 0) {
			t.Fatalf("claim %d = %v %v", i, claimed, err)
		}
	}
	image, err := s.GoldenImage(ctx, project, node)
	if err != nil || image.Digest != "sha256:ready" || image.DeclaredImage != "registry.example/vm:1" {
		t.Fatalf("image = %+v %v", image, err)
	}
	if gone, err := s.ForgetTopic(ctx, "cache-topic", node); err != nil || !gone {
		t.Fatalf("forget = %v %v", gone, err)
	}
	errands, err := s.UnfinishedForgets(ctx)
	if err != nil || len(errands) != 1 {
		t.Fatalf("deletion backlog = %v %v", errands, err)
	}
	inputs := errands[0].GoldenContext
	if inputs == nil || inputs.ProjectID != project || inputs.Dir != "/work/cache" || inputs.Image != image {
		t.Fatalf("lost last-topic inputs: %+v", inputs)
	}
	got, err = s.DockerCacheReports(ctx, project)
	if err != nil || len(got) != 1 {
		t.Fatalf("topic deletion removed project cache: %+v %v", got, err)
	}
}

func TestDockerCacheDeletionRetainsLatestUsableProjectImage(t *testing.T) {
	s, _ := open(t)
	node := enrol(t, s, "cache node").Node.ID
	project := testProject(t, s, "acme/cache")
	for _, id := range []string{"ready", "failed"} {
		if _, err := s.CreateTopicLifecycle(t.Context(), Topic{ID: id, NodeID: node, ProjectID: project, Dir: "/work/cache"}, "prepare-"+id, ExecutionProfile{}); err != nil {
			t.Fatal(err)
		}
		if id == "ready" {
			makeReady(t, s, id, "prepare-ready")
		}
	}
	if _, err := s.ForgetTopic(t.Context(), "failed", node); err != nil {
		t.Fatal(err)
	}
	errands, err := s.UnfinishedForgets(t.Context())
	if err != nil || len(errands) != 1 || errands[0].GoldenContext == nil || errands[0].GoldenContext.Image.Digest != "sha256:abc" {
		t.Fatalf("failed-topic deletion lost cached project image: %+v %v", errands, err)
	}
}
