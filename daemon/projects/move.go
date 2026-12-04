package projects

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// Move retargets the old canonical checkout and topic-held roots without moving
// directories. Only origins whose namespace and approved endpoints prove the
// selected provider identity are changed. GitLab paths are compared exactly;
// GitHub namespace comparisons retain case folding.
func (c *Checkout) Move(ctx context.Context, from, to projectidentity.Descriptor, source protocol.RepositorySource, heldDirs ...string) (protocol.ProjectMoveResult, error) {
	// A move cannot retarget an origin while another topic is still cloning it.
	c.fetching.Lock()
	defer c.fetching.Unlock()
	if err := source.ValidateProject(to); err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := from.Validate(); err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	// Caller validation: a Move cannot change provider, deployment or known upstream identity.
	if from.Provider != to.Provider || from.Instance != to.Instance || from.UpstreamID != nil && to.UpstreamID != nil && *from.UpstreamID != *to.UpstreamID {
		return protocol.ProjectMoveResult{}, fmt.Errorf("%w: project Move must retain provider, instance and upstream identity", ErrInvalid)
	}
	if from.Provider == projectidentity.GitLab {
		// Caller validation: GitLab origin changes require a known immutable
		// identity on both descriptors, not namespace-only metadata.
		if _, err := gitLabBinding(from); err != nil {
			return protocol.ProjectMoveResult{}, err
		}
		if _, err := gitLabBinding(to); err != nil {
			return protocol.ProjectMoveResult{}, err
		}
	}
	canonical, err := c.Path(from)
	if err != nil {
		return protocol.ProjectMoveResult{}, err
	}
	seen := make(map[string]bool, len(heldDirs)+1)
	result := protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}
	for _, dir := range append([]string{canonical}, heldDirs...) {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		moved, err := moveAt(ctx, from, to, source, dir)
		if err != nil {
			return protocol.ProjectMoveResult{}, err
		}
		if moved.Outcome == protocol.ProjectMoveKept || result.Outcome == protocol.ProjectMoveAbsent {
			result = moved
		}
	}
	return result, nil
}

func moveAt(ctx context.Context, from, to projectidentity.Descriptor, source protocol.RepositorySource, dir string) (protocol.ProjectMoveResult, error) {
	there, err := isDir(dir)
	if err != nil {
		return protocol.ProjectMoveResult{}, err
	}
	if !there {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}
	// Disk integrity: a directory without repository-local metadata is not an
	// owned checkout. Broken metadata must fail rather than masquerade as absent.
	if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, fs.ErrNotExist) {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	} else if err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("inspect checkout metadata at %s: %w", dir, err)
	}
	root, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("read checkout root at %s: %w", dir, err)
	}
	// Disk integrity: a topic subdirectory cannot authorize rewriting its parent
	// checkout. Unmanaged directories are not this project's checkout either.
	if strings.TrimSpace(string(root)) != dir {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}
	if from.Provider == projectidentity.GitLab {
		// Disk integrity: namespace and origin equality cannot distinguish an
		// old checkout from a replacement repository occupying the same URL.
		if err := ValidateGitLabBinding(ctx, dir, from); err != nil {
			return protocol.ProjectMoveResult{}, err
		}
	}

	// Retarget the configured URL, not its expanded insteadOf value. Expanded
	// URLs are checked below but never written back into the operator's checkout.
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "config", "--get", "remote.origin.url").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		// git's answer for a key that is not set: a checkout with no origin,
		// which is a checkout of no repository and so not this project's.
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}
	if err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("read the origin of %s: %w", dir, err)
	}
	origin := strings.TrimSpace(string(out))
	effectiveOut, err := exec.CommandContext(ctx, "git", "-C", dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("read the effective origin of %s: %w", dir, err)
	}
	effective := strings.TrimSpace(string(effectiveOut))
	if source.MatchesProjectRemote(to, origin) && source.MatchesProjectRemote(to, effective) {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveMoved}, nil
	}
	retargeted, found := retargetProjectRemote(origin, from, to)
	if !found {
		// Another repository's checkout, or one of none, under the same
		// directory name: not this project's checkout, so nothing to move.
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}

	// The new URL is an argument to git, visible in the process table, so an
	// http(s) origin with anything in its user part — a password, or a token
	// written as the user name — is left for its owner to move: repointing it
	// would put the credential there. An ssh or scp-like origin's user is a
	// login name, never a secret.
	if parsed, err := url.Parse(origin); err == nil && parsed.User != nil &&
		(parsed.Scheme == "https" || parsed.Scheme == "http") {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveKept}, nil
	}

	// origin named from, so it has a repository in it to replace.
	effectiveTarget, found := retargetProjectRemote(effective, from, to)
	// Owner/name alone does not prove the endpoint. Refuse foreign hosts,
	// users and ports before rewriting the operator's existing remote.
	if !found || !source.MatchesProjectRemote(to, retargeted) || !source.MatchesProjectRemote(to, effectiveTarget) {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}
	// A rule for the new name may redirect it differently from the old one.
	// --get-url expands Git configuration without making a network request.
	targetOut, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-remote", "--get-url", "--", retargeted).Output()
	if err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("resolve the moved origin of %s: %w", dir, err)
	}
	if !source.MatchesProjectRemote(to, strings.TrimSpace(string(targetOut))) {
		return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveAbsent}, nil
	}
	if out, err := exec.CommandContext(ctx, "git", "-C", dir, "remote", "set-url", "origin", retargeted).CombinedOutput(); err != nil {
		return protocol.ProjectMoveResult{}, fmt.Errorf("point %s at %s: %w: %s", dir, to.Namespace, err, strings.TrimSpace(string(out)))
	}

	return protocol.ProjectMoveResult{Outcome: protocol.ProjectMoveMoved}, nil
}

func retargetProjectRemote(remote string, from, to projectidentity.Descriptor) (string, bool) {
	suffix := ""
	if strings.HasSuffix(remote, ".git") {
		suffix = ".git"
	}
	base := strings.TrimSuffix(remote, suffix)
	if len(base) < len(from.Namespace)+1 {
		return "", false
	}
	prefix := base[:len(base)-len(from.Namespace)]
	// Caller validation: replace complete namespace path components, never a
	// coincidentally matching repository suffix on another namespace.
	if !strings.HasSuffix(prefix, "/") && !strings.HasSuffix(prefix, ":") || !from.SameNamespace(base[len(prefix):]) {
		return "", false
	}
	return prefix + to.Namespace + suffix, true
}
