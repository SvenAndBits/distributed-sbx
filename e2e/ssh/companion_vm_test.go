//go:build sandboxvm && sandboxssh

package sshproof

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

// Scheduled by sandbox-ssh-production. Builds and imports an actual OCI image
// through the production node, then drives both resets through the operator API.
// The environment probe replaces only the inaccessible paid model dependency.
func TestHubCompanionProductionLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	pat := strings.TrimSpace(RequireEnv(t, "DISTRIBUTED_DEMO_PAT"))
	slug := strings.TrimSpace(RequireEnv(t, "DISTRIBUTED_DEMO_REPO"))
	for _, args := range [][]string{{"version"}, {"buildx", "version"}} {
		if output, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
			t.Fatalf("real host Docker and buildx are required: %v\n%s", err, output)
		}
	}
	sandboxtest.Require(t)
	hub := NewHub(t)
	// Use the real registry for catalog pinning and FROM preflight as well as
	// BuildKit. The catalog-only registry fixture cannot supply image blobs.
	hub.API.RegistryOrigins = nil
	// The default image's package is public: the hub lists it and the node
	// pulls it without a credential. The fixture hub's credential opens the
	// loopback registry only, and ghcr.io would refuse it.
	if err := hub.Store.ClearRegistryCredential(ctx, "ghcr.io"); err != nil {
		t.Fatal(err)
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "companion production proof")
	if err != nil {
		t.Fatal(err)
	}
	key := hub.Import(t, pem.EncodeToMemory(block), "companion signing")
	hub.Settings(t, sshkeys.Settings{AuthenticationKeyID: key.ID, SigningKeyID: key.ID, CommitterName: "Companion proof", CommitterEmail: "proof@example.test"})
	// Resolve the operator's current published default once, then keep that
	// immutable tag across resets.
	images, err := hub.API.SandboxImageVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	base := protocol.SandboxImageRepository + ":" + images.Current
	recipe := companionDockerfile(base, "one")
	project := Project{HubDockerfile: recipe, Expose: []string{terraformProjectDir}, Stage: func(t *testing.T, ctx context.Context, checkout string) {
		if err := os.Mkdir(filepath.Join(checkout, terraformProjectDir), 0o755); err != nil {
			t.Fatal(err)
		}
		payload, err := os.OpenFile(filepath.Join(checkout, companionPayload), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := payload.WriteString(companionPayloadContent)
		closeErr := payload.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("stage checkout payload: write=%v close=%v", writeErr, closeErr)
		}
	}}
	environmentProject(&project)
	project.Env["COMPANION_RUNTIME"] = "runtime-one"
	production := NewProductionSandbox(t, ctx, hub, slug, pat, &project)
	projectPath := "/api/project-config/" + strconv.FormatInt(production.ProjectID, 10)
	checkDrift := func(build, runtime bool) {
		t.Helper()
		var drift api.TopicConfigDriftResponse
		if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/topics/"+production.TopicID+"/config-drift", nil, http.StatusOK), &drift); err != nil {
			t.Fatal(err)
		}
		if !drift.BuildKnown || drift.BuildChanged != build || drift.RuntimeChanged != runtime || drift.Changed != (build || runtime) {
			t.Fatalf("companion drift: %+v; want build=%t runtime=%t", drift, build, runtime)
		}
	}
	checkRuntime := func(want string) {
		t.Helper()
		production.CheckAPILaunchEnvironment(t, ctx)
		data, err := production.Sandbox.FS().Read(ctx, production.WorkDir+"/.ssh-env-session.json")
		if err != nil {
			t.Fatal(err)
		}
		var facts struct {
			CompanionRuntime string `json:"companionRuntime"`
		}
		if err := json.Unmarshal(data, &facts); err != nil {
			t.Fatal(err)
		}
		if facts.CompanionRuntime != want {
			t.Fatalf("real session process runtime = %q, want %q", facts.CompanionRuntime, want)
		}
	}
	production.checkCompanionImage(t, ctx, "one", "two")
	checkDrift(false, false)
	var bundle store.ProjectConfig
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, projectPath, nil, http.StatusOK), &bundle); err != nil {
		t.Fatal(err)
	}
	bundle.Dockerfile = companionDockerfile(base, "two")
	saveCompanionBundle(t, ctx, hub, production.ProjectID, bundle)
	checkDrift(true, false)
	checkRuntime("runtime-one")
	// Observe the runtime-only edit through a real API-created session and its
	// consumer environment request, not only the hub's desired configuration.
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, projectPath, nil, http.StatusOK), &bundle); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bundle.YAML, "runtime-one") {
		t.Fatal("initial bundle omitted runtime setting")
	}
	bundle.YAML = strings.ReplaceAll(bundle.YAML, "runtime-one", "runtime-two")
	saveCompanionBundle(t, ctx, hub, production.ProjectID, bundle)
	checkDrift(true, true)
	production.RestartVM(t, ctx)
	production.checkCompanionImage(t, ctx, "one", "two")
	checkDrift(true, false)
	checkRuntime("runtime-two")
	snapshot, found, err := hub.Store.Lifecycle(ctx, production.TopicID)
	if err != nil || !found {
		t.Fatal("missing lifecycle before Recreate")
	}
	body, err := json.Marshal(api.ResetTopicRequest{Mode: "hard", ExpectedRevision: snapshot.Revision})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPost, "/api/topics/"+production.TopicID+"/reset", body, http.StatusNoContent)
	var lifecycle protocol.TopicLifecycle
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/topics/"+production.TopicID+"/lifecycle", nil, http.StatusOK), &lifecycle); err != nil {
		t.Fatal(err)
	}
	if lifecycle.Operation == nil || lifecycle.Operation.ID == "" || lifecycle.Revision <= snapshot.Revision || lifecycle.Generation <= production.Generation {
		t.Fatal("Recreate did not establish a new operation and generation")
	}
	production.waitOperation(t, ctx, lifecycle.Operation.ID)
	production.Generation = lifecycle.Generation
	production.Attach(t, ctx)
	production.checkCompanionImage(t, ctx, "two", "one")
	checkDrift(false, false)
	checkRuntime("runtime-two")
}
