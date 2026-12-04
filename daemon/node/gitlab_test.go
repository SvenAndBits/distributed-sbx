package node_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

// This tests node composition, not runtime isolation; the real-VM smoke is the
// separate proof of substitution across the proxy and guest boundary.
func TestGitLabSandboxSeparatesAutomaticCloneAndExplicitAPIService(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprint(explicit), func(t *testing.T) {
			project := protocol.ProjectDescriptor{Provider: "gitlab", Instance: "https://forge.example:8443/apps/gitlab", Namespace: "Group/Sub/Api"}
			source := &protocol.RepositorySource{SSHCloneURL: "ssh://git@ssh.forge.example:2222/Group/Sub/Api.git", HTTPSCloneURL: project.Instance + "/" + project.Namespace + ".git"}
			declaration := "# automatic clone only\n"
			if explicit {
				declaration = "secrets:\n  services: [gitlab]\n"
			}
			checkout := sandboxedCheckoutWithConfig(t, declaration)
			manager := newRecordingSandbox()
			n := nodeWith(t, node.Config{})
			shipped := catalog(t)
			selected, err := shipped.ForProject(project)
			if err != nil {
				t.Fatal(err)
			}
			n.UseSandbox(manager, shipped, func(context.Context, string) (node.CloneCredential, error) {
				return node.CloneCredential{Project: project, Source: source, Repo: project.Namespace, Present: true, Token: "private-project-pat"}, nil
			}, registryFor("registry-pat"))
			n.UseLifecycleCustody(&node.AcceptanceStore{Dir: t.TempDir()}, nil)
			if err := n.AcceptLifecycleCommand(protocol.LifecycleCommand{TopicID: "gitlab-sandbox", OperationID: "prepare-gitlab-sandbox", Generation: 1, Kind: protocol.OperationPrepare, Project: project, Repo: project.Namespace, Source: source, Dir: checkout, ImageTag: testImageTag, EffectiveSandboxConfig: testSandboxStampWithCatalog(t, checkout, selected)}); err != nil {
				t.Fatal(err)
			}
			grant := awaitCall(t, manager.statics)
			if explicit {
				if grant == nil || grant.Env != "GITLAB_TOKEN" || len(grant.Inject) != 1 || grant.Inject[0].Domain != "forge.example" {
					t.Fatalf("explicit GitLab API grant = %+v", grant)
				}
			} else if grant != nil {
				t.Fatal("automatic clone also granted API substitution")
			}
			if token := awaitCall(t, manager.tokens); token != "private-project-pat" {
				t.Fatal("selected clone credential was not delivered to the trusted runtime seam")
			}
			awaitPrep(t, n, "gitlab-sandbox", "ready")
			foreign := *source
			foreign.HTTPSCloneURL = "https://foreign.example/apps/gitlab/" + project.Namespace + ".git"
			if err := n.SoftResetTopic(protocol.TopicResetCommand{Project: project, Source: &foreign, TopicID: "gitlab-sandbox", Mode: "soft", Generation: 1, Dir: checkout, EffectiveSandboxConfig: testSandboxStampWithCatalog(t, checkout, selected)}); !errors.Is(err, node.ErrInvalid) {
				t.Fatalf("reset accepted another deployment's source: %v", err)
			}
			if retained, known := n.TopicPreparation("gitlab-sandbox"); !known || retained.Status != "ready" {
				t.Fatal("invalid reset changed the retained environment")
			}
			select {
			case <-manager.softResets:
				t.Fatal("invalid source reached the VM reset")
			default:
			}
		})
	}
}
