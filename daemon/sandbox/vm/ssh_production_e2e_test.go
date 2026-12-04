//go:build sandboxvm && sandboxssh

package vm_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/vm"
	sshproof "github.com/SvenAndBits/distributed-sbx/v2/e2e/ssh"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
	"golang.org/x/crypto/ssh"
)

// The host Terraform test is credential-free. This separate hardware proof uses
// the existing restricted demo PAT for the production HTTPS clone; no remote PR
// is opened or merged and no persistent SSH fixture key is required.
func TestSSHProductionPreparationAndLifecycle(t *testing.T) {
	sandboxtest.Require(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	pat := strings.TrimSpace(sshproof.RequireEnv(t, "DISTRIBUTED_DEMO_PAT"))
	slug := strings.TrimSpace(sshproof.RequireEnv(t, "DISTRIBUTED_DEMO_REPO"))
	hub := sshproof.NewHub(t)
	importKey := func(label string) sshkeys.Key {
		t.Helper()
		_, private, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(private, "ephemeral production proof")
		if err != nil {
			t.Fatal(err)
		}
		return hub.Import(t, pem.EncodeToMemory(block), label)
	}
	const decoys = 4
	for i := range decoys {
		importKey("unselected-" + strconv.Itoa(i))
	}
	first := importKey("first")
	terraform := sshproof.NewTerraformProject(t, ctx, first)
	hub.Settings(t, sshkeys.Settings{AuthenticationKeyID: first.ID, SigningKeyID: first.ID, CommitterName: "SSH production proof", CommitterEmail: "proof@example.test", AdditionalKnownHosts: terraform.KnownHosts})
	production := sshproof.NewProductionSandbox(t, ctx, hub, slug, pat, &terraform.Project)
	terraform.CheckSetup(t, ctx, production)
	// Exercise fresh TCP handshakes without cached Terraform modules. Every
	// exchange must succeed; a failure stops immediately rather than retrying it.
	const handshakeExchanges = 64
	for exchange := range handshakeExchanges {
		t.Logf("fresh SSH transport exchange %d/%d", exchange+1, handshakeExchanges)
		terraform.Fetch(t, ctx, production, true)
	}
	production.CheckAPILaunchEnvironment(t, ctx)
	terraform.CheckInheritedTrust(t, ctx, production)
	initial := production.Application(t)
	if !t.Run("repository-endpoint-is-not-network-authorization", func(t *testing.T) {
		if initial.Snapshot.Source == nil || initial.Snapshot.RepositoryEndpoint == nil || initial.Snapshot.AuthenticationKeyID != first.ID {
			t.Fatal("proof requires provider-bound SSH files and the selected authentication key in the actual guest")
		}
		endpoint, repo, err := protocol.SSHRepositoryURL(initial.Snapshot.Source.SSHCloneURL)
		if err != nil || !strings.EqualFold(repo, slug) || endpoint != *initial.Snapshot.RepositoryEndpoint {
			t.Fatalf("production source does not match the pinned SSH endpoint: %+v %v", initial.Snapshot, err)
		}
		for _, entry := range terraform.Project.Allow {
			if entry == endpoint.Address() {
				t.Fatal("denial proof must not declare repository SSH egress")
			}
		}
		resolved := production.Run(t, ctx, "ssh -G -l "+sshproof.ShellQuote(endpoint.User)+" -p "+strconv.Itoa(int(endpoint.Port))+" "+sshproof.ShellQuote(endpoint.Host)+" 2>/dev/null")
		for _, line := range []string{"user " + endpoint.User + "\n", "port " + strconv.Itoa(int(endpoint.Port)) + "\n", "identityfile " + vm.SSHConfigDir + "/" + first.ID + ".pub\n", "stricthostkeychecking true\n"} {
			if !strings.Contains(resolved+"\n", line) {
				t.Fatalf("guest OpenSSH did not apply %q:\n%s", line, resolved)
			}
		}
		_, _, exit, err := vm.NewShell(production.Sandbox).Run(ctx, "ssh -o ConnectionAttempts=1 -o ConnectTimeout=3 -l "+sshproof.ShellQuote(endpoint.User)+" -p "+strconv.Itoa(int(endpoint.Port))+" "+sshproof.ShellQuote(endpoint.Host)+" true", production.WorkDir, nil)
		if err != nil || exit == 0 {
			t.Fatalf("unapproved repository SSH did not fail: exit %d error %v", exit, err)
		}
		denialCtx, stop := context.WithTimeout(ctx, sshproof.Timeout)
		defer stop()
		for {
			select {
			case report := <-hub.Denials:
				if report.TopicID != production.TopicID {
					continue
				}
				for _, host := range report.Hosts {
					if (host.Peer == endpoint.Host || host.Hostname == endpoint.Host) && host.Port == strconv.Itoa(int(endpoint.Port)) && host.Direction == "egress" && host.Count > 0 {
						return
					}
				}
			case <-denialCtx.Done():
				t.Fatal("repository SSH failure had no matching real VM firewall denial")
			}
		}
	}) {
		return
	}
	const deniedPeer = "192.0.2.123"
	_, _, exit, err := vm.NewShell(production.Sandbox).Run(ctx, "ssh -o ConnectionAttempts=1 -o ConnectTimeout=3 git@"+deniedPeer+" true", production.WorkDir, nil)
	if err != nil || exit == 0 {
		t.Fatal("unapproved SSH egress did not fail")
	}
	denialCtx, stopDenial := context.WithTimeout(ctx, sshproof.Timeout)
	defer stopDenial()
	denied := false
	for !denied {
		select {
		case report := <-hub.Denials:
			if report.TopicID != production.TopicID {
				continue
			}
			for _, host := range report.Hosts {
				if host.Peer == deniedPeer && host.Port == "22" && host.Direction == "egress" && host.Count > 0 {
					denied = true
				}
			}
		case <-denialCtx.Done():
			t.Fatal("SSH failure had no matching real runtime firewall denial")
		}
	}
	beforeBoot := production.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id")
	second := importKey("next restart")
	latest := hub.Settings(t, sshkeys.Settings{AuthenticationKeyID: first.ID, SigningKeyID: second.ID, CommitterName: "Next SSH identity", CommitterEmail: "next@example.test", AdditionalKnownHosts: terraform.KnownHosts})
	if latest.Revision <= initial.Snapshot.Revision {
		t.Fatal("settings precondition did not advance revision")
	}
	if production.Application(t).Binding != initial.Binding {
		t.Fatal("settings edit changed an applied binding before restart")
	}
	if got := production.Run(t, ctx, "git config --get user.signingkey"); got != vm.SSHConfigDir+"/"+first.ID+".pub" {
		t.Fatal("settings edit changed live Git configuration")
	}
	client := production.AgentSession(t, ctx, first.ID)
	client.Command(t, ctx, "list", "identities "+strconv.Itoa(decoys+1))
	client.Command(t, ctx, "sign", "signed")
	client.Close(t)
	production.Reconnect(t, ctx)
	if production.Application(t).Binding != initial.Binding {
		t.Fatal("tunnel reconnect recaptured settings")
	}
	production.RestartNode(t, ctx, true)
	if applied := production.Application(t); applied.Binding != initial.Binding || applied.Snapshot.Revision != initial.Snapshot.Revision {
		t.Fatal("daemon restart did not reuse the exact applied snapshot")
	}
	if production.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id") != beforeBoot {
		t.Fatal("daemon restart replaced the guest VM")
	}
	client = production.AgentSession(t, ctx, first.ID)
	client.Command(t, ctx, "list", "identities "+strconv.Itoa(decoys+1))
	client.Command(t, ctx, "sign", "signed")
	client.Close(t)
	production.RestartVM(t, ctx)
	applied := production.Application(t)
	if applied.Binding.Generation != initial.Binding.Generation || applied.Binding.Epoch <= initial.Binding.Epoch || applied.Binding.BootID == initial.Binding.BootID || applied.Snapshot.Revision != latest.Revision {
		t.Fatal("same-generation restart did not capture the new revision with a new epoch and boot")
	}
	if got := production.Run(t, ctx, "git config --get user.signingkey"); got != vm.SSHConfigDir+"/"+second.ID+".pub" {
		t.Fatal("VM restart did not install the selected signing key")
	}
	terraform.Fetch(t, ctx, production, true)
	if !t.Run("runtime-transport-loss-cleanup-recovery", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		before := production.Application(t)
		node, connected := hub.Nodes.Get(production.NodeID)
		if !connected || node.InstanceID == "" {
			t.Fatal("cleanup recovery requires a live, identified node daemon")
		}
		// A successful real signing exchange proves the bridge is live before
		// SIGKILL destroys its runtime transport and prevents terminal acknowledgments.
		client := production.AgentSession(t, ctx, second.ID)
		client.Command(t, ctx, "sign", "signed")
		client.Close(t)
		const marker = ".ssh-runtime-loss-recovery"
		production.Run(t, ctx, "test ! -e "+marker+" && printf '%s\\n' "+sshproof.ShellQuote(before.Binding.BootID)+" > "+marker+" && sync")
		production.KillAndRestartVM(t, ctx)
		externalBoot := production.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id")
		if externalBoot == "" || externalBoot == before.Binding.BootID {
			t.Fatal("runtime loss and start did not replace the guest boot")
		}
		if production.Application(t).Binding != before.Binding {
			t.Fatal("runtime loss and start repaired the node's stale SSH binding before recovery")
		}
		if got := production.Run(t, ctx, "cat "+marker); got != before.Binding.BootID {
			t.Fatal("runtime loss and start lost the guest disk marker")
		}

		// The node still owns its original SDK handle and uncertain SSH bridge.
		// Only the operator's disk-preserving lifecycle may replace that VM and
		// clear the exact old binding before setup needs the new signing agent.
		production.RestartVM(t, ctx)
		recovered := production.Application(t)
		boot := production.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id")
		if recovered.Binding.Generation != before.Binding.Generation || recovered.Binding.Epoch <= before.Binding.Epoch || recovered.Binding.OperationID == before.Binding.OperationID || recovered.Snapshot.Revision != before.Snapshot.Revision {
			t.Fatalf("cleanup recovery did not apply a new same-generation SSH binding: before=%+v after=%+v", before.Binding, recovered.Binding)
		}
		if recovered.Binding.BootID != boot || boot == "" || boot == before.Binding.BootID || boot == externalBoot {
			t.Fatalf("cleanup recovery did not bind SSH to a replacement VM: before=%s external=%s recovered=%s binding=%s", before.Binding.BootID, externalBoot, boot, recovered.Binding.BootID)
		}
		if got := production.Run(t, ctx, "cat "+marker); got != before.Binding.BootID {
			t.Fatal("production RestartVM lost the guest disk marker")
		}
		if got := production.Run(t, ctx, "git config --get user.signingkey"); got != vm.SSHConfigDir+"/"+second.ID+".pub" {
			t.Fatal("cleanup recovery did not retain the selected signing key")
		}
		// The earlier setup commit predates the committer identity change above.
		// Prove the recovered agent signs and verifies with the current identity.
		production.Run(t, ctx, "git commit --allow-empty -m 'SSH cleanup recovery proof' && git verify-commit HEAD")
		client = production.AgentSession(t, ctx, second.ID)
		client.Command(t, ctx, "sign", "signed")
		client.Close(t)
		after, connected := hub.Nodes.Get(production.NodeID)
		if !connected || after.InstanceID != node.InstanceID {
			t.Fatal("VM cleanup recovery replaced or disconnected the node daemon")
		}
	}) {
		return
	}
	applied = production.Application(t)
	client = production.AgentSession(t, ctx, first.ID)
	client.Command(t, ctx, "sign", "signed")
	settings := hub.Snapshot(t).Settings
	settings.AuthenticationKeyID = ""
	hub.Settings(t, settings)
	hub.DeleteKey(t, first.ID)
	client.Command(t, ctx, "sign", "denied")
	client.Command(t, ctx, "list", "identities "+strconv.Itoa(decoys+1))
	client.Close(t)
	terraform.Fetch(t, ctx, production, false)
	client = production.AgentSession(t, ctx, second.ID)
	client.Command(t, ctx, "sign", "signed")
	// Commit real archive/unarchive transactions without running an API drain.
	// This is the missed-delivery seam: the old VM and its Unix connection live
	// throughout; its next real hub signing RPC must observe the advanced epoch.
	archived := true
	if _, err := hub.Store.SetTopicView(ctx, production.NodeID, production.TopicID, store.TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	archived = false
	if _, err := hub.Store.SetTopicView(ctx, production.NodeID, production.TopicID, store.TopicViewPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if boot := production.Run(t, ctx, "cat /proc/sys/kernel/random/boot_id"); boot != applied.Binding.BootID {
		t.Fatal("missed-delivery fixture did not retain the original VM")
	}
	if _, connected := hub.Nodes.Get(production.NodeID); !connected {
		t.Fatal("epoch refusal must be tested over a live authenticated tunnel")
	}
	client.Command(t, ctx, "sign", "denied")
	client.Close(t)
	retired, err := hub.Store.TopicSSHState(ctx, production.TopicID)
	if err != nil || retired.Applied == nil || retired.Epoch <= retired.Applied.Binding.Epoch {
		t.Fatal("archive/unarchive did not retain a durable SSH epoch fence")
	}
	production.RestartNode(t, ctx, false)
	after, err := hub.Store.TopicSSHState(ctx, production.TopicID)
	if err != nil || after.Applied == nil || after.Epoch != retired.Epoch || after.Applied.Binding != retired.Applied.Binding || after.Pending != nil {
		t.Fatal("reconciliation upgraded a retired SSH binding")
	}
	production.Run(t, ctx, "test ! -S "+vm.SSHSocket)
	t.Log("all SSH production acceptance assertions completed; fixture cleanup follows")
}
