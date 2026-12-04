package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/lifecycle"
	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func TestInitializeTopicRepositorySourcePreservesTopicAuthority(t *testing.T) {
	t.Parallel()
	path := freshDatabase(t)
	s := openAt(t, path)
	state := createSandboxTopic(t, s, "initialize-source")
	bindEnterpriseSourceFixture(t, s, state.TopicID)
	if _, err := s.PinLifecycleCommand(t.Context(), protocol.LifecycleCommand{TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Repo: "acme/api"}, nil); err != nil {
		t.Fatal(err)
	}
	topic, found, err := s.FindTopic(t.Context(), state.TopicID)
	if err != nil || !found || topic.ProjectID == 0 {
		t.Fatalf("missing project-backed sandbox target: %+v %v", topic, err)
	}
	for _, sibling := range []Topic{
		{ID: "sibling", NodeID: topic.NodeID, ProjectID: topic.ProjectID, Repo: "acme/api"},
		{ID: "other-node", NodeID: "other", ProjectID: topic.ProjectID, Repo: "acme/api"},
	} {
		if _, err := createTestTopic(t.Context(), s, sibling); err != nil {
			t.Fatal(err)
		}
		stored, found, err := s.FindTopic(t.Context(), sibling.ID)
		if err != nil || !found || stored.ProjectID != topic.ProjectID || stored.NodeID != sibling.NodeID {
			t.Fatalf("incorrect sibling association: %+v %v", stored, err)
		}
		if sibling.ID == "other-node" && stored.NodeID == topic.NodeID {
			t.Fatalf("cross-node sibling shares target node: %+v", stored)
		}
	}
	for _, id := range []string{state.TopicID, "sibling", "other-node"} {
		if source, err := s.TopicRepositorySource(t.Context(), id); err != nil || source != nil {
			t.Fatalf("source already initialized for %s: %+v %v", id, source, err)
		}
	}
	before, _, err := s.Lifecycle(t.Context(), state.TopicID)
	if err != nil {
		t.Fatal(err)
	}
	sshBefore, err := s.TopicSSHState(t.Context(), state.TopicID)
	if err != nil || sshBefore.Pending == nil {
		t.Fatalf("missing SSH history fixture: %+v %v", sshBefore, err)
	}
	commandBefore, err := s.LifecycleCommand(t.Context(), state.TopicID, state.Op.ID)
	if err != nil || commandBefore == nil {
		t.Fatalf("missing command history fixture: %+v %v", commandBefore, err)
	}
	source := protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	project, err := s.Project(t.Context(), topic.ProjectID)
	if err != nil || project.UpstreamID != nil {
		t.Fatalf("unverified identity fixture: %+v %v", project, err)
	}
	got, err := s.InitializeTopicRepositorySource(t.Context(), state.TopicID, topic.NodeID, project, source)
	if err != nil || got == nil || *got != source {
		t.Fatalf("initialize: %+v %v", got, err)
	}
	loser := protocol.RepositorySource{SSHCloneURL: "git@different.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	got, err = s.InitializeTopicRepositorySource(t.Context(), state.TopicID, topic.NodeID, project, loser)
	if err != nil || got == nil || *got != source {
		t.Fatalf("competing candidate replaced authoritative binding: %+v %v", got, err)
	}
	for _, id := range []string{"sibling", "other-node"} {
		got, err := s.TopicRepositorySource(t.Context(), id)
		if err != nil || got != nil {
			t.Fatalf("changed sibling %s: %+v %v", id, got, err)
		}
	}
	after, _, err := s.Lifecycle(t.Context(), state.TopicID)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("changed lifecycle history: %+v %v", after, err)
	}
	sshAfter, err := s.TopicSSHState(t.Context(), state.TopicID)
	if err != nil || !reflect.DeepEqual(sshBefore, sshAfter) {
		t.Fatalf("changed SSH history: %+v %v", sshAfter, err)
	}
	commandAfter, err := s.LifecycleCommand(t.Context(), state.TopicID, state.Op.ID)
	if err != nil || !reflect.DeepEqual(commandBefore, commandAfter) {
		t.Fatalf("changed immutable command: %+v %v", commandAfter, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openAt(t, path)
	got, err = reopened.TopicRepositorySource(t.Context(), state.TopicID)
	if err != nil || got == nil || *got != source {
		t.Fatalf("binding did not survive reopen: %+v %v", got, err)
	}
}

func TestInitializeTopicRepositorySourceRejectsStaleAssociations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, change string }{
		{"node", "UPDATE topics SET node_id='replacement' WHERE id='topic'"},
		{"namespace", "UPDATE projects SET namespace='moved/api' WHERE namespace='acme/api'"},
		{"provider", "UPDATE projects SET provider='gitlab' WHERE namespace='acme/api'"},
		{"instance", "UPDATE projects SET instance='https://other.example' WHERE namespace='acme/api'"},
		{"project", "UPDATE topics SET project_id=NULL WHERE id='topic'"},
		{"deleted topic", "DELETE FROM topics WHERE id='topic'"},
		{"deleted project", "UPDATE topics SET project_id=NULL WHERE id='topic'; DELETE FROM projects WHERE namespace='acme/api'"},
		{"upstream ID", "UPDATE projects SET upstream_id=99 WHERE namespace='acme/api'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := open(t)
			if _, err := createTestTopic(t.Context(), s, Topic{ID: "topic", NodeID: "node", Repo: "acme/api"}); err != nil {
				t.Fatal(err)
			}
			bindEnterpriseSourceFixture(t, s, "topic")
			topic, _, err := s.FindTopic(t.Context(), "topic")
			if err != nil {
				t.Fatal(err)
			}
			project, err := s.Project(t.Context(), topic.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.writer.ExecContext(t.Context(), tc.change); err != nil {
				t.Fatal(err)
			}
			got, err := s.InitializeTopicRepositorySource(t.Context(), "topic", "node", project, protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"})
			if !errors.Is(err, ErrRepositorySourceConflict) || got != nil {
				t.Fatalf("accepted stale discovery: %+v %v", got, err)
			}
		})
	}
}

func TestInitializeTopicRepositorySourceRejectsInvalidCandidateAndWinner(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	if _, err := createTestTopic(t.Context(), s, Topic{ID: "topic", NodeID: "node", Repo: "acme/api"}); err != nil {
		t.Fatal(err)
	}
	invalid := protocol.RepositorySource{HTTPSCloneURL: "https://secret@enterprise.example/acme/api.git"}
	bindEnterpriseSourceFixture(t, s, "topic")
	topic, _, err := s.FindTopic(t.Context(), "topic")
	if err != nil {
		t.Fatal(err)
	}
	project, err := s.Project(t.Context(), topic.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if source, err := s.InitializeTopicRepositorySource(t.Context(), "topic", "node", project, invalid); err == nil || errors.Is(err, ErrInvalidRetainedRepositorySource) || source != nil {
		t.Fatalf("accepted invalid candidate: %+v %v", source, err)
	}
	if retained, err := s.TopicRepositorySource(t.Context(), "topic"); err != nil || retained != nil {
		t.Fatalf("invalid candidate persisted: %+v %v", retained, err)
	}
	for _, raw := range []string{
		`{"httpsCloneUrl":"https://enterprise.example/other/api.git"}`,
		`{"httpsCloneUrl":"https://enterprise.example/acme/api.git"}`,
		`{"sshCloneUrl":"git@enterprise.example:acme/api.git"}`,
		`{`,
		`{"sshCloneUrl":42}`,
		`[]`,
	} {
		if _, err := s.writer.ExecContext(t.Context(), "UPDATE topics SET repository_source_json=? WHERE id='topic'", raw); err != nil {
			t.Fatal(err)
		}
		if source, err := s.InitializeTopicRepositorySource(t.Context(), "topic", "node", project, protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}); !errors.Is(err, ErrInvalidRetainedRepositorySource) || source != nil {
			t.Fatalf("used invalid winner %s: %+v %v", raw, source, err)
		}
		var unchanged string
		if err := s.writer.QueryRowContext(t.Context(), "SELECT repository_source_json FROM topics WHERE id='topic'").Scan(&unchanged); err != nil || unchanged != raw {
			t.Fatalf("changed invalid winning binding: %s %v", unchanged, err)
		}
	}
}

func TestTopicRepositorySourceDistinguishesDeclarationAndReadFailures(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	if _, err := createTestTopic(t.Context(), s, Topic{ID: "topic", NodeID: "node", Repo: "acme/api"}); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{`, `[]`, `{"sshCloneUrl":42}`} {
		if _, err := s.writer.ExecContext(t.Context(), "UPDATE topics SET repository_source_json=? WHERE id='topic'", raw); err != nil {
			t.Fatal(err)
		}
		source, err := s.TopicRepositorySource(t.Context(), "topic")
		if !errors.Is(err, ErrInvalidRetainedRepositorySource) || source != nil {
			t.Fatalf("declaration error not classified: %+v %v", source, err)
		}
	}
	if source, err := s.TopicRepositorySource(t.Context(), "missing"); err == nil || errors.Is(err, ErrInvalidRetainedRepositorySource) || source != nil {
		t.Fatalf("missing row classified as invalid declaration: %+v %v", source, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if source, err := s.TopicRepositorySource(t.Context(), "topic"); err == nil || errors.Is(err, ErrInvalidRetainedRepositorySource) || source != nil {
		t.Fatalf("database failure classified as invalid declaration: %+v %v", source, err)
	}
}

func TestRepositorySourcePinsWithSSHAndSurvivesRedelivery(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	state := createSandboxTopic(t, s, "source-topic")
	bindEnterpriseSourceFixture(t, s, state.TopicID)
	source := protocol.RepositorySource{SSHCloneURL: "ssh://deploy@ssh.enterprise.example:2222/acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	command := protocol.LifecycleCommand{TopicID: state.TopicID, OperationID: state.Op.ID, Generation: state.Generation, Kind: protocol.OperationPrepare, Repo: "acme/api", Source: &source}
	if _, err := s.PinLifecycleCommand(t.Context(), command, nil); err != nil {
		t.Fatal(err)
	}
	pinned, err := s.TopicSSHState(t.Context(), state.TopicID)
	if err != nil || pinned.Pending == nil || pinned.Pending.Snapshot.Source == nil || *pinned.Pending.Snapshot.Source != source {
		t.Fatalf("source not pinned: %+v %v", pinned, err)
	}
	endpoint := protocol.SSHEndpoint{Host: "ssh.enterprise.example", User: "deploy", Port: 2222}
	if pinned.Pending.Snapshot.RepositoryEndpoint == nil || *pinned.Pending.Snapshot.RepositoryEndpoint != endpoint {
		t.Fatalf("wrong pinned endpoint: %+v", pinned.Pending.Snapshot)
	}
	changed := source
	changed.SSHCloneURL = "git@another.example:acme/api.git"
	command.Source = &changed
	again, err := s.PinLifecycleCommand(t.Context(), command, nil)
	if err != nil || again.Source == nil || *again.Source != source {
		t.Fatalf("redelivery changed source: %+v %v", again.Source, err)
	}
	applySSH(t, s, state.TopicID, "source-boot")
	applied, err := s.TopicSSHState(t.Context(), state.TopicID)
	if err != nil || applied.Applied == nil || *applied.Applied.Snapshot.Source != source {
		t.Fatalf("acknowledgment changed source: %+v %v", applied, err)
	}
	ready := makeReady(t, s, state.TopicID, state.Op.ID)
	restart, err := s.IntendLifecycle(t.Context(), state.TopicID, lifecycle.KindRestart, "source-restart", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	command.OperationID, command.Generation, command.Kind = restart.Op.ID, restart.Generation, protocol.OperationRestart
	if _, err := s.PinLifecycleCommand(t.Context(), command, nil); err != nil {
		t.Fatal(err)
	}
	next, err := s.TopicSSHState(t.Context(), state.TopicID)
	if err != nil || next.Pending == nil || next.Applied == nil || *next.Pending.Snapshot.Source != changed || *next.Applied.Snapshot.Source != source {
		t.Fatalf("Restart did not pin the new source independently: %+v %v", next, err)
	}
}

func TestRepositoryBindingCannotBeErasedByANewBootCommand(t *testing.T) {
	t.Parallel()
	s, _ := open(t)
	initial := createSandboxTopic(t, s, "bound-no-key")
	bindEnterpriseSourceFixture(t, s, initial.TopicID)
	source := &protocol.RepositorySource{SSHCloneURL: "git@enterprise.example:acme/api.git", HTTPSCloneURL: "https://enterprise.example/acme/api.git"}
	command := protocol.LifecycleCommand{TopicID: initial.TopicID, OperationID: initial.Op.ID, Kind: protocol.OperationPrepare, Generation: initial.Generation, Repo: "acme/api", Source: source}
	if _, err := s.PinLifecycleCommand(t.Context(), command, nil); err != nil {
		t.Fatal(err)
	}
	ready := makeReady(t, s, initial.TopicID, initial.Op.ID)
	next, err := s.IntendLifecycle(t.Context(), initial.TopicID, lifecycle.KindRestart, "unbound-restart", ready.Revision)
	if err != nil {
		t.Fatal(err)
	}
	command.OperationID, command.Kind, command.Generation, command.Source = next.Op.ID, protocol.OperationRestart, next.Generation, nil
	if _, err := s.PinLifecycleCommand(t.Context(), command, nil); err == nil {
		t.Fatal("new command erased an established source binding")
	}
	retained, err := s.TopicRepositorySource(t.Context(), initial.TopicID)
	if err != nil || retained == nil || *retained != *source {
		t.Fatalf("refused command changed retained provenance: %+v %v", retained, err)
	}
}

func bindEnterpriseSourceFixture(t *testing.T, s *Store, topicID string) {
	t.Helper()
	p, err := s.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: projectidentity.GitHub, Instance: "https://enterprise.example", Namespace: "acme/api"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE topics SET project_id=? WHERE id=?", p.ProjectID, topicID); err != nil {
		t.Fatal(err)
	}
}
