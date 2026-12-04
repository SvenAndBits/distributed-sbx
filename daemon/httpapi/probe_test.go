package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/projects"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/guestshell"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// idleSandbox is a SandboxManager with nothing running. Being wired at all is
// the sandbox capability it stands for; ImageDigest below is the one method
// the probe does call, for the image dimension, and it answers as a runtime
// whose cache holds whatever it is asked about.
type idleSandbox struct {
	// absentImages are references this runtime's cache does not hold.
	absentImages []string
}

func (idleSandbox) Reconcile(context.Context) ([]vm.Reconciled, error) { return nil, nil }

func (idleSandbox) Inventory(context.Context) ([]vm.TopicResources, error) { return nil, nil }

// ImageDigest is a lookup in the runtime's cache, and that is what the probe's
// image dimension asks. This one holds everything except the references named
// in absentImages, so a test can have both answers.
func (idleSandbox) GuestBaseVersion(string, uint64) string { return "" }

func (i idleSandbox) ImageDigest(_ context.Context, ref string) (string, error) {
	if slices.Contains(i.absentImages, ref) {
		return "", errors.New("no such image in the cache")
	}

	return "sha256:" + strings.Repeat("0", 64), nil
}

func (idleSandbox) RemoveImage(context.Context, string, bool) error { return nil }

func (idleSandbox) Prepare(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, *vm.RegistryAuth, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (idleSandbox) SoftReset(context.Context, string, uint64, *sandbox.Config, string, string, vm.BeforeSetup, []sandbox.OAuthGrant, *sandbox.StaticService, []*vm.StaticSecret, protocol.SandboxLogLevel, bool, vm.ProgressFunc) error {
	return nil
}

func (idleSandbox) State(context.Context, string, uint64) (vm.State, error) {
	return vm.StateAbsent, nil
}

func (idleSandbox) Archive(context.Context, string, uint64) error { return nil }

func (idleSandbox) Delete(context.Context, string, uint64) error { return nil }
func (idleSandbox) GuestArgv(string, uint64, []string, string, string, map[string]string) ([]string, bool) {
	return nil, false
}

func (idleSandbox) Sandboxed(string, uint64) bool { return false }

func (idleSandbox) GuestFiles(string, uint64) (node.GuestFiles, bool) { return nil, false }

func (idleSandbox) GuestShell(string, uint64) (guestshell.Shell, bool) { return nil, false }

func (idleSandbox) GuestRootShell(string, uint64) (node.RootShell, bool) { return nil, false }

func (idleSandbox) GuestRelay(string, uint64) (vm.RelayTarget, bool) { return nil, false }

func (idleSandbox) Detach(context.Context) error { return nil }

// probeAPI is the REST surface over a real node and a real listener, with
// sandbox support wired or deliberately absent.
func probeAPI(t *testing.T, checkout *projects.Checkout, capable bool, absent ...string) *httptest.Server {
	t.Helper()

	api := nodeAPI(t, checkout)
	if !capable {
		// The report an untagged build's wiring supplies: the reason is what a
		// refused probe must carry, so the operator learns which fix this is.
		api.Node.UseSandboxCapability(func() protocol.SandboxCapability {
			return protocol.SandboxCapability{Reason: "this build has no sandbox support"}
		})
	}
	if capable {
		// The report a sandbox-capable build supplies beside its manager. A real
		// node has both — the report is wired at startup whatever the runtime
		// turns out to be — and the probe answers a checkout that is not there
		// out of the report alone.
		api.Node.UseSandboxCapability(func() protocol.SandboxCapability {
			return protocol.SandboxCapability{Supported: true, Healthy: true}
		})
		cat, err := sandbox.DefaultCatalog()
		if err != nil {
			t.Fatalf("DefaultCatalog: %v", err)
		}
		api.Node.UseSandbox(idleSandbox{absentImages: absent}, cat,
			func(context.Context, string) (node.CloneCredential, error) {
				return node.CloneCredential{}, nil
			},
			func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
				return node.RegistryCredential{}, nil
			})
	}

	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	return server
}

// probeReply holds either shape a probe answers with: the answer's fields, or
// the failure and nothing else.
type probeReply struct {
	Integrations  vault.Config `json:"integrations"`
	RegistryHosts []string     `json:"registryHosts"`
	// Decode the handwritten wire contract independently of the scanner's Go
	// structs, so a mismatched JSON field cannot pass a same-type round trip.
	RegistryDiscovery *struct {
		Mode        string `json:"mode"`
		Image       string `json:"image"`
		Dockerfile  string `json:"dockerfile"`
		Diagnostics []struct {
			Severity    string `json:"severity"`
			Code        string `json:"code"`
			Message     string `json:"message"`
			File        string `json:"file"`
			Line        int    `json:"line"`
			Instruction string `json:"instruction"`
			Reference   string `json:"reference"`
			Argument    string `json:"argument"`
			Remediation string `json:"remediation"`
		} `json:"diagnostics"`
	} `json:"registryDiscovery"`
	Capable    bool                 `json:"capable"`
	Eligible   bool                 `json:"eligible"`
	Dir        string               `json:"dir"`
	Reason     string               `json:"reason"`
	Harnesses  []string             `json:"harnesses"`
	Dockerfile string               `json:"dockerfile"`
	Build      *protocol.Capability `json:"build"`
	Image      *protocol.Capability `json:"image"`
	Failure    *struct {
		Stage string `json:"stage"`
		Error string `json:"error"`
	} `json:"failure"`
}

// probe asks the way the create dialog does: a missing checkout is cloned.
func probe(t *testing.T, server *httptest.Server, repo string, root ...string) probeReply {
	t.Helper()

	return probeAsking(t, server, repo, true, root...)
}

func probeAsking(t *testing.T, server *httptest.Server, repo string, clone bool, root ...string) probeReply {
	t.Helper()

	var reply probeReply
	request := map[string]any{"project": protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: repo}, "clone": clone}
	if len(root) != 0 {
		_, name, ok := strings.Cut(repo, "/")
		if ok {
			if raw, err := os.ReadFile(filepath.Join(root[0], "github.com", "acme", name, ".distributed", "sandbox.yaml")); err == nil {
				request["effectiveSandboxConfig"] = protocol.EffectiveSandboxConfig{YAML: raw}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	resp := do(t, server, http.MethodPost, "/sandbox-probes",
		request)
	var body json.RawMessage
	decodeBody(t, resp, http.StatusOK, &body)
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if reply.Failure != nil {
		if len(fields) != 1 {
			t.Fatalf("failed probe leaked a partial success: %s", body)
		}
	} else {
		if _, present := fields["registryDiscovery"]; !present {
			t.Fatalf("probe omitted discovery availability: %s", body)
		}
		if reply.Dir == "" || !reply.Capable || !reply.Eligible {
			if string(fields["registryDiscovery"]) != "null" || reply.RegistryHosts != nil {
				t.Fatalf("unperformed discovery claimed a scan result: %s", body)
			}
		} else if reply.RegistryDiscovery == nil || reply.RegistryHosts == nil || reply.RegistryDiscovery.Diagnostics == nil {
			t.Fatalf("performed discovery omitted its report or arrays: %s", body)
		}
	}

	return reply
}

func TestProbeUsesHubStampWithoutReadingSandboxFile(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "widgets", "not: [valid yaml\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)
	resp := do(t, server, http.MethodPost, "/sandbox-probes", map[string]any{
		"project": protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/widgets"}, "clone": false,
		"effectiveSandboxConfig": protocol.EffectiveSandboxConfig{YAML: []byte("image: ghcr.io/acme/widgets:latest\nharnesses: [opencode]\n")},
	})
	var reply probeReply
	decodeBody(t, resp, http.StatusOK, &reply)
	if reply.Failure != nil || !reply.Eligible || !reply.Capable || reply.Dir != dir || !slices.Equal(reply.Harnesses, []string{"opencode"}) {
		t.Fatalf("hub-stamped probe = %+v", reply)
	}
}

func TestProbeWithoutCloneRejectsReusedGitLabCheckoutIdentity(t *testing.T) {
	checkout := &projects.Checkout{Dir: t.TempDir()}
	firstID, replacementID := int64(17), int64(18)
	project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://gitlab.example/deployment", Namespace: "group/sub/api", UpstreamID: &firstID}
	dir, err := checkout.Path(project)
	if err != nil {
		t.Fatal(err)
	}
	source := protocol.RepositorySource{SSHCloneURL: "git@ssh.example:group/sub/api.git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "--quiet", dir)
	git("-C", dir, "remote", "add", "origin", source.HTTPSCloneURL)
	git("-C", dir, "config", "--local", "distributed.projectIdentity", `{"provider":"gitlab","instance":"https://gitlab.example/deployment","upstreamId":17}`)
	configPath := filepath.Join(dir, ".git", "config")
	before, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	server := probeAPI(t, checkout, true)
	for _, id := range []*int64{&replacementID, &firstID} {
		project.UpstreamID = id
		resp := do(t, server, http.MethodPost, "/sandbox-probes", map[string]any{
			"project": project, "source": source, "clone": false,
			"effectiveSandboxConfig": protocol.EffectiveSandboxConfig{YAML: []byte("harnesses: [opencode]\n")},
		})
		var reply probeReply
		decodeBody(t, resp, http.StatusOK, &reply)
		if *id == replacementID {
			if reply.Failure == nil || reply.Failure.Stage != "checkout lookup" || !strings.Contains(reply.Failure.Error, "conflicting project identity binding") {
				t.Fatalf("replacement checkout probe failure=%+v", reply.Failure)
			}
		} else if reply.Failure != nil || reply.Dir != dir {
			t.Fatalf("matching checkout probe dir=%q failure=%+v", reply.Dir, reply.Failure)
		}
	}
	if after, err := os.ReadFile(configPath); err != nil || string(after) != string(before) {
		t.Fatalf("read-only probe changed checkout binding: %q %v", after, err)
	}
}

// checkoutOf makes root/github.com/acme/<name> look like an existing checkout, optionally with
// a .distributed/sandbox.yaml, and returns its path.
func checkoutOf(t *testing.T, root, name, config string) string {
	t.Helper()

	dir := filepath.Join(root, "github.com", "acme", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if config != "" {
		if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
			t.Fatalf("mkdir .distributed: %v", err)
		}
		file := filepath.Join(dir, ".distributed", "sandbox.yaml")
		if err := os.WriteFile(file, []byte(config), 0o644); err != nil {
			t.Fatalf("write sandbox.yaml: %v", err)
		}
	}

	return dir
}

func TestProbeSaysAnOptedInProjectCanBeSandboxed(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "widgets", "# this project runs its topics in a microVM\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if !reply.Capable || !reply.Eligible {
		t.Errorf("capable = %t, eligible = %t, want both", reply.Capable, reply.Eligible)
	}
	if reply.Dir != dir {
		t.Errorf("dir = %q, want %q", reply.Dir, dir)
	}
}

// The declared execution profile travels on the probe, because the create
// dialog's harness picker is a question about the image a sandboxed topic
// boots, not about the machine it boots on.
func TestProbeCarriesACustomImagesDeclaredHarnesses(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets",
		"image: ghcr.io/acme/widgets:latest\nharnesses:\n  - opencode\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if !slices.Equal(reply.Harnesses, []string{"opencode"}) {
		t.Errorf("harnesses = %v, want the image's own declaration [opencode]", reply.Harnesses)
	}
}

// And the default image declares nothing, which is not "no harnesses" but "no
// narrowing" — the same empty-means-everything rule the hub applies, so the
// dialog and the hub cannot disagree about the image's harnesses.
func TestProbeCarriesNoHarnessesForTheDefaultImage(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "# the default image, which carries them all\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if len(reply.Harnesses) != 0 {
		t.Errorf("harnesses = %v, want none declared", reply.Harnesses)
	}
}

func TestProbeSaysAProjectWithoutConfigIsIneligible(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if !reply.Capable || reply.Eligible {
		t.Errorf("capable = %t, eligible = %t, want capable only", reply.Capable, reply.Eligible)
	}
}

func TestProbeFailsOnAMalformedConfig(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "no_such_key: true\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure == nil {
		t.Fatalf("probe answered %+v, want a failure", reply)
	}
	if reply.Failure.Stage != "config read or parse" {
		t.Errorf("stage = %q, want config read or parse", reply.Failure.Stage)
	}
	if !strings.Contains(reply.Failure.Error, "no_such_key") {
		t.Errorf("error = %q, want the invalid field", reply.Failure.Error)
	}
}

func TestProbeNamesTheCapabilityReasonForAnEligibleProjectOnAnIncapableNode(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "# opted in, on a node that cannot honour it\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, false)

	reply := probe(t, server, "acme/widgets", root)

	// An answer, not a failure: the dialog names the node's capability
	// reason rather than a probe that broke.
	if reply.Failure != nil {
		t.Fatalf("probe failed %+v, want an incapable answer", reply.Failure)
	}
	if reply.Capable || !reply.Eligible {
		t.Errorf("capable, eligible = %v, %v; want false, true", reply.Capable, reply.Eligible)
	}
	// Not just "no": the capability report's reason rides the answer, so an
	// eligible project on a broken or unsupported node names its fix.
	if !strings.Contains(reply.Reason, "this build has no sandbox support") {
		t.Errorf("reason = %q, want the capability reason in it", reply.Reason)
	}
}

func TestProbeNamesTheRestartWhenTheRuntimeArrivedAfterStartup(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "# opted in\n")

	// The artifact checks say healthy — the runtime arrived after the daemon
	// came up — but no manager was wired at startup, so the node must not
	// report a ready it cannot honour.
	api := nodeAPI(t, &projects.Checkout{Dir: root})
	api.Node.UseSandboxCapability(func() protocol.SandboxCapability {
		return protocol.SandboxCapability{Supported: true, Healthy: true}
	})
	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed %+v, want an incapable answer naming the restart", reply.Failure)
	}
	if reply.Capable {
		t.Error("probe says capable, but the manager is not wired")
	}
	if !strings.Contains(reply.Reason, "restart the node") {
		t.Errorf("reason = %q, want it to name the restart", reply.Reason)
	}
}

func TestProbeAnswersNeitherCapableNorEligibleForAnIneligibleProjectOnAnIncapableNode(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "")
	server := probeAPI(t, &projects.Checkout{Dir: root}, false)

	reply := probe(t, server, "acme/widgets", root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Capable || reply.Eligible {
		t.Errorf("capable = %t, eligible = %t, want neither",
			reply.Capable, reply.Eligible)
	}
}

func TestProbeClonesAMissingCheckoutFirst(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")

	// A clone that leaves an opted-in checkout behind, so the probe's answer
	// proves the config was read from what the clone produced.
	script := filepath.Join(t.TempDir(), "gh")
	clone := "#!/bin/sh\nmkdir -p \"$2/.distributed\"\n" +
		"echo '# cloned opt-in' >\"$2/.distributed/sandbox.yaml\"\n"
	if err := os.WriteFile(script, []byte(clone), 0o755); err != nil {
		t.Fatalf("write the fake gh: %v", err)
	}

	server := probeAPI(t, &projects.Checkout{Dir: root, Argv: []string{script}}, true)

	resp := do(t, server, http.MethodPost, "/sandbox-probes", map[string]any{
		"project": protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/widgets"}, "clone": true,
		"effectiveSandboxConfig": protocol.EffectiveSandboxConfig{YAML: []byte("{}\n")},
	})
	var reply probeReply
	decodeBody(t, resp, http.StatusOK, &reply)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if !reply.Capable || !reply.Eligible {
		t.Errorf("capable = %t, eligible = %t, want both", reply.Capable, reply.Eligible)
	}
	if want := filepath.Join(root, "github.com", "acme", "widgets"); reply.Dir != want {
		t.Errorf("dir = %q, want %q", reply.Dir, want)
	}
}

func TestProbeReportsACloneThatFailed(t *testing.T) {
	script := filepath.Join(t.TempDir(), "gh")
	clone := "#!/bin/sh\necho 'no such repository' >&2\nexit 1\n"
	if err := os.WriteFile(script, []byte(clone), 0o755); err != nil {
		t.Fatalf("write the fake gh: %v", err)
	}

	server := probeAPI(t,
		&projects.Checkout{Dir: t.TempDir(), Argv: []string{script}}, true)

	reply := probe(t, server, "acme/widgets")

	if reply.Failure == nil {
		t.Fatalf("probe answered %+v, want a failure", reply)
	}
	if reply.Failure.Stage != "checkout clone" {
		t.Errorf("stage = %q, want checkout clone", reply.Failure.Stage)
	}
	// The real reason, not a summary: the clone's own words are what the
	// operator needs to fix it.
	if !strings.Contains(reply.Failure.Error, "no such repository") {
		t.Errorf("error = %q, want the clone's own output in it", reply.Failure.Error)
	}
}

// The probe caches nothing: two probes of one checkout answer differently when
// the checkout changed in between, which is the whole reason the dialog asks
// again every time it opens.
func TestProbeReadsTheCheckoutAfreshEveryTime(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "widgets", "")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	first := probe(t, server, "acme/widgets", root)
	if first.Failure != nil || first.Eligible {
		t.Fatalf("first probe = %+v, want an ineligible success", first)
	}

	if err := os.MkdirAll(filepath.Join(dir, ".distributed"), 0o755); err != nil {
		t.Fatalf("mkdir .distributed: %v", err)
	}
	file := filepath.Join(dir, ".distributed", "sandbox.yaml")
	if err := os.WriteFile(file, []byte("# opted in now\n"), 0o644); err != nil {
		t.Fatalf("write sandbox.yaml: %v", err)
	}

	second := probe(t, server, "acme/widgets", root)
	if second.Failure != nil {
		t.Fatalf("second probe failed: %+v", *second.Failure)
	}
	if !second.Eligible {
		t.Error("the opt-in written between probes did not reach the second answer")
	}
}

// SBX-07.10 and SBX-21.2: the preflight answers three dimensions, not one.
// Sandbox capability is the node's, build is whether a project Dockerfile could be built
// here, and image is whether the image the project selects resolves from this
// node. The Dockerfile path travels with them, because a warning about host
// Docker belongs only where a build is what will happen.
func TestProbeReportsBuildAndImageBesidePlacement(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "onimage", "image: ghcr.io/acme/widgets:latest\nharnesses:\n  - opencode\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/onimage", root)
	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Dockerfile != "" {
		t.Errorf("dockerfile = %q on a project that declares an image", reply.Dockerfile)
	}
	// The idle manager resolves any reference, so the image dimension is
	// available; no builder is wired on this node, so the build one is not, and
	// it says which fix that is.
	if reply.Image == nil || !reply.Image.Available {
		t.Errorf("image = %+v, want the resolvable reference to be available", reply.Image)
	}
	if reply.Build == nil || reply.Build.Available ||
		!strings.Contains(reply.Build.Reason, "no host Docker builder configured") {
		t.Errorf("build = %+v, want unavailable and naming the missing builder", reply.Build)
	}
}

// A project that declares a Dockerfile says so, and selects no image: what
// boots is what the build makes. The image dimension is not asked, and absence
// is this probe's word for that — never a bare no about an image nobody
// selected.
func TestProbeCarriesADeclaredDockerfileAndAsksNoImageQuestion(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "built", "build:\n  dockerfile: docker/dev.Dockerfile\nharnesses:\n  - claude-code\n")
	if err := os.MkdirAll(filepath.Join(dir, "docker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker", "dev.Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probe(t, server, "acme/built", root)
	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Dockerfile != "docker/dev.Dockerfile" {
		t.Errorf("dockerfile = %q, want the declared path", reply.Dockerfile)
	}
	if reply.Image != nil {
		t.Errorf("image = %+v, want no image question at all for a Dockerfile project", reply.Image)
	}
	// The build dimension is the question for such a project, and it is asked.
	if reply.Build == nil {
		t.Error("build = nil; a Dockerfile project's build is exactly what the probe must answer")
	}
}

// The image dimension answers whether the image the project selects is already
// in this node's runtime cache, and nothing more: it makes no registry call,
// because whether a registry will serve a reference is not knowable in the time
// a create dialog waits, and the credential a pull would use is the hub's.
//
// So "not available" here is "not here yet, preparation pulls it first" — which
// is ordinary, and the reason says so rather than reading as a fault.
func TestProbeSaysWhenTheSelectedImageIsNotOnThisNodeYet(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "image: ghcr.io/acme/widgets:1\nharnesses:\n  - opencode\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true, "ghcr.io/acme/widgets:1")

	reply := probe(t, server, "acme/widgets", root)
	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Image == nil || reply.Image.Available {
		t.Fatalf("image = %+v, want the uncached reference reported as not here yet", reply.Image)
	}
	if !strings.Contains(reply.Image.Reason, "ghcr.io/acme/widgets:1") ||
		!strings.Contains(reply.Image.Reason, "preparation pulls it first") {
		t.Errorf("image reason = %q, want the reference and what happens next", reply.Image.Reason)
	}
	// Eligibility is untouched by it: a topic can be created and will pull.
	if !reply.Capable || !reply.Eligible {
		t.Errorf("capable=%v eligible=%v; an unpulled image is not a refusal", reply.Capable, reply.Eligible)
	}
}

// The default is what a project selects when it names no image, so
// that is the repository the dimension asks about — the repository alone,
// because which version the hub will pin a topic to is not known before the
// topic exists. The answer also says outright that this project boots the
// default image, which is what decides whether creating it names a version.
func TestProbeAsksAboutTheDefaultImageWhenTheProjectNamesNone(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "# the default image\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true,
		protocol.SandboxImageRepository)

	reply := probe(t, server, "acme/widgets", root)
	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Image == nil || reply.Image.Available ||
		!strings.Contains(reply.Image.Reason, protocol.SandboxImageRepository) {
		t.Fatalf("image = %+v, want the default image named", reply.Image)
	}
	if strings.Contains(reply.Image.Reason, ":latest") {
		t.Errorf("image reason = %q, want no moving tag", reply.Image.Reason)
	}
}

// A probe that was told not to clone answers about a checkout that is not
// there without making one: the project details page asks every connected node
// this, and opening it must not clone the repository on each of them.
func TestProbeWithoutCloneLeavesAMissingCheckoutAlone(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")

	// The same fake gh the cloning test uses, plus a mark on disk: if the probe
	// ran it, the mark is there to find.
	scripts := t.TempDir()
	script := filepath.Join(scripts, "gh")
	ran := filepath.Join(scripts, "ran")
	clone := "#!/bin/sh\ntouch " + ran + "\nmkdir -p \"$2/.distributed\"\n" +
		"echo '# cloned opt-in' >\"$2/.distributed/sandbox.yaml\"\n"
	if err := os.WriteFile(script, []byte(clone), 0o755); err != nil {
		t.Fatalf("write the fake gh: %v", err)
	}

	server := probeAPI(t, &projects.Checkout{Dir: root, Argv: []string{script}}, true)

	reply := probeAsking(t, server, "acme/widgets", false)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the clone ran: stat %s = %v", ran, err)
	}
	if _, err := os.Stat(filepath.Join(root, "github.com", "acme", "widgets")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a checkout appeared under %s: stat = %v", root, err)
	}
	// An empty dir is the wire's "not checked out here". Eligibility is false
	// because no config was read, and capability is this node's own fact,
	// answered without any checkout at all.
	if reply.Dir != "" {
		t.Errorf("dir = %q, want empty: nothing is checked out here", reply.Dir)
	}
	if reply.Eligible {
		t.Error("eligible on a checkout that is not there")
	}
	if !reply.Capable {
		t.Error("capable = false on a node with a wired sandbox manager")
	}
}

// A checkout that is already there is read in place, clone or no clone: the
// flag is about making one, never about reading one.
func TestProbeWithoutCloneReadsACheckoutThatIsThere(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "widgets", "# opted in\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	reply := probeAsking(t, server, "acme/widgets", false, root)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if !reply.Capable || !reply.Eligible {
		t.Errorf("capable = %t, eligible = %t, want both", reply.Capable, reply.Eligible)
	}
	if reply.Dir != dir {
		t.Errorf("dir = %q, want %q", reply.Dir, dir)
	}
}

// And capability is answered on that path from the node's own report, so a
// node that cannot sandbox says so about a project it does not have either.
func TestProbeWithoutCloneAnswersCapabilityForAnAbsentCheckout(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	server := probeAPI(t, &projects.Checkout{Dir: root}, false)

	reply := probeAsking(t, server, "acme/widgets", false)

	if reply.Failure != nil {
		t.Fatalf("probe failed: %+v", *reply.Failure)
	}
	if reply.Capable || reply.Eligible || reply.Dir != "" {
		t.Errorf("capable = %t, eligible = %t, dir = %q; want none of them",
			reply.Capable, reply.Eligible, reply.Dir)
	}
}

// One meaning of capable on the route: it is a wired sandbox manager, the same
// fact ProbeSandbox reports, whatever the health report says beside it. A node
// whose runtime went unhealthy under it answers the same for a checkout it has
// and a checkout it does not.
func TestProbeAnswersOneCapableWhateverTheHealthReportSays(t *testing.T) {
	root := t.TempDir()
	checkoutOf(t, root, "widgets", "# opted in\n")
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)

	// The manager stays wired; the report turns unhealthy under it, which is a
	// runtime that broke while the node served.
	unhealthy := probeAPIUnhealthy(t, root)

	probed := probe(t, server, "acme/widgets", root)
	if probed.Failure != nil {
		t.Fatalf("probe failed: %+v", *probed.Failure)
	}

	absent := probeAsking(t, unhealthy, "acme/nothing-here", false)
	if absent.Failure != nil {
		t.Fatalf("probe failed: %+v", *absent.Failure)
	}
	if absent.Dir != "" {
		t.Fatalf("dir = %q, want empty: nothing is checked out here", absent.Dir)
	}
	if absent.Capable != probed.Capable {
		t.Errorf("capable = %t for a checkout that is not there, %t for one that is",
			absent.Capable, probed.Capable)
	}
}

// probeAPIUnhealthy is a node with a manager wired and a health report that
// says the runtime is broken.
func probeAPIUnhealthy(t *testing.T, root string) *httptest.Server {
	t.Helper()

	api := nodeAPI(t, &projects.Checkout{Dir: root})
	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	api.Node.UseSandbox(idleSandbox{}, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{}, nil
		})
	api.Node.UseSandboxCapability(func() protocol.SandboxCapability {
		return protocol.SandboxCapability{Supported: true, Reason: "the runtime is not answering"}
	})

	server := httptest.NewServer(api.Handler())
	t.Cleanup(server.Close)

	return server
}

// A lookup that could not be made is its own stage: nothing was cloned, and
// saying a clone failed would send the operator after the wrong thing.
func TestProbeWithoutCloneNamesTheLookupStage(t *testing.T) {
	server := probeAPI(t, &projects.Checkout{Dir: t.TempDir()}, true)

	reply := probeAsking(t, server, "not-a-repository", false)

	if reply.Failure == nil {
		t.Fatalf("probe answered %+v, want a failure", reply)
	}
	if reply.Failure.Stage != "checkout lookup" {
		t.Errorf("stage = %q, want checkout lookup", reply.Failure.Stage)
	}
	if !strings.Contains(reply.Failure.Error, "not-a-repository") {
		t.Errorf("error = %q, want it to name the repository it refused", reply.Failure.Error)
	}
}

func TestProbeRegistryDiscoveryReadsLocalInputsAndRetriesWithoutClone(t *testing.T) {
	root := t.TempDir()
	dir := checkoutOf(t, root, "widgets", `
image: image.example/project:latest
build:
  dockerfile: .distributed/Dockerfile
harnesses: [claude-code]
integrations:
  registries:
    - host: mapping.example
      gcp:
        serviceAccount: image-reader@example-project.iam.gserviceaccount.com
`)
	server := probeAPI(t, &projects.Checkout{Dir: root}, true)
	missing := probeAsking(t, server, "acme/widgets", false, root)
	if missing.Failure == nil || missing.Failure.Stage != "config read or parse" || !strings.Contains(missing.Failure.Error, "Dockerfile") {
		t.Fatalf("missing Dockerfile = %+v", missing)
	}
	file := filepath.Join(dir, ".distributed", "Dockerfile")
	if err := os.WriteFile(file, []byte("ARG BASE\nFROM ${BASE}\nFROM static.example/base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	reply := probeAsking(t, server, "acme/widgets", false, root)
	if reply.Failure != nil {
		t.Fatalf("retry failed: %+v", reply.Failure)
	}
	discovery := reply.RegistryDiscovery
	if discovery.Mode != "combined" || discovery.Image != "image.example/project:latest" || discovery.Dockerfile != ".distributed/Dockerfile" {
		t.Fatalf("discovery context = %+v", discovery)
	}
	if !slices.Equal(reply.RegistryHosts, []string{"image.example", "static.example"}) || len(reply.Integrations.Registries) != 1 || reply.Integrations.Registries[0].Host != "mapping.example" {
		t.Fatalf("discovery conflated detected hosts and mappings: %+v", reply)
	}
	if len(discovery.Diagnostics) != 2 {
		t.Fatalf("diagnostics = %+v", discovery.Diagnostics)
	}
	d := discovery.Diagnostics[1]
	if d.Severity != "warning" || d.Code != "missing_arg" || d.Message == "" || d.File != ".distributed/Dockerfile" || d.Line != 2 || d.Instruction != "FROM" || d.Reference != "${BASE}" || d.Argument != "BASE" || !strings.Contains(d.Remediation, "build.args.BASE") {
		t.Fatalf("missing argument wire diagnostic = %+v", d)
	}
	if err := os.WriteFile(file, []byte("ARG BASE=resolved.example/base\nFROM ${BASE}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rechecked := probeAsking(t, server, "acme/widgets", false, root)
	if rechecked.Failure != nil || !slices.Equal(rechecked.RegistryHosts, []string{"image.example", "resolved.example"}) {
		t.Fatalf("local Dockerfile change was not observed: %+v", rechecked)
	}
	if len(rechecked.RegistryDiscovery.Diagnostics) != 1 || rechecked.RegistryDiscovery.Diagnostics[0].Severity != "info" {
		t.Fatalf("fixed build retained an actionable warning: %+v", rechecked.RegistryDiscovery)
	}
}

func TestProbeWithoutCheckoutServiceNamesTheRequestedStage(t *testing.T) {
	server := probeAPI(t, nil, true)
	for _, clone := range []bool{false, true} {
		reply := probeAsking(t, server, "acme/widgets", clone)
		stage := "checkout lookup"
		if clone {
			stage = "checkout clone"
		}
		if reply.Failure == nil || reply.Failure.Stage != stage {
			t.Fatalf("clone=%v: failure = %+v, want %s", clone, reply.Failure, stage)
		}
	}
}
