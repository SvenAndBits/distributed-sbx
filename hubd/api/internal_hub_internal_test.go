package api

import (
	"context"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// internalHub is an API on a real store with a topic on each of two nodes,
// tpc_mine on mine.
type internalHub struct {
	api  *API
	mine string
}

func newInternalHub(t *testing.T) internalHub {
	t.Helper()
	ctx := t.Context()
	db := storetest.Open(t, storetest.WithCipher(internalTestCipher(t)))
	ids := map[string]string{}
	for _, name := range []string{"mine", "theirs"} {
		token, err := db.CreateEnrollmentToken(ctx, store.TokenGrant{})
		if err != nil {
			t.Fatal(err)
		}
		enrolled, err := db.Enroll(ctx, token.Token, protocol.EnrollRequest{Name: name, Platform: "linux", Version: "test"})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = enrolled.Node.ID
		if _, err := createTestTopic(ctx, db, store.Topic{
			ID: "tpc_" + name, NodeID: enrolled.Node.ID, Name: name, Dir: "/srv/" + name,
			NameSource: store.NameUser, CreatedAt: store.Stamp(time.Now()),
		}); err != nil {
			t.Fatal(err)
		}
	}

	return internalHub{api: &API{Store: db}, mine: ids["mine"]}
}

// createTestTopic records a topic the way every topic is recorded — with its
// lifecycle and initial prepare operation — and answers the stored row.
func createTestTopic(ctx context.Context, s *store.Store, topic store.Topic) (store.Topic, error) {
	created, err := s.CreateTopicLifecycle(ctx, topic, store.NewID("opn"), store.ExecutionProfile{})
	if err != nil {
		return store.Topic{}, err
	}
	found, _, err := s.FindTopic(ctx, created.TopicID)
	return found, err
}
