// Package projects maps portable provider identities to node-local checkout
// directories under an instance folder and full namespace. GitHub retains its
// configured checkout argv; GitLab uses node-user glab configuration.
package projects

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// ErrInvalid reports a repository name this package will not act on.
var ErrInvalid = errors.New("invalid repository")

// ErrUnsupported reports a node that has no way to fetch a repository it does
// not already have. It is not a failure of the request: the directory may well
// be there, and this is only what happens when it is not.
var ErrUnsupported = errors.New("this node cannot check out a repository")

// Checkout maps repositories to directories, fetching the ones that are missing.
type Checkout struct {
	// Dir holds checkouts at <Dir>/<instance folder>/<full namespace>.
	Dir string

	// Argv is the command that fetches a repository. The repository and the
	// target directory are appended to it, so the default —
	// `gh repo clone` — runs as `gh repo clone acme/api /home/me/projects/github.com/acme/api`.
	// Empty means this node cannot fetch missing GitHub repositories.
	Argv []string

	// fetching serialises the fetches themselves. Two topics started on the
	// same new project at the same moment is an ordinary thing to do, and two
	// clones into one directory is not.
	fetching sync.Mutex
}

// Possible reports whether this node can fetch a repository it does not have.
// It is a live check rather than a recorded one: `gh` may be installed after
// the daemon starts, and the answer is only interesting when it is current.
func (c *Checkout) Possible() bool {
	if c.Dir == "" || len(c.Argv) == 0 {
		return false
	}

	_, err := exec.LookPath(c.Argv[0])

	return err == nil
}

// Path is where a repository belongs on this machine, whether or not it is
// there yet.
func (c *Checkout) Path(project projectidentity.Descriptor) (string, error) {
	if err := project.Validate(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if c.Dir == "" {
		return "", fmt.Errorf("%w: this node has no project directory", ErrUnsupported)
	}

	return filepath.Join(c.Dir, projectidentity.InstanceFolder(project.Instance), filepath.FromSlash(project.Namespace)), nil
}

// CheckedOut is where a repository lives on this machine and whether it is
// there, without putting it there. It is the question a caller asks when a
// clone is not what it came for — a report about every node, where one page
// opening must not clone a repository on each of them.
func (c *Checkout) CheckedOut(ctx context.Context, project projectidentity.Descriptor, source *protocol.RepositorySource) (string, bool, error) {
	dir, err := c.Path(project)
	if err != nil {
		return "", false, err
	}
	if project.Provider == projectidentity.GitLab {
		// Caller validation: a read-only config probe needs the same immutable
		// identity and approved endpoints as checkout reuse, without CLI auth.
		if _, err := gitLabBinding(project); err != nil {
			return "", false, err
		}
		if source == nil {
			return "", false, fmt.Errorf("%w: GitLab checkout requires repository source metadata", ErrInvalid)
		}
		if err := source.ValidateProject(project); err != nil {
			return "", false, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	c.fetching.Lock()
	defer c.fetching.Unlock()
	// Disk integrity: canonical instance and namespace segments must not redirect a probe.
	if err := containedPath(c.Dir, dir); err != nil {
		return "", false, err
	}
	there, err := isDir(dir)
	if err != nil {
		return "", false, err
	}
	if there && project.Provider == projectidentity.GitLab {
		if err := verifyGitLabCheckout(ctx, project, *source, dir); err != nil {
			return "", false, err
		}
	}

	return dir, there, nil
}

// Ensure returns the directory a repository lives in, fetching it if it is not
// there. The second result says whether this call is what put it there, which
// is the difference between an instant answer and a clone the operator waited
// on.
func (c *Checkout) Ensure(ctx context.Context, project projectidentity.Descriptor, source *protocol.RepositorySource) (string, bool, error) {
	dir, err := c.Path(project)
	if err != nil {
		return "", false, err
	}
	return c.EnsureAt(ctx, project, source, dir)
}

// EnsureAt retains an existing topic's held directory through repository renames.
// Missing checkouts are fetched only at the current canonical path; a missing
// held path is never replaced by a different checkout. The same lock serializes
// canonical and held-root reuse with clones and accepted moves.
func (c *Checkout) EnsureAt(ctx context.Context, project projectidentity.Descriptor, source *protocol.RepositorySource, dir string) (_ string, _ bool, resultErr error) {
	canonical, err := c.Path(project)
	if err != nil {
		return "", false, err
	}
	// Caller validation: GitLab's independent SSH endpoint must be supplied by
	// the provider, never guessed from its selected web deployment.
	if project.Provider == projectidentity.GitLab && source == nil {
		return "", false, fmt.Errorf("%w: GitLab checkout requires repository source metadata", ErrInvalid)
	}
	if project.Provider == projectidentity.GitLab {
		if _, err := gitLabBinding(project); err != nil {
			return "", false, err
		}
	}
	if source != nil {
		if err := source.ValidateProject(project); err != nil {
			return "", false, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}

	c.fetching.Lock()
	defer c.fetching.Unlock()
	if dir == canonical {
		// Disk integrity: a namespace component must never redirect a new checkout
		// outside the configured project directory through a pre-existing symlink.
		if err := containedPath(c.Dir, dir); err != nil {
			return "", false, err
		}
	}

	// Checked inside the lock: the point of the lock is that the loser of a race
	// finds the directory the winner made rather than cloning over it.
	if there, err := isDir(dir); err != nil {
		return "", false, err
	} else if there {
		if project.Provider == projectidentity.GitLab {
			if err := verifyGitLabCheckout(ctx, project, *source, dir); err != nil {
				return "", false, err
			}
		}
		return dir, false, nil
	}
	// Preserve a moved topic's directory instead of silently creating another
	// checkout when the operator's held path is missing.
	if dir != canonical {
		return "", false, fmt.Errorf("%w: the held checkout at %s is missing; restore it before preparation", ErrInvalid, dir)
	}

	if project.Provider == projectidentity.GitHub && !c.Possible() {
		return "", false, fmt.Errorf("%w: %s is not checked out here", ErrUnsupported, project.Namespace)
	}

	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return "", false, fmt.Errorf("make project directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", false, fmt.Errorf("make checkout parent directory: %w", err)
	}

	argv := append(append([]string{}, c.Argv...), project.Namespace, dir)
	if project.Provider == projectidentity.GitLab {
		if err := prepareGitLab(ctx, project, c.Dir); err != nil {
			return "", false, err
		}
		// Disk custody: reserve a new empty destination before invoking glab.
		// Only this attempt's empty reservation may be released after failure;
		// partial bytes remain unbound and are never adopted by another attempt.
		if err := os.Mkdir(dir, 0o755); err != nil {
			return "", false, fmt.Errorf("reserve GitLab checkout directory %s: %w", dir, err)
		}
		reserved, err := os.Lstat(dir)
		if err != nil {
			return "", false, fmt.Errorf("inspect reserved GitLab checkout directory %s: %w", dir, err)
		}
		defer func() {
			if resultErr == nil {
				return
			}
			current, err := os.Lstat(dir)
			if errors.Is(err, os.ErrNotExist) {
				return
			}
			// Disk integrity: never remove a replacement directory or symlink.
			// Remove itself refuses nonempty directories, preserving partial data.
			if err == nil && current.IsDir() && os.SameFile(reserved, current) {
				err = os.Remove(dir)
				if err == nil || errors.Is(err, os.ErrNotExist) {
					return
				}
			}
			resultErr = errors.Join(resultErr, fmt.Errorf("failed checkout retained at %s; move the failed checkout aside before retrying", dir), err)
		}()
		// Numeric selection prevents namespace reuse between discovery and clone
		// from supplying another repository's bytes for this identity.
		argv = []string{"glab", "repo", "clone", strconv.FormatInt(*project.UpstreamID, 10), dir}
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = c.Dir
	if project.Provider == projectidentity.GitLab {
		cmd.Env = gitLabHostEnv(project)
	} else {
		// Path validated the canonical HTTPS instance. The checkout command must
		// target the hub's GitHub host, not an inherited CLI host selection.
		host, _, _ := strings.Cut(strings.TrimPrefix(project.Instance, "https://"), "/")
		cmd.Env = append(os.Environ(), "GH_HOST="+host)
	}

	// Combined, because what went wrong with a clone is usually on stderr and
	// the operator reading it in the hub has no other way to see it.
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Credential confidentiality: glab and its Git subprocess may print
		// node-local credential-helper output. Never return their raw output to
		// the hub or its logs; auth and protocol checks above give safe diagnostics.
		if project.Provider == projectidentity.GitLab {
			return "", false, fmt.Errorf("check out %s with glab: %w; check the node user's configured Git transport and repository access", project.Namespace, err)
		}
		return "", false, fmt.Errorf("check out %s: %w: %s", project.Namespace, err, strings.TrimSpace(string(out)))
	}

	// A command that succeeded without leaving a directory behind has not done
	// what this asked for, and saying so here is better than a topic that
	// starts in a directory that is not there.
	if there, err := isDir(dir); err != nil {
		return "", false, err
	} else if !there {
		return "", false, fmt.Errorf("check out %s: %s left no %s", project.Namespace, argv[0], dir)
	}
	if project.Provider == projectidentity.GitLab {
		if err := verifyGitLabCheckoutSource(ctx, project, *source, dir); err != nil {
			return "", false, err
		}
		// Only a completed clone with validated root and source gains authority
		// over its bytes. Existing or failed checkouts are never adopted here.
		if err := bindGitLabCheckout(ctx, project, dir); err != nil {
			return "", false, err
		}
	}

	return dir, true, nil
}

func isDir(path string) (bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look at %s: %w", path, err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("%w: %s is not a directory", ErrInvalid, path)
	}

	return true, nil
}
