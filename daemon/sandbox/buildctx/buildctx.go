// Package buildctx assembles the build context a project Dockerfile is built
// from: the canonical selected checkout root, filtered exactly the way the
// design promises — standard .dockerignore rules, then forced denials the
// project cannot re-include, with hard-link aliases of denied content
// rejecting the build rather than smuggling it in. A symlink is carried as a
// link, target text and nothing more, exactly as Docker carries it.
//
// What keeps a link out of the checkout from reaching the host is the builder,
// not this package: the context is a tar on the builder's stdin, never a host
// directory it opens, and BuildKit resolves every COPY and ADD path inside the
// context root — an absolute or ../ target lands under the context and misses.
// The node builds against the docker-container driver for exactly this reason
// (daemon/sandbox/dockerbuild), so a build path that hands Docker a directory
// context, or another driver, has to answer this question again. A link whose
// target exists in the base image resolves to the image's own file, which the
// Dockerfile could have read anyway.
//
// The output is a deterministic tar stream. Nothing here talks to Docker;
// the builder consumes what this package writes, so what enters a build is
// decided in one auditable place.
package buildctx

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"
)

// MaxContextBytes bounds the post-exclusion context: 1 GiB, counted over
// included regular file sizes.
const MaxContextBytes = 1 << 30

// Exclusions are the forced denials: canonical checkout-relative paths the
// project's own ignore rules cannot re-include. A denied directory denies its
// subtree.
type Exclusions struct {
	// Dirs deny whole subtrees. `.git` is always denied; the caller adds
	// nothing for it.
	Dirs []string
	// Files deny single files — every canonical path named by env.files or
	// secrets.sources, and any generated credential-helper path under the
	// checkout.
	Files []string
}

// Summary says what the assembled context holds.
type Summary struct {
	Files int
	Bytes int64
}

// Assemble writes the filtered checkout at root as a tar to w. dockerfile is
// the config's checkout-relative Dockerfile path, which must survive the
// filtering as a regular file. Non-nil dockerfileBytes instead supplies the
// recipe independently of checkout ignore rules, without writing the checkout.
func Assemble(root, dockerfile string, dockerfileBytes []byte, forced Exclusions, w io.Writer) (Summary, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return Summary{}, fmt.Errorf("resolve the checkout root: %w", err)
	}
	// Resolved so the walk descends into the checkout even when a component
	// of its own path is a link (/tmp on macOS, a linked home) — WalkDir
	// does not follow a symlinked root — and so every rel name the context
	// carries is cut from this same root, the one the forced denials are
	// written against.
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return Summary{}, fmt.Errorf("resolve the checkout root: %w", err)
	}

	matcher, err := ignoreMatcher(root)
	if err != nil {
		return Summary{}, err
	}

	denied := newDenials(forced)
	deniedInodes, err := denied.inodes(root)
	if err != nil {
		return Summary{}, err
	}

	dockerfile = path.Clean(filepath.ToSlash(dockerfile))
	if dockerfileBytes != nil {
		// Caller validation: an injected recipe must remain inside the context
		// and cannot replace a denied destination or a filesystem directory.
		if len(dockerfileBytes) == 0 || len(dockerfileBytes) > MaxDockerfileBytes {
			return Summary{}, fmt.Errorf("external Dockerfile must contain 1 to %d bytes", MaxDockerfileBytes)
		}
		if dockerfile == "." || path.IsAbs(dockerfile) || dockerfile == ".." || strings.HasPrefix(dockerfile, "../") || denied.denies(dockerfile) {
			return Summary{}, fmt.Errorf("external Dockerfile destination %s is outside the context or denied", dockerfile)
		}
		if err := validateDestination(root, dockerfile); err != nil {
			return Summary{}, err
		}
	}
	tw := tar.NewWriter(w)
	summary := Summary{}
	dockerfileIncluded := false
	if dockerfileBytes != nil {
		header := &tar.Header{Typeflag: tar.TypeReg, Name: dockerfile, Mode: 0o644, Size: int64(len(dockerfileBytes))}
		if err := tw.WriteHeader(header); err != nil {
			return Summary{}, fmt.Errorf("write external Dockerfile: %w", err)
		}
		if _, err := tw.Write(dockerfileBytes); err != nil {
			return Summary{}, fmt.Errorf("write external Dockerfile bytes: %w", err)
		}
		summary = Summary{Files: 1, Bytes: int64(len(dockerfileBytes))}
		dockerfileIncluded = true
	}

	walkErr := walkTree(root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("walk %s: %w", p, err)
		}
		if p == root {
			return nil
		}
		rel := filepath.ToSlash(strings.TrimPrefix(p, root+string(filepath.Separator)))
		if dockerfileBytes != nil && rel == dockerfile {
			return nil // The selected recipe replaces this entry only in the tar.
		}

		if denied.denies(rel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		excluded, err := matcher.MatchesOrParentMatches(rel)
		if err != nil {
			return fmt.Errorf(".dockerignore: matching %s: %w", rel, err)
		}
		if excluded {
			if entry.IsDir() && !matcher.Exclusions() {
				// No `!` rules can re-include a child, so the subtree is
				// settled. With exclusions present, children are judged one
				// by one, exactly as Docker judges them.
				return filepath.SkipDir
			}
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("stat %s: %w", rel, err)
		}

		switch {
		case entry.IsDir():
			header := &tar.Header{
				Typeflag: tar.TypeDir, Name: rel + "/", Mode: int64(info.Mode().Perm()),
			}
			if err := tw.WriteHeader(header); err != nil {
				return fmt.Errorf("write %s: %w", rel, err)
			}
		case info.Mode()&fs.ModeSymlink != 0:
			// Carried wherever it points. The package comment says what
			// makes that safe and what would stop making it safe; the
			// checkout's own links are ordinary — a plugin cache, a Nix
			// store interpreter — and refusing them refused real builds.
			target, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("read the link %s: %w", rel, err)
			}
			header := &tar.Header{
				Typeflag: tar.TypeSymlink, Name: rel, Linkname: target,
				Mode: int64(info.Mode().Perm()),
			}
			if err := tw.WriteHeader(header); err != nil {
				return fmt.Errorf("write %s: %w", rel, err)
			}
		case info.Mode().IsRegular():
			if err := checkHardLink(info, rel, deniedInodes); err != nil {
				return err
			}
			summary.Bytes += info.Size()
			if summary.Bytes > MaxContextBytes {
				return fmt.Errorf(
					"the build context exceeds %d MiB after exclusions — a Dockerfile build ships the checkout, and this one does not fit",
					MaxContextBytes>>20,
				)
			}
			header := &tar.Header{
				Typeflag: tar.TypeReg, Name: rel, Size: info.Size(),
				Mode: int64(info.Mode().Perm()),
			}
			if err := tw.WriteHeader(header); err != nil {
				return fmt.Errorf("write %s: %w", rel, err)
			}
			source, err := os.Open(p)
			if err != nil {
				return fmt.Errorf("open %s: %w", rel, err)
			}
			if _, err := io.Copy(tw, source); err != nil {
				_ = source.Close()
				return fmt.Errorf("copy %s: %w", rel, err)
			}
			if err := source.Close(); err != nil {
				return fmt.Errorf("close %s: %w", rel, err)
			}
			summary.Files++
			if rel == dockerfile {
				dockerfileIncluded = true
			}
		default:
			// A socket, device or fifo has no place in a build context, and
			// silently dropping one would make the context lie about the
			// checkout. Loud, like everything else here.
			return fmt.Errorf("%s is neither a file, directory nor symlink — the context cannot carry it", rel)
		}
		return nil
	})
	if walkErr != nil {
		return Summary{}, walkErr
	}
	if !dockerfileIncluded {
		return Summary{}, fmt.Errorf(
			"the configured dockerfile %s is not an included regular file under the checkout — excluded, denied, missing, or not a plain file",
			dockerfile,
		)
	}
	if err := tw.Close(); err != nil {
		return Summary{}, fmt.Errorf("finish the context: %w", err)
	}

	return summary, nil
}

// MaxDockerfileBytes bounds supplied companion recipes, independently of the
// checkout context limit.
const MaxDockerfileBytes = 64 << 10

func validateDestination(root, destination string) error {
	parts := strings.Split(destination, "/")
	for i := range parts {
		rel := path.Join(parts[:i+1]...)
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if errors.Is(err, fs.ErrNotExist) {
			return nil // Absent parents need no checkout mutation; the tar supplies the path.
		}
		if err != nil {
			return fmt.Errorf("stat external Dockerfile destination %s: %w", rel, err)
		}
		// Disk integrity: never follow a link ancestor or replace a directory.
		if i < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("external Dockerfile ancestor %s must be a directory", rel)
		}
		if i == len(parts)-1 && !info.Mode().IsRegular() && info.Mode()&fs.ModeSymlink == 0 {
			return fmt.Errorf("external Dockerfile destination %s must not be a directory or special file", rel)
		}
	}
	return nil
}

// ignoreMatcher reads the root's .dockerignore, when there is one, through
// Docker's own reader — BOM handling, leading-slash stripping, Clean rules
// and all. That reader living inside the dependency is the whole reason the
// dependency exists: the documented format is exactly where a hand-rolled
// copy subtly diverges. A malformed rule fails the build — a filter that
// half-parsed would include what the project asked to keep out.
func ignoreMatcher(root string) (*patternmatcher.PatternMatcher, error) {
	file, err := os.Open(filepath.Join(root, ".dockerignore"))
	var patterns []string
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read .dockerignore: %w", err)
	default:
		patterns, err = ignorefile.ReadAll(file)
		closeErr := file.Close()
		if err != nil {
			return nil, fmt.Errorf(".dockerignore: %w", err)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("read .dockerignore: %w", closeErr)
		}
	}

	matcher, err := patternmatcher.New(patterns)
	if err != nil {
		return nil, fmt.Errorf(".dockerignore: %w", err)
	}
	return matcher, nil
}

// denials answers whether a canonical relative path is force-denied. Checked
// before and apart from the ignore rules, which is what makes the denial one
// the project cannot re-include.
type denials struct {
	dirs  []string
	files map[string]bool
}

func newDenials(forced Exclusions) denials {
	d := denials{dirs: []string{".git"}, files: map[string]bool{}}
	for _, dir := range forced.Dirs {
		d.dirs = append(d.dirs, path.Clean(filepath.ToSlash(dir)))
	}
	for _, file := range forced.Files {
		d.files[path.Clean(filepath.ToSlash(file))] = true
	}
	return d
}

func (d denials) denies(rel string) bool {
	if d.files[rel] {
		return true
	}
	for _, dir := range d.dirs {
		if rel == dir || strings.HasPrefix(rel, dir+"/") {
			return true
		}
	}
	return false
}

// inodes collects the identity of every force-denied file, denied subtrees
// included, so a hard-link alias of one is recognisable wherever it appears.
// Stat only — nothing is read.
func (d denials) inodes(root string) (map[inode]string, error) {
	found := map[inode]string{}
	record := func(p, rel string) error {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("stat the denied %s: %w", rel, err)
		}
		// A denied path that is itself a link has no inode of its own to
		// alias: the link entry is dropped by name, and a hard link can only
		// be made to the file it points at, which is not this one. Named so
		// the gap is a known one rather than an oversight.
		if !info.Mode().IsRegular() {
			return nil
		}
		if id, ok := inodeOf(info); ok {
			found[id] = rel
		}
		return nil
	}

	for file := range d.files {
		if err := record(filepath.Join(root, filepath.FromSlash(file)), file); err != nil {
			return nil, err
		}
	}
	for _, dir := range d.dirs {
		base := filepath.Join(root, filepath.FromSlash(dir))
		err := walkTree(base, func(p string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("walk the denied %s: %w", dir, err)
			}
			if entry.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			return record(p, filepath.ToSlash(rel))
		})
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

// walkTree is filepath.WalkDir, its error passed through untouched: WalkDir
// only ever returns what a callback returned, every callback here wraps with
// the path it was at, and a second prefix would hand the operator the host's
// absolute root twice.
func walkTree(root string, fn fs.WalkDirFunc) error {
	return filepath.WalkDir(root, fn) //nolint:wrapcheck // callbacks wrap; see above
}

type inode struct {
	dev uint64
	ino uint64
}

func inodeOf(info fs.FileInfo) (inode, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inode{}, false
	}
	return inode{dev: uint64(stat.Dev), ino: stat.Ino}, true //nolint:unconvert // Dev is int32 on some platforms
}

// checkHardLink rejects an included file that is another name for a denied
// one. The inode is compared unconditionally rather than only for files whose
// link count says so: on a case-insensitive filesystem a checkout entry can
// be the denied file under another spelling with a link count of one, and the
// inode is the identity that survives every aliasing a filesystem offers.
func checkHardLink(info fs.FileInfo, rel string, denied map[inode]string) error {
	if id, ok := inodeOf(info); ok {
		if deniedAs, found := denied[id]; found {
			return fmt.Errorf("%s is another name for the denied %s — the denial holds through aliases", rel, deniedAs)
		}
	}
	return nil
}
