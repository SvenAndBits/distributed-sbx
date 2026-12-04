package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
)

const (
	custodyProbe  = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	custodyActual = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// Only orchestration is doubled. Archives and the persisted index are real
// private files. Actual node/BuildKit/import/VM integration belongs to the
// retained sandboxvm preparation proof, not these ordering tests.
type custodyBuilder struct {
	mu               sync.Mutex
	exports, imports int
	paths            []string
	root             string
	export           func(projectimage.Request)
	load             func(context.Context, string) error
}

func (*custodyBuilder) Available() error { return nil }
func (*custodyBuilder) Digest(context.Context, projectimage.Request) (string, error) {
	return custodyProbe, nil
}

func (b *custodyBuilder) Export(_ context.Context, req projectimage.Request) (*projectimage.Archive, error) {
	if b.export != nil {
		b.export(req)
	}
	dir, err := os.MkdirTemp(b.root, "archive-")
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "image.oci.tar")
	if err := os.WriteFile(path, []byte(custodyActual), 0o600); err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	b.mu.Lock()
	b.exports++
	b.paths = append(b.paths, path)
	b.mu.Unlock()
	return &projectimage.Archive{Path: path, Digest: custodyActual}, nil
}

func (b *custodyBuilder) Import(ctx context.Context, ref, path string, _ func(string)) error {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(bytes) != custodyActual {
		return errors.New("wrong archive contents")
	}
	b.mu.Lock()
	b.imports++
	b.mu.Unlock()
	return b.load(ctx, ref)
}

type custodyRuntime struct {
	scriptedGuest
	mu      sync.Mutex
	held    map[string]string
	removed []string
	inspect func(string) error
	remove  func(string) error
}

func (r *custodyRuntime) ImageDigest(_ context.Context, ref string) (string, error) {
	if r.inspect != nil {
		if err := r.inspect(ref); err != nil {
			return "", err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	digest, ok := r.held[ref]
	if !ok {
		return "", errors.New("image absent")
	}
	return digest, nil
}

func (r *custodyRuntime) RemoveImage(ctx context.Context, ref string, _ bool) error {
	if err := ctx.Err(); err != nil { // Cleanup must still run after preparation cancellation.
		return err
	}
	if r.remove != nil {
		if err := r.remove(ref); err != nil {
			return err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, ref)
	delete(r.held, ref)
	return nil
}

func (r *custodyRuntime) put(ref, digest string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held[ref] = digest
}

func custodyFixture(t *testing.T) (*Node, *builtimage.Index, *custodyBuilder, *custodyRuntime) {
	t.Helper()
	i := &builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)}
	r := &custodyRuntime{held: make(map[string]string)}
	b := &custodyBuilder{root: t.TempDir()}
	b.load = func(_ context.Context, ref string) error { r.put(ref, custodyActual); return nil }
	t.Cleanup(func() {
		for _, path := range b.paths {
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("archive remains: %s: %v", path, err)
			}
		}
	})
	return &Node{}, i, b, r
}

func custodyRequest(project string) projectimage.Request {
	return projectimage.Request{Project: project, Progress: func(string) {}}
}

func TestBuiltImageAdoptsActualDigestOrVerifiedHeldImage(t *testing.T) {
	for _, alreadyHeld := range []bool{false, true} {
		t.Run(map[bool]string{false: "import", true: "actual-already-held"}[alreadyHeld], func(t *testing.T) {
			n, i, b, r := custodyFixture(t)
			ref := vm.BuiltImageRef(custodyActual)
			if alreadyHeld {
				if err := i.Add("other", custodyActual, ref); err != nil {
					t.Fatal(err)
				}
				r.put(ref, custodyActual)
			}
			got, cached, err := n.prepareBuiltImage(t.Context(), r, i, b, "topic", custodyRequest("project"), custodyProbe)
			if err != nil || got != ref || cached != alreadyHeld {
				t.Fatalf("prepare = %s, %v, %v", got, cached, err)
			}
			wantImports := 1
			if alreadyHeld {
				wantImports = 0
			}
			if b.exports != 1 || b.imports != wantImports {
				t.Fatalf("transfers = %d/%d", b.exports, b.imports)
			}
			if _, held, err := i.Holds(custodyProbe); err != nil || held {
				t.Fatalf("claimed probe: %v, %v", held, err)
			}
			// A subsequent actual probe is a runtime-verified hit: no transfer.
			if _, cached, err := n.prepareBuiltImage(t.Context(), r, i, b, "next", custodyRequest("different-project"), custodyActual); err != nil || !cached {
				t.Fatalf("cache hit: %v, %v", cached, err)
			}
			if b.exports != 1 || b.imports != wantImports {
				t.Fatal("verified hit transferred an archive")
			}
			if err := i.Release(t.Context(), "topic", func(string) error { return errors.New("removed shared image") }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBuiltImageFailureDoesNotPublishOrLoseCleanupCause(t *testing.T) {
	for _, failure := range []string{"import", "inspect", "mismatch", "publish", "cancel", "cleanup"} {
		t.Run(failure, func(t *testing.T) {
			n, i, b, r := custodyFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			importErr, inspectErr, cleanupErr := errors.New("import failed"), errors.New("inspect failed"), errors.New("remove failed")
			b.load = func(_ context.Context, ref string) error {
				r.put(ref, custodyActual)
				switch failure {
				case "import", "cleanup":
					return importErr
				case "inspect":
					r.inspect = func(string) error { return inspectErr }
				case "mismatch":
					r.put(ref, custodyProbe)
				case "publish":
					// read still sees a fresh index, but atomic publication fails.
					if err := os.Mkdir(i.Path+".writing", 0o700); err != nil {
						return err
					}
				case "cancel":
					cancel()
				}
				return nil
			}
			if failure == "cleanup" {
				r.remove = func(string) error { return cleanupErr }
			}
			_, _, err := n.prepareBuiltImage(ctx, r, i, b, "topic", custodyRequest("project"), custodyProbe)
			if err == nil {
				t.Fatal("failed preparation succeeded")
			}
			if failure == "cleanup" && (!errors.Is(err, importErr) || !errors.Is(err, cleanupErr)) {
				t.Fatalf("cleanup lost causes: %v", err)
			}
			if failure == "inspect" && !errors.Is(err, inspectErr) {
				t.Fatal(err)
			}
			if failure == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if failure == "mismatch" && (!strings.Contains(err.Error(), custodyProbe) || !strings.Contains(err.Error(), custodyActual)) {
				t.Fatal(err)
			}
			if _, held, err := i.Holds(custodyActual); err != nil || held {
				t.Fatalf("failed preparation claimed image: %v, %v", held, err)
			}
			if b.exports != 1 || b.imports != 1 {
				t.Fatalf("transfers = %d/%d", b.exports, b.imports)
			}
			if failure != "cleanup" && len(r.removed) != 1 {
				t.Fatalf("failed image cleanup = %v", r.removed)
			}
		})
	}
}

type custodyWait struct {
	context.Context
	waiting   chan struct{}
	once      sync.Once
	mu        sync.Mutex
	calls, at int
}

func (w *custodyWait) Done() <-chan struct{} {
	w.mu.Lock()
	w.calls++
	if w.at == 0 || w.calls == w.at {
		w.once.Do(func() { close(w.waiting) })
	}
	w.mu.Unlock()
	return w.Context.Done()
}

func TestBuiltImageReleaseWaitsForImportAndPublication(t *testing.T) {
	t.Parallel()
	n, i, b, r := custodyFixture(t)
	ref := vm.BuiltImageRef(custodyActual)
	if err := i.Add("old", custodyActual, ref); err != nil {
		t.Fatal(err)
	}
	// The index's image was externally pruned. Its repair is paused in import.
	importing, finish := make(chan struct{}), make(chan struct{})
	b.load = func(_ context.Context, ref string) error {
		close(importing)
		<-finish
		r.put(ref, custodyActual)
		return nil
	}
	prepared := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(t.Context(), r, i, b, "new", custodyRequest("new-project"), custodyProbe)
		prepared <- err
	}()
	<-importing
	wait := &custodyWait{Context: t.Context(), waiting: make(chan struct{})}
	released := make(chan error, 1)
	go func() {
		released <- i.Release(wait, "old", func(ref string) error { return r.RemoveImage(t.Context(), ref, true) })
	}()
	<-wait.waiting
	close(finish)
	if err := <-prepared; err != nil {
		t.Fatal(err)
	}
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if len(r.removed) != 0 {
		t.Fatalf("release removed adopted import: %v", r.removed)
	}
	if _, held, err := i.Holds(custodyActual); err != nil || !held {
		t.Fatalf("new claim lost: %v, %v", held, err)
	}
}

func TestBuiltImageWaitsForOldDeletionBeforeImport(t *testing.T) {
	t.Parallel()
	n, i, b, r := custodyFixture(t)
	ref := vm.BuiltImageRef(custodyActual)
	if err := i.Add("old", custodyActual, ref); err != nil {
		t.Fatal(err)
	}
	r.put(ref, custodyActual)
	deleting, finish := make(chan struct{}), make(chan struct{})
	r.remove = func(string) error { close(deleting); <-finish; return nil }
	released := make(chan error, 1)
	go func() {
		released <- i.Release(t.Context(), "old", func(ref string) error { return r.RemoveImage(t.Context(), ref, true) })
	}()
	<-deleting
	// The probe uses a different digest, so only actual-digest acquisition waits.
	ctx := &custodyWait{Context: t.Context(), waiting: make(chan struct{}), at: 2}
	exported := make(chan struct{})
	b.export = func(projectimage.Request) { close(exported) }
	prepared := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(ctx, r, i, b, "new", custodyRequest("new-project"), custodyProbe)
		prepared <- err
	}()
	<-exported
	// The export barrier proves preparation advanced past the probe lock.
	<-ctx.waiting
	close(finish)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if err := <-prepared; err != nil {
		t.Fatal(err)
	}
	if got, err := r.ImageDigest(t.Context(), ref); err != nil || got != custodyActual {
		t.Fatalf("old deletion removed new import: %s, %v", got, err)
	}
	if b.imports != 1 {
		t.Fatalf("imports = %d", b.imports)
	}
}

func TestBuiltImageEqualDigestsAcrossProjectsCoordinateFailedImport(t *testing.T) {
	t.Parallel()
	n, i, first, r := custodyFixture(t)
	second := &custodyBuilder{root: t.TempDir(), load: func(_ context.Context, ref string) error { r.put(ref, custodyActual); return nil }}
	importing, finish := make(chan struct{}), make(chan struct{})
	first.load = func(_ context.Context, ref string) error {
		r.put(ref, custodyActual)
		close(importing)
		<-finish
		return errors.New("first import failed")
	}
	firstDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(t.Context(), r, i, first, "first-topic", custodyRequest("first-project"), custodyProbe)
		firstDone <- err
	}()
	<-importing
	// The second project completes export while the first import still runs,
	// then waits for equal-digest custody rather than starting a parallel import.
	wait := &custodyWait{Context: t.Context(), waiting: make(chan struct{}), at: 2}
	secondDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(wait, r, i, second, "second-topic", custodyRequest("second-project"), custodyProbe)
		secondDone <- err
	}()
	<-wait.waiting
	second.mu.Lock()
	if second.exports != 1 || second.imports != 0 {
		t.Errorf("second transfers while first active = %d/%d", second.exports, second.imports)
	}
	second.mu.Unlock()
	// A third, unrelated digest can be inspected and published before either
	// blocked preparation completes.
	const unrelated = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	unrelatedRef := vm.BuiltImageRef(unrelated)
	r.put(unrelatedRef, unrelated)
	if err := i.Add("third", unrelated, unrelatedRef); err != nil {
		t.Fatal(err)
	}
	if _, cached, err := n.prepareBuiltImage(t.Context(), r, i, second, "third-topic", custodyRequest("third-project"), unrelated); err != nil || !cached {
		t.Fatalf("unrelated preparation blocked or failed: %v, %v", cached, err)
	}
	close(finish)
	if err := <-firstDone; err == nil {
		t.Fatal("first failed import succeeded")
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	ref := vm.BuiltImageRef(custodyActual)
	if len(r.removed) != 1 || r.removed[0] != ref {
		t.Fatalf("failed import cleanup = %v", r.removed)
	}
	if got, err := r.ImageDigest(t.Context(), ref); err != nil || got != custodyActual {
		t.Fatalf("cleanup removed later import: %s, %v", got, err)
	}
	if first.exports != 1 || first.imports != 1 || second.exports != 1 || second.imports != 1 {
		t.Fatalf("unexpected transfer counts: %d/%d, %d/%d", first.exports, first.imports, second.exports, second.imports)
	}
	for _, path := range second.paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("second archive remains: %v", err)
		}
	}
}

func TestBuiltImageEqualDigestsAcrossProjectsShareOneImport(t *testing.T) {
	t.Parallel()
	n, i, first, r := custodyFixture(t)
	second := &custodyBuilder{root: t.TempDir(), load: func(context.Context, string) error {
		return errors.New("second project imported an already held digest")
	}}
	importing, finish := make(chan struct{}), make(chan struct{})
	first.load = func(_ context.Context, ref string) error {
		close(importing)
		<-finish
		r.put(ref, custodyActual)
		return nil
	}
	firstDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(t.Context(), r, i, first, "first", custodyRequest("first-project"), custodyProbe)
		firstDone <- err
	}()
	<-importing
	wait := &custodyWait{Context: t.Context(), waiting: make(chan struct{}), at: 2}
	secondDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(wait, r, i, second, "second", custodyRequest("second-project"), custodyProbe)
		secondDone <- err
	}()
	<-wait.waiting
	close(finish)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	if first.imports != 1 || second.imports != 0 || second.exports != 1 {
		t.Fatalf("imports = %d/%d, second exports = %d", first.imports, second.imports, second.exports)
	}
	if err := i.Release(t.Context(), "first", func(string) error { return errors.New("removed second project's claim") }); err != nil {
		t.Fatal(err)
	}
	for _, path := range second.paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("reused export remains: %v", err)
		}
	}
}

func TestBuiltImageCancelledWaitCannotRemoveActiveImport(t *testing.T) {
	t.Parallel()
	n, i, first, r := custodyFixture(t)
	second := &custodyBuilder{root: t.TempDir(), load: func(context.Context, string) error { return errors.New("cancelled waiter imported") }}
	importing, finish := make(chan struct{}), make(chan struct{})
	first.load = func(_ context.Context, ref string) error {
		close(importing)
		<-finish
		r.put(ref, custodyActual)
		return nil
	}
	firstDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(t.Context(), r, i, first, "first", custodyRequest("first-project"), custodyProbe)
		firstDone <- err
	}()
	<-importing
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wait := &custodyWait{Context: ctx, waiting: make(chan struct{}), at: 2}
	secondDone := make(chan error, 1)
	go func() {
		_, _, err := n.prepareBuiltImage(wait, r, i, second, "second", custodyRequest("second-project"), custodyProbe)
		secondDone <- err
	}()
	<-wait.waiting
	cancel()
	if err := <-secondDone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if len(r.removed) != 0 || second.imports != 0 {
		t.Fatal("cancelled waiter touched active import")
	}
	close(finish)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := i.Release(t.Context(), "first", func(ref string) error { return r.RemoveImage(t.Context(), ref, true) }); err != nil {
		t.Fatal(err)
	}
	if _, held, err := i.Holds(custodyActual); err != nil || held {
		t.Fatalf("cancelled waiter published a claim: %v, %v", held, err)
	}
	for _, path := range second.paths {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cancelled export remains: %v", err)
		}
	}
}

func TestBuiltImageFailedRepairPreservesExistingClaims(t *testing.T) {
	t.Parallel()
	n, i, b, r := custodyFixture(t)
	ref := vm.BuiltImageRef(custodyActual)
	if err := i.Add("existing", custodyActual, ref); err != nil {
		t.Fatal(err)
	}
	b.load = func(context.Context, string) error { return errors.New("repair failed") }
	if _, _, err := n.prepareBuiltImage(t.Context(), r, i, b, "failed", custodyRequest("project"), custodyProbe); err == nil {
		t.Fatal("failed repair succeeded")
	}
	if len(r.removed) != 0 {
		t.Fatal("failed repair deleted another topic's image")
	}
	if heldRef, held, err := i.Holds(custodyActual); err != nil || !held || heldRef != ref {
		t.Fatalf("existing custody lost: %s, %v, %v", heldRef, held, err)
	}
	// Only the existing topic remains: the failed operation published no claim.
	var removed []string
	if err := i.Release(t.Context(), "existing", func(ref string) error { removed = append(removed, ref); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != ref {
		t.Fatalf("unexpected remaining claim: %v", removed)
	}
}
