package sshkeys

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestRepositoryMetadataKeepsTheReleasedPublicSettingsBudget(t *testing.T) {
	t.Parallel()
	snapshot := Snapshot{Keys: []Key{}, KnownHosts: githubKnownHosts}
	base, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	// Additional trust is encoded twice: settings and the merged known_hosts.
	additionLength := (MaxPublicSettingsBytes - len(base)) / 2
	snapshot.AdditionalKnownHosts = "#" + strings.Repeat("x", additionLength-1)
	snapshot.KnownHosts += snapshot.AdditionalKnownHosts
	before, err := json.Marshal(snapshot)
	if err != nil || len(before) > MaxPublicSettingsBytes {
		t.Fatalf("fixture was not valid under the released snapshot limit: %d %v", len(before), err)
	}
	if err := ValidateSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	const sshPrefix = "ssh://git@ssh.enterprise.example:2222/"
	const suffix = ".git"
	repo := "acme/" + strings.Repeat("r", protocol.MaxRepositoryURLBytes-len(sshPrefix)-len("acme/")-len(suffix))
	snapshot.Source = &protocol.RepositorySource{SSHCloneURL: sshPrefix + repo + suffix, HTTPSCloneURL: "https://enterprise.example/" + repo + suffix}
	snapshot.Project = &projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://enterprise.example", Namespace: repo}
	endpoint, _, err := protocol.SSHRepositoryURL(snapshot.Source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.RepositoryEndpoint = &endpoint
	snapshot.KnownHosts = BundledKnownHosts() + snapshot.AdditionalKnownHosts
	after, err := json.Marshal(snapshot)
	if err != nil || len(after) <= MaxPublicSettingsBytes {
		t.Fatalf("fixture did not exercise the added metadata reserve: %d %v", len(after), err)
	}
	if err := ValidateSnapshot(snapshot); err != nil {
		t.Fatalf("new source/trust metadata rejected valid retained settings: %v", err)
	}
}

func TestRepositoryMetadataFitsThePublicControlEnvelope(t *testing.T) {
	t.Parallel()
	// Provider trust has its own growth reserve. URI metadata consumes at most
	// four bounded URL-sized strings (URLs, endpoint user and project identity).
	const trustReserve = 32 << 10
	const controlEnvelopeBytes = 1 << 20
	encoded, err := json.Marshal(BundledKnownHosts())
	if err != nil || len(encoded) > trustReserve {
		t.Fatalf("bundled trust exceeds the reserved %d bytes: %d %v", trustReserve, len(encoded), err)
	}
	if MaxPublicSettingsBytes+trustReserve+4*protocol.MaxRepositoryURLBytes >= MaxSnapshotBytes || 2*MaxSnapshotBytes >= controlEnvelopeBytes {
		t.Fatal("public snapshot metadata does not leave binding/transport headroom")
	}
}

func TestSnapshotBindsGitlabDeploymentPrefix(t *testing.T) {
	project := projectidentity.Descriptor{Provider: projectidentity.GitLab, Instance: "https://code.example/gitlab", Namespace: "acme/platform/infra"}
	source := protocol.RepositorySource{
		SSHCloneURL:   "ssh://git@ssh.example:2222/acme/platform/infra.git",
		HTTPSCloneURL: "https://code.example/gitlab/acme/platform/infra.git",
	}
	endpoint, _, err := protocol.SSHRepositoryURL(source.SSHCloneURL)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot{Keys: []Key{}, KnownHosts: BundledKnownHosts(), Source: &source, RepositoryEndpoint: &endpoint, Project: &project}
	if err := ValidateSnapshot(snapshot); err != nil {
		t.Fatalf("GitLab snapshot rejected: %v", err)
	}
	project.Instance = "https://other.example/gitlab"
	if err := ValidateSnapshot(snapshot); err == nil {
		t.Fatal("accepted source from another project instance")
	}
	snapshot.Project = nil
	if err := ValidateSnapshot(snapshot); err == nil {
		t.Fatal("accepted repository source without its project identity")
	}
}
