package hublink_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// What a link publishes about itself, against a hub that is not there.
//
// A real failed dial rather than a stubbed one: the whole value of this state
// is that it carries the daemon's own sentence about why it cannot connect, and
// a sentence this test wrote would prove nothing about the sentence an operator
// sees. Port 1 on loopback is the cheapest thing on a machine that reliably
// refuses.
func TestALinkThatCannotReachItsHubSaysWhy(t *testing.T) {
	link := &hublink.Link{
		Hub:            "ws://127.0.0.1:1/enroll",
		Target:         "127.0.0.1:29777",
		Token:          "enr_whatever",
		CredentialPath: t.TempDir() + "/credentials.json",
		Describe:       protocol.EnrollRequest{Name: "test"},
		RetryDelay:     time.Millisecond,
		RetryMax:       time.Millisecond,
	}

	// Before anything has been tried, the link says nothing rather than
	// claiming a state — which is what tells "just started" from "down".
	if before := link.Connection(); before.Connected || before.Attempts != 0 || before.LastError != "" {
		t.Errorf("a link that has not run reports %+v", before)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = link.Run(ctx)
	}()

	// Wait until a second attempt has started, which means the first has ended
	// and been recorded — the counter is incremented before the attempt it
	// counts. So this is a link that failed once and is trying again, which is
	// what makes the error below the daemon's own rather than a first-run
	// artefact.
	deadline := time.Now().Add(10 * time.Second)
	for link.Connection().Attempts < 2 {
		if time.Now().After(deadline) {
			cancel()
			<-done
			t.Fatalf("the link never recorded two attempts: %+v", link.Connection())
		}
		time.Sleep(time.Millisecond)
	}

	got := link.Connection()
	cancel()
	<-done

	if got.Connected {
		t.Error("a link that has never reached a hub reports itself connected")
	}
	if got.LastError == "" {
		t.Fatal("the link records no reason for failing, which is the one fact nothing else on the machine has")
	}
	// The daemon's own words, not a category this package invented: a refused
	// connection and a refused credential must not read the same.
	if !strings.Contains(got.LastError, "127.0.0.1:1") {
		t.Errorf("the recorded error does not name what was dialled: %q", got.LastError)
	}
	if got.Since.IsZero() {
		t.Error("the link records no time for its last change of state")
	}
}
