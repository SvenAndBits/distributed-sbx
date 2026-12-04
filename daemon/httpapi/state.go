package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// What a node is, as opposed to what it is doing.
//
// Two questions the hub used to answer from memory. Whether a node can fetch a
// repository was true when the daemon started and was never asked again, so
// installing a checkout tool on a machine changed nothing until somebody
// restarted the daemon there.
//
// Both routes are cheap enough to ask on every screenful, and deliberately so:
// a PATH lookup per checkout tool, and a file created and removed. Health adds one
// more on a sandbox-capable node — the packaged runtime is spawned to print its
// version, because a runtime that cannot be started is a node that must not be
// given a sandboxed topic (`daemon/sandboxcap`). That is a process of under
// 10ms, bounded well inside the hub's own deadline for asking. Nothing here
// runs the operator's checkout command to interview it, and nothing here
// reaches the network — an answer that took a second to fetch would be an
// answer this hub asks for on every poll of every machine.

// health reports whether this node can do the job it exists for.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	dir := ""
	if s.Projects != nil {
		dir = s.Projects.Dir
	}

	usable, trouble := writable(dir)
	answer := protocol.Health{
		ProjectDir: dir,
		Writable:   usable,
		Trouble:    trouble,
		StartedAt:  s.StartedAt,
		Sandbox:    s.Node.SandboxCapability(),
		// The sandbox storage figures beside the host free space below —
		// SBX-17. Collection failure travels as Trouble, never as zero usage.
		SandboxDisk: s.Node.SandboxDisk(),
	}

	// Only where the work could actually go. Statfs answers about a path that
	// exists, and a path can exist and still be useless — the project directory
	// of the machine this test suite keeps for the purpose is a regular file,
	// and asking the filesystem about it returns the whole disk. A number that
	// large, about somewhere nothing can be written, is worse than no number.
	if usable {
		answer.FreeBytes = freeBytes(dir)
	}

	s.respond(w, http.StatusOK, answer)
}

// inventory reports what this node has on it, looked up now.
func (s *Server) inventory(w http.ResponseWriter, r *http.Request) {
	tool := protocol.CheckoutTool{}
	glab := protocol.CheckoutTool{Command: "glab repo clone"}
	if s.Projects != nil {
		tool.Command = strings.Join(s.Projects.Argv, " ")
		tool.Present = s.Projects.Possible()
		glab.Present = s.Projects.GitLabPossible()
	}

	s.respond(w, http.StatusOK, protocol.Inventory{
		Checkout:               tool,
		GitLabCheckout:         glab,
		SandboxLogRoot:         s.SandboxLogRoot,
		SandboxDiagnosticsRoot: s.SandboxDiagnosticsRoot,
	})
}

// topicSandboxFile gives the hub raw checkout bytes and git facts for the
// sandboxed topic at its bound directory. The hub owns all interpretation.
func (s *Server) topicSandboxFile(w http.ResponseWriter, r *http.Request) {
	project := protocol.ProjectDescriptor{
		Provider: projectidentity.Provider(r.URL.Query().Get("provider")),
		Instance: r.URL.Query().Get("instance"), Namespace: r.URL.Query().Get("namespace"),
	}
	if r.URL.Query().Has("upstreamId") {
		id, err := strconv.ParseInt(r.URL.Query().Get("upstreamId"), 10, 64)
		// Caller validation: a supplied upstream identity must be a positive integer.
		if err != nil || id <= 0 {
			s.fail(w, http.StatusBadRequest, errors.New("upstreamId must be a positive integer"))
			return
		}
		project.UpstreamID = &id
	}
	var source *protocol.RepositorySource
	if r.URL.Query().Has("sshCloneUrl") || r.URL.Query().Has("httpsCloneUrl") {
		source = &protocol.RepositorySource{SSHCloneURL: r.URL.Query().Get("sshCloneUrl"), HTTPSCloneURL: r.URL.Query().Get("httpsCloneUrl")}
	}
	var state protocol.SandboxFile
	var err error
	if operation := r.URL.Query().Get("checkoutRead"); operation != "" {
		state, err = s.Node.SandboxFileForOperation(r.Context(), operation, r.PathValue("topicId"), r.URL.Query().Get("dir"), project, source)
	} else {
		state, err = s.Node.SandboxFile(r.Context(), r.PathValue("topicId"), r.URL.Query().Get("dir"), project, source)
	}
	if err != nil {
		s.fail(w, http.StatusInternalServerError, err)

		return
	}

	s.respond(w, http.StatusOK, state)
}

// writable reports whether a file can be made in a directory, by making one.
//
// Tried rather than inferred, because every cheap way of guessing is wrong
// somewhere that matters: permission bits say nothing about a read-only mount
// or a full disk, and a stat says nothing about a directory that is really a
// file. This is the same act the node performs when it clones a repository, so
// it is the same answer.
func writable(dir string) (bool, string) {
	if dir == "" {
		return false, "this node has no project directory, so it cannot hold a project"
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, fmt.Sprintf("%s cannot be created: %s", dir, err)
	}

	probe, err := os.CreateTemp(dir, ".distributed-writable-")
	if err != nil {
		return false, fmt.Sprintf("nothing can be written in %s: %s", dir, err)
	}
	name := probe.Name()
	//nolint:errcheck // the file is being removed on the next line either way
	probe.Close()
	if err := os.Remove(name); err != nil {
		return false, fmt.Sprintf("%s cannot be tidied up: %s", name, err)
	}

	return true, ""
}

// freeBytes is what is left on the filesystem a directory is on.
//
// Asked only about a directory that has just been written to, because that is
// the only kind this is true about: the caller decides there is somewhere for
// the work to go, and this says how much room is left there.
func freeBytes(dir string) uint64 {
	if dir == "" {
		return 0
	}

	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0
	}

	// Bsize is signed on Linux and unsigned on macOS; Bavail is unsigned on both.
	return fs.Bavail * uint64(fs.Bsize)
}
