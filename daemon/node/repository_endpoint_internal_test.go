package node

import (
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

func TestRepositoryEndpointDoesNotAuthorizeInitialOrRestartNetworkAccess(t *testing.T) {
	t.Parallel()
	catalog, err := sandbox.DefaultCatalog()
	if err != nil {
		t.Fatal(err)
	}
	n := &Node{}
	n.UseSandbox(nil, catalog, nil, nil)
	for _, source := range []protocol.RepositorySource{
		{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"},
		{SSHCloneURL: "ssh://git@replacement.enterprise.example:2200/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"},
	} {
		preparation := &sandboxPrep{project: protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"}, repositorySource: &source, effective: &protocol.EffectiveSandboxConfig{YAML: []byte("network: {}\n")}}
		config, ok := n.commandSandboxConfig("topic", preparation)
		if !ok {
			t.Fatal("valid source was refused")
		}
		if len(config.Network.Allow) != 0 {
			t.Fatal("endpoint authority was written into the project's declared network policy")
		}
	}
}

func TestRepositorySourceCannotChangeDuringAcceptedNodeCustody(t *testing.T) {
	t.Parallel()
	store := acceptanceStore(t)
	source := protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	accepted := anAcceptance("source-op")
	accepted.Source = &source
	if err := store.Accept("topic", accepted); err != nil {
		t.Fatal(err)
	}
	reopened := &AcceptanceStore{Dir: store.Dir}
	record, found, err := reopened.Read("topic")
	if err != nil || !found || record.Current == nil || record.Current.Source == nil || *record.Current.Source != source {
		t.Fatalf("source did not survive node restart: %+v %v", record, err)
	}
	changed := source
	changed.SSHCloneURL = "git@foreign.example:acme/api.git"
	accepted.Source = &changed
	if err := reopened.Accept("topic", accepted); err == nil {
		t.Fatal("redelivery changed the accepted source authority")
	}
}

func TestRepositoryPreparationAndSSHConfigurationRequireTheSamePinnedSource(t *testing.T) {
	t.Parallel()
	source := &protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	application := sshkeys.Application{
		Binding:  sshkeys.Binding{OperationID: "source-op", Generation: 2, Epoch: 1, Revision: 1},
		Snapshot: sshkeys.Snapshot{Project: &protocol.ProjectDescriptor{Provider: "github", Instance: "https://enterprise.example", Namespace: "acme/api"}, Revision: 1, Keys: []sshkeys.Key{}, KnownHosts: sshkeys.BundledKnownHosts(), Source: source, RepositoryEndpoint: &endpoint},
	}
	n := &Node{}
	n.UseSandbox(&sshRestartManager{}, nil, nil, nil)
	n.UseSSH(&sshRestartAuthority{application: application})
	changed := *source
	changed.SSHCloneURL = "git@foreign.example:acme/api.git"
	p := &sandboxPrep{project: *application.Snapshot.Project, generation: 2, vaultOperationID: "source-op", repositorySource: &changed}
	if err := n.startTopicSSH(t.Context(), "topic", p, false); err == nil || !strings.Contains(err.Error(), "endpoint changed") {
		t.Fatalf("mismatched source reached SSH provisioning: %v", err)
	}
}
