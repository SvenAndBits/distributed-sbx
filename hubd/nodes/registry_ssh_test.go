package nodes

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

func TestConnectionReplacementSerializesWithPendingSSHAcknowledgmentCommit(t *testing.T) {
	t.Parallel()
	const timeout = 10 * time.Second
	ctx := t.Context()
	hubDB := storetest.New(t)
	db := hubDB.Open(t)
	if _, err := db.CreateTopicLifecycle(ctx, store.Topic{ID: "topic", NodeID: "node", Name: "test", Repo: "owner/repo", Dir: "/work"}, "op", store.ExecutionProfile{}); err != nil {
		t.Fatal(err)
	}
	pending, err := db.TopicSSHState(ctx, "topic")
	if err != nil || pending.Pending == nil || pending.Applied != nil {
		t.Fatalf("test requires genuinely pending state: %+v %v", pending, err)
	}
	binding := pending.Pending.Binding
	binding.BootID = "old-boot"
	registry := NewRegistry()
	t.Cleanup(registry.CloseAll)
	oldListener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	registry.Connect(store.Node{ID: "node"}, oldListener, "token", "old-instance")
	old, ok := registry.Get("node")
	if !ok {
		t.Fatal("old instance was not registered")
	}
	newListener, err := tunnel.Listen(ctx, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = newListener.Close() })
	// Hold a real SQLite writer lock so the acknowledgment cannot yet commit.
	other := hubDB.Raw(t)
	transaction, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, "UPDATE topic_ssh SET access_epoch = access_epoch WHERE topic_id = 'topic'"); err != nil {
		t.Fatal(err)
	}
	guarded, committed := make(chan struct{}), make(chan struct{})
	acknowledged := make(chan error, 1)
	go func() {
		current, err := registry.WithConnection(ctx, old, func(ctx context.Context) error {
			close(guarded)
			_, err := db.AcknowledgeTopicSSH(ctx, "node", "topic", binding)
			if err != nil {
				return fmt.Errorf("acknowledge under connection guard: %w", err)
			}
			close(committed)
			return nil
		})
		if !current {
			t.Error("old connection disappeared before its guarded operation")
		}
		acknowledged <- err
	}()
	select {
	case <-guarded:
	case <-time.After(timeout):
		t.Fatal("acknowledgment did not acquire connection guard")
	}
	// This is the very lock registry replacement takes, tested without a sleep.
	if registry.mu.TryLock() {
		registry.mu.Unlock()
		t.Fatal("pending SQLite commit was not protected against registry replacement")
	}
	replacing, replaced := make(chan struct{}), make(chan struct{})
	go func() {
		close(replacing)
		registry.Connect(old.Record, newListener, "new-token", "new-instance")
		select {
		case <-committed:
		default:
			t.Error("connection replacement crossed the acknowledgment commit")
		}
		close(replaced)
	}()
	<-replacing
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-acknowledged:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(timeout):
		t.Fatal("acknowledgment did not commit")
	}
	select {
	case <-replaced:
	case <-time.After(timeout):
		t.Fatal("replacement did not finish")
	}
	applied, err := db.TopicSSHState(ctx, "topic")
	if err != nil || applied.Pending != nil || applied.Applied == nil || applied.Applied.Binding != binding {
		t.Fatalf("committed application: %+v %v", applied, err)
	}
	called := false
	current, err := registry.WithConnection(ctx, old, func(ctx context.Context) error {
		called = true
		_, err := db.AcknowledgeTopicSSH(ctx, "node", "topic", sshkeys.Binding{})
		if err != nil {
			return fmt.Errorf("unexpected stale acknowledgment: %w", err)
		}
		return nil
	})
	if current || called || err != nil {
		t.Fatalf("superseded connection entered a store transition: %v %v %v", current, called, err)
	}
	after, err := db.TopicSSHState(ctx, "topic")
	if err != nil || !reflect.DeepEqual(applied, after) {
		t.Fatal("rejected old acknowledgment changed application state")
	}
}
