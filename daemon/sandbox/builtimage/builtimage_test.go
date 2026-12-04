package builtimage_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
)

func index(t *testing.T) *builtimage.Index {
	t.Helper()
	return &builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)}
}

// Signalling Done proves the lock's select has evaluated while the other
// operation still holds custody; no scheduler timing or sleep is involved.
type lockWait struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *lockWait) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestReleaseHoldsDigestThroughRuntimeDeletion(t *testing.T) {
	t.Parallel()
	i := index(t)
	if err := i.Add("old", "digest", "ref"); err != nil {
		t.Fatal(err)
	}
	deleting, finish := make(chan struct{}), make(chan struct{})
	released := make(chan error, 1)
	go func() {
		released <- i.Release(t.Context(), "old", func(ref string) error {
			if ref != "ref" {
				return errors.New("wrong reference")
			}
			close(deleting)
			<-finish
			return nil
		})
	}()
	<-deleting
	if _, held, err := i.Holds("digest"); err != nil || held {
		t.Fatalf("index mutation must precede runtime deletion: %v, %v", held, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	wait := &lockWait{Context: ctx, waiting: make(chan struct{})}
	acquired := make(chan error, 1)
	go func() {
		unlock, err := i.Lock(wait, "digest")
		if err == nil {
			unlock()
			err = errors.New("acquired while runtime deletion was active")
		}
		acquired <- err
	}()
	<-wait.waiting
	// Another digest remains usable while the old runtime removal is paused.
	unlock, err := i.Lock(t.Context(), "unrelated")
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	cancel()
	if err := <-acquired; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(finish)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
}

func TestReleaseRechecksClaimsAfterWaitingForPublication(t *testing.T) {
	t.Parallel()
	i := index(t)
	if err := i.Add("old", "digest", "ref"); err != nil {
		t.Fatal(err)
	}
	unlock, err := i.Lock(t.Context(), "digest")
	if err != nil {
		t.Fatal(err)
	}
	wait := &lockWait{Context: t.Context(), waiting: make(chan struct{})}
	finished := make(chan error, 1)
	go func() {
		finished <- i.Release(wait, "old", func(string) error {
			return errors.New("deleted an image adopted during preparation")
		})
	}()
	<-wait.waiting
	if err := i.Add("new", "digest", "ref"); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	// Reopen the persisted file, not an in-memory fixture.
	reopened := &builtimage.Index{Path: i.Path}
	if ref, held, err := reopened.Holds("digest"); err != nil || !held || ref != "ref" {
		t.Fatalf("adopted claim lost: %s, %v, %v", ref, held, err)
	}
	refs := release(t, reopened, "new")
	if !slices.Equal(refs, []string{"ref"}) {
		t.Fatalf("remaining claim = %v", refs)
	}
}

func release(t *testing.T, i *builtimage.Index, topic string) []string {
	t.Helper()
	var refs []string
	if err := i.Release(t.Context(), topic, func(ref string) error {
		refs = append(refs, ref)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(refs)
	return refs
}

func TestGoldenAcquireWaitsForLastClaimRuntimeRemoval(t *testing.T) {
	t.Parallel()
	i := index(t)
	if err := i.Add("topic", "digest", "ref"); err != nil {
		t.Fatal(err)
	}
	deleting, finish := make(chan struct{}), make(chan struct{})
	released := make(chan error, 1)
	go func() {
		released <- i.Release(t.Context(), "topic", func(string) error {
			close(deleting)
			<-finish
			return nil
		})
	}()
	<-deleting
	wait := &lockWait{Context: t.Context(), waiting: make(chan struct{})}
	type result struct {
		ref  string
		held bool
		err  error
	}
	acquired := make(chan result, 1)
	go func() {
		ref, held, err := i.Acquire(wait, "golden:key", "digest")
		acquired <- result{ref, held, err}
	}()
	<-wait.waiting
	close(finish)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if got := <-acquired; got.err != nil || got.held || got.ref != "" {
		t.Fatalf("builder adopted an image removed by the last topic: %+v", got)
	}
}

// A node that has built nothing holds nothing, and says so rather than
// failing on the file it has not written yet.
func TestAnEmptyIndexHoldsNothing(t *testing.T) {
	t.Parallel()

	ref, held, err := index(t).Holds("sha256:aaa")
	if err != nil {
		t.Fatal(err)
	}
	if held || ref != "" {
		t.Fatalf("Holds = %q, %v on a node that has built nothing", ref, held)
	}
}

// What one topic recorded, the next topic's build finds: that is the whole
// of the export skip. And it survives the process — the index is the file,
// never memory.
func TestARecordedDigestIsHeldForEveryTopic(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), builtimage.FileName)
	first := &builtimage.Index{Path: path}
	if err := first.Add("tpc_one", "sha256:aaa", "distributed-build/sha256-aaa:latest"); err != nil {
		t.Fatal(err)
	}

	second := &builtimage.Index{Path: path}
	ref, held, err := second.Holds("sha256:aaa")
	if err != nil {
		t.Fatal(err)
	}
	if !held || ref != "distributed-build/sha256-aaa:latest" {
		t.Fatalf("Holds = %q, %v, want the recorded reference", ref, held)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the index is not on disk: %v", err)
	}
}

// A digest another topic still wants is not released; the last topic to let
// go of it is what makes it the caller's to remove.
func TestOnlyTheLastTopicOrphansAnImage(t *testing.T) {
	t.Parallel()

	i := index(t)
	const ref = "distributed-build/sha256-aaa:latest"
	for _, topic := range []string{"tpc_one", "tpc_two"} {
		if err := i.Add(topic, "sha256:aaa", ref); err != nil {
			t.Fatal(err)
		}
	}
	// A second image only one topic wants.
	if err := i.Add("tpc_one", "sha256:bbb", "distributed-build/sha256-bbb:latest"); err != nil {
		t.Fatal(err)
	}

	orphaned := release(t, i, "tpc_one")
	if !slices.Equal(orphaned, []string{"distributed-build/sha256-bbb:latest"}) {
		t.Fatalf("releasing the first topic orphaned %v, want only the image nobody else wants", orphaned)
	}
	if _, held, err := i.Holds("sha256:aaa"); err != nil || !held {
		t.Fatalf("the image the second topic wants was dropped: %v, %v", held, err)
	}

	orphaned = release(t, i, "tpc_two")
	if !slices.Equal(orphaned, []string{ref}) {
		t.Fatalf("releasing the last topic orphaned %v, want %q", orphaned, ref)
	}
	if _, held, err := i.Holds("sha256:aaa"); err != nil || held {
		t.Fatalf("an image nothing wants is still recorded: %v, %v", held, err)
	}
}

// Releasing a topic that never built is not a deletion: nothing is orphaned.
func TestReleasingAnUnknownTopicOrphansNothing(t *testing.T) {
	t.Parallel()

	i := index(t)
	if err := i.Add("tpc_one", "sha256:aaa", "distributed-build/sha256-aaa:latest"); err != nil {
		t.Fatal(err)
	}
	orphaned := release(t, i, "tpc_other")
	if len(orphaned) != 0 {
		t.Fatalf("a stranger's release orphaned %v", orphaned)
	}
	if _, held, err := i.Holds("sha256:aaa"); err != nil || !held {
		t.Fatalf("a stranger's release dropped a wanted image: %v, %v", held, err)
	}
}

// A corrupt index is refused rather than read as an empty one: an empty
// answer would re-export every image the runtime already holds, and — worse
// — claim nothing is wanted the next time a topic is deleted.
func TestACorruptIndexIsRefused(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), builtimage.FileName)
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&builtimage.Index{Path: path}).Holds("sha256:aaa"); err == nil {
		t.Fatal("a corrupt index was read as an empty one")
	}
}
