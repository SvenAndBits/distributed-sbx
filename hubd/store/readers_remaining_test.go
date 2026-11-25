package store

import (
	"context"
	"testing"
	"time"
)

func TestRemainingReadsDoNotWaitForWriter(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	ctx := t.Context()
	node := enrol(t, s, "remaining-readers").Node.ID
	for _, topic := range []string{"top_remaining_a", "top_remaining_b"} {
		createUserTopic(t, s, node, topic)
	}
	project := testProject(t, s, "acme/remaining-readers")
	if err := s.ChangeNetworkSilence(ctx, "reader.example.com", false); err != nil {
		t.Fatal(err)
	}
	settings, err := s.SSHSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings = importSSH(t, s, settings.Revision, sshTestMaterial(t))
	created, err := s.CreateTopicLifecycle(ctx, Topic{
		ID: "top_remaining_sandbox", NodeID: node, Name: "sandbox",
		ProjectID: project, Repo: "acme/remaining-readers", Dir: "/work/remaining", NameSource: NameUser,
	}, "op_remaining", ExecutionProfile{})
	if err != nil {
		t.Fatal(err)
	}
	configuration, err := s.ReconcileConfiguration(ctx, configurationFixture(), func(map[string]string) error { return nil })
	if err != nil || configuration == nil {
		t.Fatalf("configuration fixture = %+v, %v", configuration, err)
	}

	// A real write holds the only writer connection and an uncommitted WAL change.
	// Each subtest must read the committed rows before this transaction ends.
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := tx.ExecContext(ctx, "UPDATE topics SET name='uncommitted' WHERE id='top_remaining_b'"); err != nil {
		t.Fatal(err)
	}
	if got := s.writer.Stats().InUse; got != 1 {
		t.Fatalf("writer connections in use = %d, want 1", got)
	}
	for _, check := range []struct {
		name string
		read func(*testing.T, context.Context)
	}{
		{"network silence", func(t *testing.T, ctx context.Context) {
			rules, err := s.GlobalNetworkSilence(ctx)
			if err != nil || len(rules) != 1 || rules[0] != "reader.example.com:443" {
				t.Fatalf("rules = %+v, %v", rules, err)
			}
		}},
		{"SSH settings snapshot", func(t *testing.T, ctx context.Context) {
			snapshot, err := s.SSHSettings(ctx)
			if err != nil || snapshot.Revision != settings.Revision || len(snapshot.Keys) != 1 || snapshot.Keys[0].ID != settings.Keys[0].ID {
				t.Fatalf("SSH settings = %+v, %v", snapshot, err)
			}
		}},
		{"lifecycle snapshot", func(t *testing.T, ctx context.Context) {
			snapshot, found, err := s.Lifecycle(ctx, created.TopicID)
			if err != nil || !found || snapshot.Op == nil || snapshot.Op.ID != "op_remaining" {
				t.Fatalf("lifecycle = %+v, %v, %v", snapshot, found, err)
			}
		}},
		{"configuration helper", func(t *testing.T, ctx context.Context) {
			status, err := s.Configuration(ctx)
			if err != nil || status == nil || status.Revision != configuration.Revision {
				t.Fatalf("configuration = %+v, %v", status, err)
			}
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			check.read(t, ctx)
		})
	}
}
