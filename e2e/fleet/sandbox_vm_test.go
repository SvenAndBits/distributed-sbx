//go:build sandboxvm && fleetvm && (linux || darwin)

package fleetproof_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/fleet"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/api"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"github.com/creack/pty"
)

// TestFleetVM crosses the actual node command, a production default-image VM,
// guest session wrapper/helper, hub agent RPC and stock target sshd. It deliberately
// has no Project.Allow entry for the SSH destination: only Fleet may grant egress.
func TestFleetVM(t *testing.T) {
	t.Run("command-provider", testFleetCommandProvider)
	t.Run("production", testFleetVM)
}

// This fixture-only regression runs without a hypervisor or model. It executes
// the real harness argv with the production guest environment before and
// after a boot-owned temporary tool disappears. The production subtest below
// still owns every actual VM, SSH, credential and firewall assertion.
func testFleetCommandProvider(t *testing.T) {
	contents, err := os.ReadFile(filepath.Join(sshproof.Root(t), "e2e/fleet/testdata/claude"))
	if err != nil {
		t.Fatal(err)
	}
	mounted := filepath.Join(t.TempDir(), "exposed")
	transient := filepath.Join(t.TempDir(), "boot-tmp")
	for _, directory := range []string{mounted, transient} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "claude"), contents, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fixture := filepath.Join(mounted, "claude")
	for _, boot := range []string{"initial", "restarted"} {
		t.Run(boot, func(t *testing.T) {
			if boot == "restarted" {
				if err := os.Remove(filepath.Join(transient, "claude")); err != nil {
					t.Fatal(err)
				}
			}
			bash, err := exec.LookPath("bash")
			if err != nil {
				t.Fatal(err)
			}
			// Decode the same project declaration used by the VM test, then use
			// the production guest composition.
			project := fleetCommandProject(fixture)
			cfg, err := sandbox.Decode([]byte("env:\n  vars:\n    PATH: " + strconv.Quote(project.Env["PATH"]) + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			declared, err := vm.TopicGuestEnv("tpc_provider", cfg, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			guest := vm.GuestEnv("http://127.0.0.1:1", "", "", "xterm", "", declared)
			// Resolve before executing: a regression must never launch an ambient
			// paid Claude. Only the known test script is allowed to run here.
			provider := exec.CommandContext(t.Context(), bash, "--noprofile", "--norc", "-c", "command -v claude")
			provider.Env = []string{"PATH=" + guest["PATH"], "HOME=" + t.TempDir()}
			output, err := provider.CombinedOutput()
			if err != nil || strings.TrimSpace(string(output)) != fixture {
				t.Fatalf("production guest environment selected a different consumer: %v %s", err, output)
			}
			// An operator starts the agent by name in a terminal. Use Bash's exec
			// for that resolution in the composed guest environment, without Go's
			// host-side LookPath.
			argv := []string{"--noprofile", "--norc", "-c", "exec claude"}
			ctx, cancel := context.WithTimeout(t.Context(), sshproof.Timeout)
			defer cancel()
			consumer := exec.CommandContext(ctx, bash, argv...)
			consumer.Env = provider.Env
			consumer.Dir = t.TempDir()
			terminal, err := pty.Start(consumer)
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.Close()
			defer func() {
				if err := consumer.Wait(); err != nil {
					t.Errorf("fixture process failed: %v", err)
				}
			}()
			reader := bufio.NewReader(terminal)
			ready, err := reader.ReadString('\n')
			if err != nil || strings.TrimSpace(ready) != "FLEET_COMMAND_READY "+fixture {
				t.Fatalf("actual harness executable did not become ready: %v %q", err, ready)
			}
			if _, err := terminal.Write([]byte("printf 'FLEET_LOCAL_COMMAND_DONE\\n'; exit 0\n")); err != nil {
				t.Fatal(err)
			}
			done, err := reader.ReadString('\n')
			if err != nil || strings.TrimSpace(done) != "FLEET_LOCAL_COMMAND_DONE" {
				t.Fatalf("actual fixture command failed: %v %q", err, done)
			}
		})
	}
}

// Guest declarations, unlike session Env, survive the host wrapper boundary.
// This affects only this isolated project's sessions, not the installed image
// or the operator's shell configuration.
func fleetCommandProject(fixture string) *sshproof.Project {
	return &sshproof.Project{Env: map[string]string{"PATH": filepath.Dir(fixture) + ":/opt/distributed/bin:/usr/local/bin:/usr/bin:/bin"}}
}

func testFleetVM(t *testing.T) {
	sandboxtest.Require(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	pat := sshproof.RequireEnv(t, "DISTRIBUTED_DEMO_PAT")
	slug := sshproof.RequireEnv(t, "DISTRIBUTED_DEMO_REPO")
	var clock atomic.Pointer[time.Time]
	now := time.Now().UTC()
	initial := now
	clock.Store(&initial)
	waiting := make(chan struct{}, 1)
	var observe atomic.Bool
	hub := sshproof.NewHubWithClock(t, func() time.Time { return *clock.Load() }, func() time.Time {
		if observe.Load() {
			select {
			case waiting <- struct{}{}:
			default:
				// Coalesce clock observations; the reader reloads authoritative
				// requests. Unrelated real node reports must not block on tests.
			}
		}
		return *clock.Load()
	})
	// Git uses an unrelated credential/config/socket throughout preparation.
	gitPrivate, _ := signingKey(t)
	gitKey := hub.Import(t, gitPrivate, "Git commit signing")
	clear(gitPrivate)
	hub.Settings(t, sshkeys.Settings{SigningKeyID: gitKey.ID, CommitterName: "Fleet VM proof", CommitterEmail: "fleet@example.test"})
	private, public := signingKey(t)
	server := startSSHD(t, ctx, public)
	body, err := json.Marshal(struct {
		Revision   uint64 `json:"revision"`
		Label      string `json:"label"`
		PrivateKey string `json:"privateKey"`
	}{0, "Fleet VM credential", string(private)})
	if err != nil {
		t.Fatal(err)
	}
	var inventory api.FleetInventory
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodPost, "/api/fleet/credentials", body, http.StatusOK), &inventory); err != nil {
		t.Fatal(err)
	}
	clear(private)
	clear(body)
	if len(inventory.Credentials) != 1 {
		t.Fatal("Fleet import did not return one public credential")
	}
	commandFixture, err := os.ReadFile(filepath.Join(sshproof.Root(t), "e2e/fleet/testdata/claude"))
	if err != nil {
		t.Fatal(err)
	}
	const guestCommandFixture = vm.HostMount + "/.fleet-proof/claude"
	project := fleetCommandProject(guestCommandFixture)
	project.Fleet = []store.FleetMachineSettings{{Name: "guest-loopback", Aliases: []string{"guest-primary", "sandbox-target"}, Description: "Sandbox SSH machine", Endpoint: vm.RuntimeHostAlias, Port: server.port, Account: server.account, CredentialID: inventory.Credentials[0].ID, HostKey: server.hostKey}}
	project.Expose = []string{".fleet-proof"}
	project.Stage = func(t *testing.T, _ context.Context, checkout string) {
		directory := filepath.Join(checkout, ".fleet-proof")
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		// Only this public test tool is exposed. Explicit modes keep a
		// restrictive host umask from denying the non-root guest access.
		if err := os.Chmod(directory, 0o755); err != nil {
			t.Fatal(err)
		}
		tool := filepath.Join(directory, "claude")
		if err := os.WriteFile(tool, commandFixture, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(tool, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := sshproof.NewProductionSandbox(t, ctx, hub, slug, pat, project)
	if len(p.FleetMachines) != 1 || len(p.FleetMachines[0].NodeIDs) != 1 || p.FleetMachines[0].NodeIDs[0] != p.NodeID {
		t.Fatal("Fleet machine is not eligible only on the actual enrolled node")
	}
	machine := p.FleetMachines[0]
	var shares api.TopicFleetShares
	if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/topics/"+p.TopicID+"/fleet", nil, http.StatusOK), &shares); err != nil {
		t.Fatal(err)
	}
	if len(shares.Shares) != 1 || shares.Shares[0].MachineID != machine.ID || shares.Shares[0].Policy != store.FleetApproval {
		t.Fatal("explicit selection did not default to Require approval")
	}
	connection := p.CommandTerminal(t, ctx, guestCommandFixture, commandFixture)
	list := func() fleet.Listing {
		t.Helper()
		sshproof.Command(t, ctx, connection, sshproof.ShellQuote(vm.LayerFleet)+" list --json > .fleet-list.json && printf 'FLEET_LIST_DONE\\n'", "FLEET_LIST_DONE")
		data := p.Run(t, ctx, "cat .fleet-list.json")
		for _, forbidden := range []string{"PRIVATE KEY", "policy", "approval", "permit"} {
			if strings.Contains(data, forbidden) {
				t.Fatalf("Fleet listing disclosed %s", forbidden)
			}
		}
		var listing fleet.Listing
		if err := json.Unmarshal([]byte(data), &listing); err != nil {
			t.Fatal(err)
		}
		if listing.ConfigPath == "" || listing.Machines == nil {
			t.Fatal("guest CLI returned an incomplete listing")
		}
		// The listing's current generation must already exist, and be public only.
		p.Run(t, ctx, "test -s "+sshproof.ShellQuote(listing.ConfigPath)+" && ! grep -R 'PRIVATE KEY' "+sshproof.ShellQuote(filepath.Dir(listing.ConfigPath)))
		return listing
	}
	listing := list()
	networkMarker := func(want bool) {
		t.Helper()
		var network api.TopicDenialsResponse
		if err := json.Unmarshal(hub.Request(t, ctx, http.MethodGet, "/api/topics/"+p.TopicID+"/denials", nil, http.StatusOK), &network); err != nil {
			t.Fatal(err)
		}
		if !network.PolicyAvailable || network.ChangesPending != want {
			t.Fatalf("operator network Restart marker: available=%v pending=%v, want pending=%v", network.PolicyAvailable, network.ChangesPending, want)
		}
	}
	networkMarker(false)
	checkEntry := func(name string) {
		t.Helper()
		if len(listing.Machines) != 1 || listing.Machines[0].Name != name || listing.Machines[0].Account != server.account || listing.Machines[0].Target != fleet.Alias(machine.ID) {
			t.Fatal("current helper entries lost the machine/account/stable SSH alias")
		}
		entry := listing.Machines[0]
		if entry.ID != machine.ID || strings.Join(entry.Aliases, ",") != "guest-primary,sandbox-target" || entry.Description != "Sandbox SSH machine" {
			t.Fatalf("guest JSON listing lost machine identity or labels: %+v", entry)
		}
	}
	checkEntry(machine.Name)
	// Git's separate configuration remains functional with Fleet available.
	p.Run(t, ctx, "test \"$SSH_AUTH_SOCK\" = /run/distributed-ssh/agent.sock && git verify-commit HEAD")
	start := func(extra string) {
		t.Helper()
		sshproof.Command(t, ctx, connection, "ssh -n -F "+sshproof.ShellQuote(listing.ConfigPath)+" "+extra+" "+sshproof.ShellQuote(fleet.Alias(machine.ID))+" 'printf fleet-vm-authenticated' > .fleet-ssh.out 2> .fleet-ssh.err & fleet_pid=$!; printf 'FLEET_SSH_STARTED\\n'", "FLEET_SSH_STARTED")
	}
	finish := func(success bool) {
		t.Helper()
		sshproof.Command(t, ctx, connection, "if wait \"$fleet_pid\"; then printf 0 > .fleet-ssh.code; else printf '%s' \"$?\" > .fleet-ssh.code; fi; printf 'FLEET_SSH_FINISHED\\n'", "FLEET_SSH_FINISHED")
		code := p.Run(t, ctx, "cat .fleet-ssh.code")
		output := p.Run(t, ctx, "cat .fleet-ssh.out")
		if success && (code != "0" || output != "fleet-vm-authenticated") || !success && code != "255" {
			t.Fatalf("guest SSH code=%s output=%q success=%v\n%s\nsshd:\n%s", code, output, success, p.Run(t, ctx, "cat .fleet-ssh.err"), server.logs.String())
		}
	}
	pending := func() store.FleetRequest {
		t.Helper()
		wait, cancel := context.WithTimeout(ctx, sshproof.Timeout)
		defer cancel()
		for {
			select {
			case <-waiting:
			case <-wait.Done():
				t.Fatal("guest SSH did not reach a hub approval request")
			}
			var response struct {
				Requests []store.FleetRequest `json:"requests"`
			}
			if err := json.Unmarshal(hub.Request(t, wait, http.MethodGet, "/api/fleet/requests", nil, http.StatusOK), &response); err != nil {
				t.Fatal(err)
			}
			// Real lifecycle/network reports also read the injected API clock.
			// Filter those notifications, without retrying any SSH attempt.
			if len(response.Requests) == 0 {
				continue
			}
			if len(response.Requests) != 1 {
				t.Fatalf("want one waiting guest authentication, got %d", len(response.Requests))
			}
			request := response.Requests[0]
			if request.TopicID != p.TopicID || request.NodeID != p.NodeID || request.MachineID != machine.ID || request.Account != server.account {
				t.Fatal("guest signing request lost node-derived authorization context")
			}
			return request
		}
	}
	decide := func(request store.FleetRequest, decision string, status int) {
		t.Helper()
		hub.Request(t, ctx, http.MethodPost, "/api/fleet/requests/"+request.ID+"/decision", []byte(`{"decision":"`+decision+`"}`), status)
	}
	share := func(policy store.FleetPolicy) {
		t.Helper()
		inv, err := hub.Store.FleetInventory(ctx)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(struct {
			Revision uint64            `json:"revision"`
			Policy   store.FleetPolicy `json:"policy"`
		}{inv.Revision, policy})
		if err != nil {
			t.Fatal(err)
		}
		hub.Request(t, ctx, http.MethodPut, "/api/topics/"+p.TopicID+"/fleet/"+machine.ID, body, http.StatusOK)
	}
	observe.Store(true)
	// Once is spent at issuance; the next connection requires another decision.
	start("")
	decide(pending(), "once", http.StatusNoContent)
	finish(true)
	start("")
	decide(pending(), "deny", http.StatusNoContent)
	finish(false)
	for _, decision := range []string{"timed", "topic"} {
		start("")
		decide(pending(), decision, http.StatusNoContent)
		finish(true)
		start("")
		finish(true)
		if decision == "timed" {
			now = now.Add(15 * time.Minute)
			clock.Store(&now)
			start("")
			request := pending()
			expired := now.Add(store.DefaultFleetApprovalLifetime)
			clock.Store(&expired)
			hub.API.WakeFleetRequests()
			finish(false)
			decide(request, "once", http.StatusConflict)
		}
	}
	// Force stock OpenSSH's ordinary-publickey method: a Topic permit cannot
	// bypass the hub's host-bound-only validation.
	start("-o PubkeyAuthentication=unbound")
	finish(false)
	before := p.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id")
	share(store.FleetDeny)
	listing = list()
	if len(listing.Machines) != 0 {
		t.Fatal("denied machine remained in current guest CLI")
	}
	share(store.FleetApproval)
	listing = list()
	checkEntry(machine.Name)
	start("")
	decide(pending(), "topic", http.StatusNoContent)
	finish(true)
	// An operator machine edit refreshes the current helper without VM/harness
	// restart and invalidates the old Topic permit.
	inv, err := hub.Store.FleetInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings := inv.Machines[0].FleetMachineSettings
	settings.Name = "renamed-guest"
	body, err = json.Marshal(struct {
		Revision uint64                     `json:"revision"`
		Machine  store.FleetMachineSettings `json:"machine"`
	}{inv.Revision, settings})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/fleet/machines/"+machine.ID, body, http.StatusOK)
	listing = list()
	checkEntry(settings.Name)
	if p.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id") != before {
		t.Fatal("Fleet edit interrupted the guest")
	}
	start("")
	decide(pending(), "once", http.StatusNoContent)
	finish(true)
	// A newly selected endpoint is published immediately, but its new TCP port
	// cannot be used until an explicit operator Restart applies Fleet egress.
	second := startSSHD(t, ctx, public)
	inv, err = hub.Store.FleetInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.Port = second.port
	// Publish the second real daemon's pin too, so client trust cannot be the
	// reason its new port fails before the firewall's explicit Restart.
	settings.HostKey = second.hostKey
	body, err = json.Marshal(struct {
		Revision uint64                     `json:"revision"`
		Machine  store.FleetMachineSettings `json:"machine"`
	}{inv.Revision, settings})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/fleet/machines/"+machine.ID, body, http.StatusOK)
	listing = list()
	start("-o ConnectTimeout=3 -o ConnectionAttempts=1")
	finish(false)
	denialCtx, stopDenial := context.WithTimeout(ctx, sshproof.Timeout)
	defer stopDenial()
	denied := false
	for !denied {
		select {
		case report := <-hub.Denials:
			if report.TopicID == p.TopicID {
				for _, host := range report.Hosts {
					if host.Port == strconv.Itoa(second.port) && host.Direction == "egress" && host.Count > 0 {
						denied = true
					}
				}
			}
		case <-denialCtx.Done():
			t.Fatal("new Fleet port failed without a real runtime firewall denial")
		}
	}
	networkMarker(true)
	if p.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id") != before {
		t.Fatal("Fleet egress edit automatically restarted the VM")
	}
	observe.Store(false) // Lifecycle bookkeeping also reads the API clock.
	p.RestartVM(t, ctx)
	networkMarker(false)
	if p.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id") == before {
		t.Fatal("explicit Restart did not reboot the actual VM")
	}
	connection = p.CommandTerminal(t, ctx, guestCommandFixture, commandFixture)
	listing = list()
	checkEntry(settings.Name)
	observe.Store(true)
	start("")
	decide(pending(), "once", http.StatusNoContent)
	finish(true)
	// Remove eligibility live: current list becomes empty, not offline authority.
	inv, err = hub.Store.FleetInventory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.NodeIDs = nil
	body, err = json.Marshal(struct {
		Revision uint64                     `json:"revision"`
		Machine  store.FleetMachineSettings `json:"machine"`
	}{inv.Revision, settings})
	if err != nil {
		t.Fatal(err)
	}
	hub.Request(t, ctx, http.MethodPut, "/api/fleet/machines/"+machine.ID, body, http.StatusOK)
	listing = list()
	if len(listing.Machines) != 0 {
		t.Fatal("ineligible executing node retained Fleet entries")
	}
}
