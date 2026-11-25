package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestHotReadsCompleteWhileWriterIsHeld(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	node := enrol(t, s, "hot-reader-node").Node.ID
	const topicID = "top_hot_readers"
	createUserTopic(t, s, node, topicID)
	topic, found, err := s.FindTopic(t.Context(), topicID)
	if err != nil || !found {
		t.Fatalf("seed topic = %+v, %v, %v", topic, found, err)
	}

	ready := make(chan error, 1)
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		tx, err := s.writer.BeginTx(t.Context(), nil)
		if err != nil {
			ready <- err
			done <- err
			return
		}
		_, err = tx.ExecContext(t.Context(), "UPDATE topics SET name = ? WHERE id = ?", "uncommitted name", topicID)
		ready <- err
		<-release
		done <- errors.Join(err, tx.Rollback())
	}()
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if err := <-ready; err != nil {
		t.Fatal(err)
	}
	if got := s.writer.Stats().InUse; got != 1 {
		t.Fatalf("writer connections in use = %d, want 1", got)
	}

	// The writer is released only after every read has returned. A bounded
	// context makes a read accidentally using the writer fail instead of hang.
	for _, test := range []struct {
		name string
		read func(context.Context) error
	}{
		{"topics", func(ctx context.Context) error {
			topics, err := s.Topics(ctx)
			if err != nil {
				return err
			}
			if len(topics) != 1 || topics[0].ID != topicID || topics[0].Name != topic.Name {
				return fmt.Errorf("topics = %+v, want committed topic %+v", topics, topic)
			}
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := test.read(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
