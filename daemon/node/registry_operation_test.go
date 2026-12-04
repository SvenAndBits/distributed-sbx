package node

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/builtimage"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/projectimage"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// Hold the node's deferred credential source while the build runs. The
// builder's own cancellation is covered in dockerbuild; this fixture checks
// which lifecycle authority the retained request names.
type retainedRegistryBuild struct{ requests chan projectimage.Request }

func (*retainedRegistryBuild) Available() error { return nil }

func (b *retainedRegistryBuild) Digest(ctx context.Context, req projectimage.Request) (string, error) {
	b.requests <- req
	<-ctx.Done()
	return "", ctx.Err()
}

// Export cannot run: the phase above never answers a digest.
func (*retainedRegistryBuild) Export(context.Context, projectimage.Request) (*projectimage.Archive, error) {
	return nil, errors.New("a cancelled build exported an image")
}

func (*retainedRegistryBuild) Import(context.Context, string, string, func(string)) error {
	return errors.New("a cancelled build exported an image")
}

func TestCancelledBuildCannotBorrowLaterOperation(t *testing.T) {
	n := internalNode(t)
	store := &AcceptanceStore{Dir: t.TempDir()}
	n.UseLifecycleCustody(store, nil)
	const topic = "tpc_operation"
	if err := store.Accept(topic, Acceptance{OperationID: "op_old", Kind: string(protocol.OperationPrepare), Generation: 1, Daemon: n.InstanceID()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Run(topic, "op_old"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	companion := &protocol.SandboxDockerfile{Path: "Dockerfile", Bytes: []byte("FROM registry.example/base\n")}
	id := int64(101)
	p := &sandboxPrep{status: prepPreparing, generation: 1, vaultOperationID: "op_old", cancel: cancel, effective: &protocol.EffectiveSandboxConfig{Dockerfile: companion}, project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://github.com", Namespace: "acme/api", UpstreamID: &id}}
	n.prep[topic] = p
	builder := &retainedRegistryBuild{requests: make(chan projectimage.Request, 1)}
	n.UseProjectImages(builder)
	n.UseBuiltImages(&builtimage.Index{Path: filepath.Join(t.TempDir(), builtimage.FileName)})
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, "Dockerfile"), []byte("FROM local.example/base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &sandbox.Config{
		Build: &sandbox.Build{Dockerfile: "Dockerfile"}, Harnesses: []string{"claude-code"},
		Integrations: vault.Config{Registries: []vault.Registry{{Host: "registry.example", GCP: vault.GCPIdentity{ServiceAccount: "image-reader@example-project.iam.gserviceaccount.com"}}}},
	}
	var requestedOperation string
	var requestedHost string
	registry := func(_ context.Context, requestedTopic, operationID, host string, requireVault bool) (RegistryCredential, error) {
		requestedOperation = operationID
		requestedHost = host
		if requestedTopic != topic || host != "registry.example" || !requireVault {
			return RegistryCredential{}, errors.New("wrong registry authority")
		}
		record, _, err := store.Read(topic)
		if err != nil {
			return RegistryCredential{}, err
		}
		if record.Current == nil || record.Current.OperationID != operationID {
			return RegistryCredential{}, errors.New("not the current accepted operation")
		}
		return RegistryCredential{Username: "oauth2accesstoken", Token: "derived", Present: true}, nil
	}
	finished := make(chan bool, 1)
	go func() { finished <- n.buildProjectImage(ctx, &scriptedGuest{}, topic, checkout, cfg, nil, registry, p) }()
	var queued projectimage.Request
	select {
	case queued = <-builder.requests:
	case <-ctx.Done():
		t.Fatal("the build never started")
	}
	if !bytes.Equal(queued.DockerfileBytes, companion.Bytes) {
		t.Fatal("build request did not select the stamped recipe")
	}
	companion.Bytes[0] = '#'
	if string(queued.DockerfileBytes) != "FROM registry.example/base\n" {
		t.Fatal("build request did not retain an independent recipe snapshot")
	}
	cancel()
	if succeeded := <-finished; succeeded {
		t.Fatal("the cancelled build succeeded")
	}
	if err := store.Complete(topic, LastApplied{OperationID: "op_old", Generation: 1, Outcome: "failed", AppliedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Accept(topic, Acceptance{OperationID: "op_new", Kind: string(protocol.OperationPrepare), Generation: 1, Daemon: n.InstanceID()}); err != nil {
		t.Fatal(err)
	}
	_, cancelNew := context.WithCancel(t.Context())
	defer cancelNew()
	n.prep[topic] = &sandboxPrep{status: prepPreparing, generation: 1, vaultOperationID: "op_new", cancel: cancelNew}
	// Exercise the retained request with a live transport context. Even a late
	// request that escapes local cancellation must still name its original job.
	if auths, err := queued.AuthSource(t.Context()); err == nil || len(auths) != 0 {
		t.Fatal("the old request borrowed the later operation's credentials")
	}
	if requestedOperation != "op_old" {
		t.Fatalf("the retained request was retargeted to %q", requestedOperation)
	}
	if requestedHost != "registry.example" {
		t.Fatalf("build credentials scanned the local recipe: host = %q", requestedHost)
	}
	credential, err := n.registryCredential(t.Context(), topic, "op_new", "registry.example", cfg, registry)
	if err != nil || !credential.Present {
		t.Fatalf("current operation cannot obtain its own credential: %v", err)
	}
}
