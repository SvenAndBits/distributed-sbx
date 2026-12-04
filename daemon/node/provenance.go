package node

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// SandboxFile returns only checkout facts. The hub interprets the bytes and
// decides whether a missing or malformed file is a valid project configuration.
// Existing topics must match their held checkout. Before first preparation,
// the hub supplies the repository so the node can locate the project root.
// The directory alone cannot prove repository identity; every read verifies the
// checkout's origin against the requested repository.
func (n *Node) SandboxFile(ctx context.Context, topicID, dir string, project protocol.ProjectDescriptor, source *protocol.RepositorySource) (protocol.SandboxFile, error) {
	checkoutLock := n.checkoutLock(dir)
	checkoutLock.RLock()
	defer checkoutLock.RUnlock()
	return n.sandboxFile(ctx, topicID, dir, project, source)
}

// SandboxFileForOperation transfers its shared read interval to the accepted
// preparation. The hub explicitly ends it when command assembly fails.
func (n *Node) SandboxFileForOperation(ctx context.Context, operation, topicID, dir string, project protocol.ProjectDescriptor, source *protocol.RepositorySource) (protocol.SandboxFile, error) {
	if err := n.beginCheckoutRead(operation, dir, topicID, true); err != nil {
		return protocol.SandboxFile{}, err
	}
	// Deletion may have raced the hub's first file request. Do not leave a
	// pending read lease for a command which can never be accepted.
	if n.lifecycleCommandDeleted(topicID, 0) {
		n.EndCheckoutRead(operation)
		n.finishCheckoutFile(operation, true)
		return protocol.SandboxFile{}, errors.New("topic was deleted before its checkout configuration was read")
	}
	file, err := n.sandboxFile(ctx, topicID, dir, project, source)
	if n.finishCheckoutFile(operation, err != nil) && err == nil {
		err = errors.New("checkout configuration read was canceled")
	}
	return file, err
}

func (n *Node) sandboxFile(ctx context.Context, topicID, dir string, project protocol.ProjectDescriptor, source *protocol.RepositorySource) (protocol.SandboxFile, error) {
	repo := project.Namespace
	// Caller validation: a nested namespace alone cannot prove which GitLab deployment owns a checkout.
	if project.Provider == "gitlab" && source == nil {
		return protocol.SandboxFile{}, errors.New("GitLab file requests require repository source metadata")
	}
	if source != nil {
		// Caller validation: endpoints must identify the requested namespace.
		if err := source.ValidateProject(project); err != nil {
			return protocol.SandboxFile{}, fmt.Errorf("validate repository source: %w", err)
		}
	}
	n.prepMu.Lock()
	p := n.prep[topicID]
	checkout := ""
	if p != nil {
		checkout = p.checkout
	}
	n.prepMu.Unlock()
	if dir == "" || checkout != "" && dir != checkout {
		return protocol.SandboxFile{}, errors.New("the requested directory does not match this topic's checkout")
	}
	if project.Validate() != nil {
		return protocol.SandboxFile{}, errors.New("a valid repository is required for the file request")
	}
	if checkout == "" && source == nil {
		locator, ok := n.projects.(interface {
			Path(protocol.ProjectDescriptor) (string, error)
		})
		if !ok {
			return protocol.SandboxFile{}, errors.New("this topic's checkout is not known yet; a project directory is required for the first file request")
		}
		path, err := locator.Path(project)
		if err != nil || dir != path {
			return protocol.SandboxFile{}, errors.New("the requested directory does not match this node's repository checkout")
		}
		checkout = path
	}
	// The hub's held directory can outlive a repository namespace change. A
	// provider-bound existing root is proved by its origin below, not by the
	// canonical directory used for fresh checkouts. No path registry is needed.
	if checkout == "" {
		checkout = dir
	}
	// The directory's spelling and the hub's held path cannot prove repository
	// identity, so refuse absent, foreign, or nested
	// origins before opening any project bytes.
	root, err := gitIn(ctx, checkout, "rev-parse", "--show-toplevel")
	if err != nil || root != checkout {
		return protocol.SandboxFile{}, fmt.Errorf("%s is not a repository checkout root", checkout)
	}
	origin, err := gitIn(ctx, checkout, "config", "--get", "remote.origin.url")
	if err != nil {
		return protocol.SandboxFile{}, fmt.Errorf("read origin in %s: %w", checkout, err)
	}
	actual, found := projects.RepoOf(origin)
	if source == nil && (!found || !project.SameNamespace(actual)) || source != nil && !source.MatchesProjectRemote(project, origin) {
		return protocol.SandboxFile{}, fmt.Errorf("the checkout at %s does not belong to %s", checkout, repo)
	}
	if source != nil {
		// Git's insteadOf rules can redirect an approved-looking stored URL.
		// Refuse those redirects before reading any project configuration.
		effective, err := gitIn(ctx, checkout, "remote", "get-url", "origin")
		if err != nil || !source.MatchesProjectRemote(project, effective) {
			return protocol.SandboxFile{}, fmt.Errorf("the checkout at %s has an origin outside the provider's approved repository endpoints", checkout)
		}
	}
	// Disk identity: namespace reuse can leave another upstream repository's
	// files at the same canonical path and origin. Never interpret its config.
	if project.Provider == "gitlab" {
		if err := projects.ValidateGitLabBinding(ctx, checkout, project); err != nil {
			return protocol.SandboxFile{}, fmt.Errorf("validate checkout identity: %w", err)
		}
	}
	file := filepath.Join(checkout, ".distributed", "sandbox.yaml")
	raw, err := os.ReadFile(file)
	state := protocol.SandboxFile{}
	switch {
	case err == nil:
		state.Present, state.Bytes = true, raw
	case errors.Is(err, fs.ErrNotExist):
	default:
		return protocol.SandboxFile{}, fmt.Errorf("read %s: %w", file, err)
	}
	head, err := gitIn(ctx, checkout, "rev-parse", "HEAD")
	if err != nil {
		// A newly initialized checkout has an unborn HEAD. Verify that Git
		// still recognizes its branch before reporting an empty commit; other
		// failures must not masquerade as an unborn checkout.
		if _, branchErr := gitIn(ctx, checkout, "symbolic-ref", "--quiet", "HEAD"); branchErr != nil {
			return protocol.SandboxFile{}, fmt.Errorf("read HEAD in %s: %w: %s", checkout, err, head)
		}
	} else {
		state.HeadCommit = head
	}
	status, err := gitIn(ctx, checkout, "status", "--porcelain", "--", ".distributed/sandbox.yaml")
	if err != nil {
		return protocol.SandboxFile{}, fmt.Errorf("read config status in %s: %w: %s", checkout, err, status)
	}
	state.LocallyModified = status != ""
	return state, nil
}

// reportBuiltProvenance reports the hub's stamped hash with the checkout HEAD
// after a successful build. A report failure does not undo an already built VM.
func (n *Node) reportBuiltProvenance(provenance protocol.TopicProvenance) {
	if n.cfg.AnnounceProvenance != nil {
		n.cfg.AnnounceProvenance(provenance)
	}
}
