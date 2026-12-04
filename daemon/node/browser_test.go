package node_test

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// A real helper executable over a real loopback guest listener, with the Vault
// bearer a topic terminal actually received. Hub persistence is covered in
// hubd and opening in the hub's component tests.
func TestBrowserHelperReportsAsTheTopicOfItsVaultBearer(t *testing.T) {
	helper := filepath.Join(t.TempDir(), "distributed-browser")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", helper, "../cmd/distributed-browser")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v\n%s", err, output)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	captured := filepath.Join(t.TempDir(), "credentials")
	script := `printf '%s' "$DISTRIBUTED_VAULT_TOKEN" >"` + captured + `.tmp" && mv "` + captured + `.tmp" "` + captured + `"
exec cat`
	manager := newRecordingSandbox()
	manager.guestShell = hostShell{}
	manager.wrap = func(string, []string, string) ([]string, bool) { return []string{bash, "-c", script}, true }
	n := nodeWith(t, node.Config{Env: []string{"PATH=" + os.Getenv("PATH")}})
	n.UseSandbox(manager, catalog(t), tokenFor("clone"), registryFor("registry"))
	reports := make(chan protocol.BrowserReport, 4)
	var reject atomic.Bool
	n.UseBrowser(func(_ context.Context, report protocol.BrowserReport) error {
		if reject.Load() {
			return errors.New("not accepted")
		}
		reports <- report
		return nil
	})
	checkout := sandboxedCheckout(t)
	prepareSandboxLifecycle(t, n, "tpc_browser", checkout)
	awaitPrep(t, n, "tpc_browser", "ready")
	openTopicTerminal(t, n, "tpc_browser")
	vaultToken := waitForFile(t, captured)
	if vaultToken == "" {
		t.Fatal("precondition: the topic terminal received no Vault bearer")
	}

	api := &httpapi.Server{Node: n, Token: "hub-token"}
	guest := httptest.NewServer(api.GuestHandler())
	t.Cleanup(guest.Close)
	const url = "https://example.com/authorize?secret=do-not-print"
	invoke := func(env ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), helper, url)
		cmd.Env = append([]string{"DISTRIBUTED_ENDPOINT=" + guest.URL}, env...)
		output, err := cmd.CombinedOutput()
		if strings.Contains(string(output), "do-not-print") || strings.Contains(string(output), vaultToken) {
			t.Fatalf("helper disclosed request secrets: %q", output)
		}
		return string(output), err
	}
	if output, err := invoke("DISTRIBUTED_VAULT_TOKEN=" + vaultToken); err != nil || output != "" {
		t.Fatalf("helper success: %v, %q", err, output)
	}
	report := <-reports
	if report.TopicID != "tpc_browser" || report.Request.URL != url || protocol.ValidateBrowserRequestID(report.Request.ID) != nil {
		t.Fatalf("report = %+v", report)
	}
	for _, env := range [][]string{nil, {"DISTRIBUTED_VAULT_TOKEN=vlt_unissued"}, {"DISTRIBUTED_VAULT_TOKEN=hub-token"}} {
		if output, err := invoke(env...); err == nil || output == "" {
			t.Fatalf("helper without the topic bearer succeeded: %q", output)
		}
	}
	reject.Store(true)
	if output, err := invoke("DISTRIBUTED_VAULT_TOKEN=" + vaultToken); err == nil || !strings.Contains(output, "HTTP 502") {
		t.Fatalf("hub refusal was not visible: %v %q", err, output)
	}
	if len(reports) != 0 {
		t.Fatalf("refused requests were reported: %d", len(reports))
	}
}
