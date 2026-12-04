package e2e_test

import (
	"regexp"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
)

// hubdServe is the arguments and environment that start distributed-hubd's
// serve verb on d, with args added after the database's own arguments.
func hubdServe(d storetest.Database, args ...string) (serve, env []string) {
	database, env := d.Hubd()
	return append(append([]string{"serve"}, database...), args...), env
}

// waitFor reads the daemon's output until match finds its first group, and
// fails the test when the daemon has not printed it within ready.
func (s *relayOutput) waitFor(t *testing.T, match *regexp.Regexp) string {
	t.Helper()
	deadline := time.NewTimer(ready)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		said := s.buffer.String()
		s.mu.Unlock()
		if found := match.FindStringSubmatch(said); found != nil {
			return found[1]
		}
		select {
		case <-s.changed:
		case <-deadline.C:
			t.Fatalf("daemon did not announce %s:\n%s", match, said)
			return ""
		}
	}
}
