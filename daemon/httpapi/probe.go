package httpapi

import (
	"fmt"
	"net/http"

	"github.com/SvenAndBits/distributed-sbx/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/protocol"
	"github.com/SvenAndBits/distributed-sbx/vault"
)

// The probe's stages, named exactly as the create dialog shows them: which one
// failed is the whole of what the operator is told about a probe that could
// not answer.
const (
	stageCheckout = "checkout clone"
	// stageLookup is the no-clone path's checkout stage: where the checkout
	// belongs and whether it is there, with nothing cloned. The create dialog
	// never shows it — that dialog asks for the clone — but a caller that asks
	// without one must not be told a clone failed when none was attempted.
	stageLookup = "checkout lookup"
	stageConfig = "config read or parse"
)

// sandboxProbeRequest asks whether a topic created for this repository on this
// node could be sandboxed. The repository is the same owner/name the checkout
// route takes.
type sandboxProbeRequest struct {
	Project protocol.ProjectDescriptor `json:"project"`
	Source  *protocol.RepositorySource `json:"source,omitempty"`
	// Clone is whether a checkout that is not there may be cloned to answer.
	// The create dialog says yes: the operator is about to start work in that
	// checkout, and the clone is what they came for. A page that shows what
	// every connected node could do says no — opening it must not clone the
	// repository on each of them — and reads dir == "" as "not checked out".
	Clone                  bool                             `json:"clone"`
	EffectiveSandboxConfig *protocol.EffectiveSandboxConfig `json:"effectiveSandboxConfig,omitempty"`
}

// sandboxProbeAnswer is a probe that ran to completion: whether this node can
// sandbox at all, whether the project's checkout opts in, where that checkout
// lives on this machine, and which harnesses the project's config declares.
type sandboxProbeAnswer struct {
	Integrations      vault.Config                    `json:"integrations"`
	RegistryHosts     []string                        `json:"registryHosts"`
	RegistryDiscovery *projectimage.RegistryDiscovery `json:"registryDiscovery"`
	Capable           bool                            `json:"capable"`
	Eligible          bool                            `json:"eligible"`
	// Dir is where that checkout lives on this machine. Empty means the
	// repository is not checked out here and the probe was asked not to clone
	// it: nothing beyond Capable was looked at, and Eligible is false because
	// there was no config to read, not because a config said no.
	Dir string `json:"dir"`
	// Reason is why this node cannot sandbox an eligible project, in the
	// capability report's words, which the dialog shows. Absent on every
	// other answer.
	Reason string `json:"reason,omitempty"`
	// Harnesses is the project's image declaration or default-image narrowing.
	// The hub provides the selected default image's inventory separately.
	Harnesses []protocol.Harness `json:"harnesses,omitempty"`
	// Dockerfile is the project's declared Dockerfile path, absent when it
	// declares none. The dialog says what creating this topic will do only
	// where a Dockerfile is what it will do (SBX-21.2).
	Dockerfile string `json:"dockerfile,omitempty"`
	// Build and Image are the other two capability dimensions of the preflight:
	// whether this node could build that Dockerfile, and whether it could
	// resolve the image the project selects. Advisory, both of them — create
	// revalidates, and preparation is the authority (SBX-07.10).
	//
	// Absent, rather than a bare no, on a probe that had no reason to ask: a
	// project this node cannot sandbox or that opts out has no build and no
	// image to answer for, and "unavailable" there would read as a fault.
	Build *protocol.Capability `json:"build,omitempty"`
	Image *protocol.Capability `json:"image,omitempty"`
}

// sandboxProbeFailed is a probe that could not answer, carrying the stage that
// failed and why. It travels with a 200 like the answer does: the route worked,
// and the failure is the dialog's to render inline, not a transport error.
type sandboxProbeFailed struct {
	Failure sandboxProbeFailure `json:"failure"`
}

type sandboxProbeFailure struct {
	Stage string `json:"stage"`
	Error string `json:"error"`
}

// sandboxProbe answers whether a topic created for a repository on this node
// could be sandboxed, fresh on every call. The checkout comes first — used
// as-is when present and cloned when absent only if the caller asked for that.
// The hub provides the effective config; the node reports checkout and runtime
// capability against that stamp. Nothing
// is cached and nothing is persisted: the create dialog probes again every time
// it opens, because nodes and their local state differ between openings.
//
// A node without sandbox support answers Capable false: it can run no topic,
// and the dialog says so.
func (s *Server) sandboxProbe(w http.ResponseWriter, r *http.Request) {
	var req sandboxProbeRequest
	if !s.decodeWithin(w, r, &req, protocol.MaxSandboxCommandBytes) {
		return
	}

	if s.Projects == nil {
		// The caller's no-clone lookup must not claim a clone was attempted.
		stage := stageLookup
		if req.Clone {
			stage = stageCheckout
		}
		s.probeFailed(w, stage, projects.ErrUnsupported)
		return
	}

	var dir string
	if err := req.Project.Validate(); err != nil {
		s.probeFailed(w, stageLookup, fmt.Errorf("project %q: %w", req.Project.Namespace, err))
		return
	}
	if req.Source != nil {
		// Caller validation: the selected project owns the supplied public endpoints.
		if err := req.Source.ValidateProject(req.Project); err != nil {
			s.probeFailed(w, stageLookup, err)
			return
		}
	}
	if req.Clone {
		cloned, _, err := s.Projects.Ensure(r.Context(), req.Project, req.Source)
		if err != nil {
			s.probeFailed(w, stageCheckout, err)
			return
		}
		dir = cloned
	} else {
		path, there, err := s.Projects.CheckedOut(r.Context(), req.Project, req.Source)
		if err != nil {
			s.probeFailed(w, stageLookup, err)
			return
		}
		if !there {
			// Not checked out here, and this caller did not ask for a clone.
			// The answer stops before ProbeSandbox, which reads a directory
			// that is not there as a project with no sandbox config — the
			// wrong verdict for a checkout nobody has made yet.
			//
			// Capability is this node's own fact and is still answered: a
			// wired sandbox manager, which is what ProbeSandbox means by
			// capable, so the route has one meaning of the word whether or not
			// a checkout was there to probe.
			s.respond(w, http.StatusOK, sandboxProbeAnswer{
				Capable: s.Node.SandboxCapable(), Eligible: false, Dir: "",
			})

			return
		}
		dir = path
	}

	probe, err := s.Node.ProbeSandbox(r.Context(), dir, req.EffectiveSandboxConfig)
	if err != nil {
		s.probeFailed(w, stageConfig, err)
		return
	}
	s.respond(w, http.StatusOK, sandboxProbeAnswer{
		Capable: probe.Capable, Eligible: probe.Eligible, Reason: probe.Reason,
		Dir: dir, Harnesses: probe.Harnesses, Dockerfile: probe.Dockerfile,
		Build: probe.Build, Image: probe.Image,
		Integrations: probe.Integrations, RegistryHosts: probe.RegistryHosts,
		RegistryDiscovery: probe.RegistryDiscovery,
	})
}

func (s *Server) probeFailed(w http.ResponseWriter, stage string, err error) {
	s.respond(w, http.StatusOK, sandboxProbeFailed{
		Failure: sandboxProbeFailure{Stage: stage, Error: err.Error()},
	})
}
