// Package builtimage is the node's record of the project images the sandbox
// runtime's cache holds: which digest was loaded under which reference, and
// which topics still want it. It is what makes a second build of an
// unchanged project cost the build's cache lookup alone — the digest is
// already there, so nothing is exported and nothing is imported — and it is
// what says, when a topic is deleted, whether the image it used is now
// wanted by nobody.
//
// It lives beside the runtime's own home, because it describes that
// runtime's cache and nothing else: a runtime home that is taken away takes
// the index with it rather than leaving the node claiming images that are
// gone.
package builtimage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// FileName is the index's name inside the runtime home.
const FileName = "built-images.json"

// Index is one file, read and written under a lock. Every call is a complete
// read-modify-write: builds are rare, concurrent ones rarer, and a file the
// node can always re-read is worth more than a cache in memory that a
// crashed daemon would leave disagreeing with the disk.
type Index struct {
	// Path is the index file.
	Path string

	mu    sync.Mutex
	turns map[string]chan struct{}
}

// Lock coordinates runtime inspection, import and claim publication with last
// claim deletion. Different projects exporting equal digests share this lock.
// Waiting is cancellable; unrelated digests remain independent.
func (i *Index) Lock(ctx context.Context, digest string) (func(), error) {
	i.mu.Lock()
	if i.turns == nil {
		i.turns = make(map[string]chan struct{})
	}
	turn := i.turns[digest]
	if turn == nil {
		turn = make(chan struct{}, 1)
		i.turns[digest] = turn
	}
	i.mu.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for project image %s: %w", digest, ctx.Err())
	}
}

// Entry is one digest the runtime holds: the reference it was loaded under,
// and the topics that have booted or built it.
type Entry struct {
	Ref    string   `json:"ref"`
	Topics []string `json:"topics"`
}

type contents struct {
	Digests map[string]Entry `json:"digests"`
}

// Acquire atomically finds a built reference and holds it against topic deletion.
func (i *Index) Acquire(ctx context.Context, holder, digest string) (string, bool, error) {
	// Image custody spans runtime removal as well as index mutation. A builder
	// must wait until an earlier last-claim deletion has finished before adopting.
	unlock, err := i.Lock(ctx, digest)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	i.mu.Lock()
	defer i.mu.Unlock()
	held, err := i.read()
	if err != nil {
		return "", false, err
	}
	entry, ok := held.Digests[digest]
	if !ok {
		return "", false, nil
	} // Only built images have an index entry.
	if !slices.Contains(entry.Topics, holder) {
		entry.Topics = append(entry.Topics, holder)
		slices.Sort(entry.Topics)
	}
	held.Digests[digest] = entry
	if err := i.write(held); err != nil {
		return "", false, err
	}
	return entry.Ref, true, nil
}

// Holds answers whether the runtime already has this digest, and under which
// reference. A digest nobody has recorded has to be exported and imported;
// one that is recorded is already in the cache under the reference returned.
func (i *Index) Holds(digest string) (string, bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	held, err := i.read()
	if err != nil {
		return "", false, err
	}
	entry, ok := held.Digests[digest]
	return entry.Ref, ok, nil
}

// Add records that topic wants digest, which the runtime holds under ref. A
// topic accumulates the digests it has built: a rebuild that changes nothing
// finds its digest already here, and one that changes something leaves the
// previous image in the cache for the next boot that wants it back.
// Runtime callers hold Lock from inspection/import through Add.
func (i *Index) Add(topic, digest, ref string) error {
	if topic == "" || digest == "" || ref == "" {
		return errors.New("a built image is recorded with a topic, a digest and a reference")
	}
	i.mu.Lock()
	defer i.mu.Unlock()

	held, err := i.read()
	if err != nil {
		return err
	}
	entry := held.Digests[digest]
	entry.Ref = ref
	if !slices.Contains(entry.Topics, topic) {
		entry.Topics = append(entry.Topics, topic)
		slices.Sort(entry.Topics)
	}
	held.Digests[digest] = entry
	return i.write(held)
}

// Release drops a deleted topic's claims, then removes each last-claim image
// while still holding that digest's lock. It re-reads claims after acquiring
// custody so a preparation that published while Release waited is preserved.
func (i *Index) Release(ctx context.Context, topic string, remove func(string) error) error {
	i.mu.Lock()
	held, err := i.read()
	i.mu.Unlock()
	if err != nil {
		return err
	}
	var result error
	for digest, entry := range held.Digests {
		if !slices.Contains(entry.Topics, topic) { // Only this topic's claims can be released.
			continue
		}
		unlock, err := i.Lock(ctx, digest)
		if err != nil {
			return errors.Join(result, err)
		}
		ref, orphaned, err := i.releaseDigest(topic, digest)
		if err == nil && orphaned { // The locked, current index confirms no remaining claimant.
			err = remove(ref)
			if err != nil {
				err = fmt.Errorf("remove unreferenced project image %s: %w", ref, err)
			}
		}
		unlock()
		result = errors.Join(result, err)
	}
	return result
}

func (i *Index) releaseDigest(topic, digest string) (string, bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()

	held, err := i.read()
	if err != nil {
		return "", false, err
	}
	entry, exists := held.Digests[digest]
	if !exists { // A concurrent release may have removed the snapshot's entry.
		return "", false, nil
	}
	kept := slices.DeleteFunc(slices.Clone(entry.Topics), func(t string) bool { return t == topic })
	if len(kept) == len(entry.Topics) {
		return "", false, nil
	}
	if len(kept) == 0 {
		delete(held.Digests, digest)
	} else {
		entry.Topics = kept
		held.Digests[digest] = entry
	}
	if err := i.write(held); err != nil {
		return "", false, err
	}
	return entry.Ref, len(kept) == 0, nil
}

func (i *Index) read() (contents, error) {
	raw, err := os.ReadFile(i.Path)
	if errors.Is(err, fs.ErrNotExist) { // A node that has built nothing yet.
		return contents{Digests: map[string]Entry{}}, nil
	}
	if err != nil {
		return contents{}, fmt.Errorf("read the built-image index: %w", err)
	}
	var held contents
	if err := json.Unmarshal(raw, &held); err != nil {
		return contents{}, fmt.Errorf("decode the built-image index at %s: %w", i.Path, err)
	}
	if held.Digests == nil {
		held.Digests = map[string]Entry{}
	}
	return held, nil
}

func (i *Index) write(held contents) error {
	raw, err := json.Marshal(held)
	if err != nil {
		return fmt.Errorf("encode the built-image index: %w", err)
	}
	// The runtime home exists before the runtime has ever run: the node
	// records a built image the first time it builds one, which can precede
	// the first sandbox this runtime boots.
	if err := os.MkdirAll(filepath.Dir(i.Path), 0o700); err != nil {
		return fmt.Errorf("create the built-image index's directory: %w", err)
	}
	temp := i.Path + ".writing"
	if err := os.WriteFile(temp, raw, 0o600); err != nil {
		return fmt.Errorf("write the built-image index: %w", err)
	}
	if err := os.Rename(temp, i.Path); err != nil {
		return errors.Join(fmt.Errorf("publish the built-image index: %w", err), os.Remove(temp))
	}
	return nil
}
