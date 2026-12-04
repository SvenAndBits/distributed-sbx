package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/internal/testexec"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault"
)

// sandboxTopic is a node whose sandbox manager is the ready fake, with one
// reattached sandbox topic, the guest listener in front of it, and the topic's
// Vault bearer as a terminal in the topic received it.
func sandboxTopic(t *testing.T, topic string) (api *httpapi.Server, guest *httptest.Server, bearer string) {
	t.Helper()
	return sandboxTopicOn(t, topic, readySandbox{Files: &recordingFiles{}, Topics: []string{topic}, Shell: hostShell{}})
}

// sandboxTopicOn is sandboxTopic over manager, which must reattach topic and
// run guest argv on this machine as readySandbox does.
func sandboxTopicOn(t *testing.T, topic string, manager node.SandboxManager) (api *httpapi.Server, guest *httptest.Server, bearer string) {
	t.Helper()

	api = nodeAPI(t, nil)
	api.Node.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
	cat, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatalf("DefaultCatalog: %v", err)
	}
	api.Node.UseSandbox(manager, cat,
		func(context.Context, string) (node.CloneCredential, error) {
			return node.CloneCredential{Repo: "acme/widgets", Token: "ghp_test", Present: true}, nil
		},
		func(context.Context, string, string, string, bool) (node.RegistryCredential, error) {
			return node.RegistryCredential{Username: "acme", Token: "dckr_pat", Present: true}, nil
		})
	if err := api.Node.ReconcileSandboxes(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	main := httptest.NewServer(api.Handler())
	t.Cleanup(main.Close)
	guest = httptest.NewServer(api.GuestHandler())
	t.Cleanup(guest.Close)

	checkout := checkoutOf(t, t.TempDir(), "widgets", "# sandboxed\n")
	stamp := guestFilesStamp(t, checkout)
	inventory := api.Node.LifecycleInventory(t.Context(), protocol.LifecycleQuery{Topics: []protocol.LifecycleTopicQuery{{TopicID: topic, Generation: 0, Dir: checkout, EffectiveSandboxConfig: stamp}}})
	if len(inventory.Reports) != 1 || inventory.Reports[0].Evidence != protocol.LifecycleEvidenceLegacy {
		t.Fatalf("reconnect did not identify the legacy guest fixture: %+v", inventory)
	}
	// The readySandbox fake runs the guest argv on this machine, so the
	// terminal's shell is this script, with the environment the guest wrapper
	// would carry.
	bearerAt := filepath.Join(t.TempDir(), "vault-token")
	shell := filepath.Join(t.TempDir(), "shell")
	testexec.Write(t, shell, "#!/bin/sh\nprintf %s \"$DISTRIBUTED_VAULT_TOKEN\" >"+bearerAt+".tmp && mv "+bearerAt+".tmp "+bearerAt+"\nexec cat\n")
	term, err := api.Node.OpenTerminal(protocol.TerminalOpenCommand{TopicID: topic, Shells: protocol.ShellList{Entries: []protocol.ShellEntry{{
		Kind: protocol.ShellCustom, Enabled: true, Paths: []string{shell},
	}}}})
	if err != nil {
		t.Fatalf("open terminal: %v", err)
	}
	// This directory was registered after node.Close, so end the shell before
	// TempDir removes it.
	t.Cleanup(func() {
		if err := api.Node.CloseTerminal(term.ID, true); err != nil && !errors.Is(err, node.ErrNotFound) {
			t.Errorf("close terminal %s: %v", term.ID, err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(bearerAt); err == nil && len(raw) > 0 {
			return api, guest, string(raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the terminal did not receive the topic Vault bearer")
	return nil, nil, ""
}

// Terraform generation on the guest listener renders for the topic the Vault
// bearer names, relays hubd's refusals unchanged and refuses every caller
// without that bearer, the hub token included.
func TestTopicVaultTerraformAuthenticatesTheTopicVaultBearer(t *testing.T) {
	topic := tag("topic terraform")
	api, guest, bearer := sandboxTopic(t, topic)
	want := []vault.TerraformFile{{Path: "infra/iam.tf", Content: "resource \"google_service_account_iam_member\" \"deploy\" {}\n"}}
	render := func(context.Context, string) ([]vault.TerraformFile, error) { return want, nil }
	api.Node.UseVaultTerraform(func(ctx context.Context, asked string) ([]vault.TerraformFile, error) {
		if asked != topic {
			t.Errorf("rendered topic %q, want the bearer's %q", asked, topic)
		}
		return render(ctx, asked)
	})

	var got vault.TerraformResult
	decodeBody(t, doAs(t, guest, bearer, http.MethodPost, "/vault/terraform", nil), http.StatusOK, &got)
	if !slices.Equal(got.Files, want) {
		t.Fatalf("files = %+v, want %+v", got.Files, want)
	}
	for _, refused := range []string{"", testToken, "vlt_unissued"} {
		decodeBody(t, doAs(t, guest, refused, http.MethodPost, "/vault/terraform", nil), http.StatusUnauthorized, nil)
	}
	refusal := hublink.ResponseError{StatusCode: http.StatusUnprocessableEntity, Problem: "Terraform generation requires a topic with a project"}
	render = func(context.Context, string) ([]vault.TerraformFile, error) { return nil, &refusal }
	var problem protocol.ErrorResponse
	decodeBody(t, doAs(t, guest, bearer, http.MethodPost, "/vault/terraform", nil), refusal.StatusCode, &problem)
	if problem.Error != refusal.Problem {
		t.Fatalf("relayed %q, want hubd's %q", problem.Error, refusal.Problem)
	}
	render = func(context.Context, string) ([]vault.TerraformFile, error) { return nil, errors.New("tunnel closed") }
	decodeBody(t, doAs(t, guest, bearer, http.MethodPost, "/vault/terraform", nil), http.StatusServiceUnavailable, nil)
}

// Fleet discovery on the guest listener accepts the topic's Vault bearer and
// refuses every caller without it. This fixture's topic has no Fleet
// preparation, so an accepted caller is told Fleet is unavailable for the
// topic; daemon/node's Fleet tests cover a prepared listing.
func TestTopicFleetListAuthenticatesTheTopicVaultBearer(t *testing.T) {
	_, guest, bearer := sandboxTopic(t, tag("topic fleet"))

	for _, refused := range []string{"", testToken, "vlt_unissued"} {
		decodeBody(t, doAs(t, guest, refused, http.MethodGet, "/fleet", nil), http.StatusUnauthorized, nil)
	}
	var problem protocol.ErrorResponse
	decodeBody(t, doAs(t, guest, bearer, http.MethodGet, "/fleet", nil), http.StatusServiceUnavailable, &problem)
	if problem.Error != "fleet is unavailable for this topic; restart the topic" {
		t.Fatalf("accepted caller error = %q", problem.Error)
	}
}
