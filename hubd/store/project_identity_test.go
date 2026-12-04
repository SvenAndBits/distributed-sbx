package store

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/SvenAndBits/distributed-sbx/v2/projectidentity"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

const identityTestInstance = "https://code.example:8443/github"

func identityStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hub.db")
	s, err := openTest(t.Context(), path, nil, DefaultFleetApprovalLifetime)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func identityProject(t *testing.T, s *Store, provider projectidentity.Provider, instance, namespace string, upstream *int64) Project {
	t.Helper()
	p, err := s.ResolveProject(t.Context(), projectidentity.Descriptor{Provider: provider, Instance: instance, Namespace: namespace, UpstreamID: upstream})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScopedProjectIdentity(t *testing.T) {
	s := identityStore(t)
	ctx := t.Context()
	upstream := int64(42)
	gh := identityProject(t, s, projectidentity.GitHub, identityTestInstance, "team/app", &upstream)
	gl := identityProject(t, s, projectidentity.GitLab, identityTestInstance, "team/app", &upstream)
	other := identityProject(t, s, projectidentity.GitLab, "https://code.example:8443/gitlab", "team/app", &upstream)
	nested := identityProject(t, s, projectidentity.GitLab, "https://code.example:8443/gitlab", "team/Sub/app", nil)
	if gh.ProjectID == gl.ProjectID || gl.ProjectID == other.ProjectID || other.ProjectID == nested.ProjectID {
		t.Fatal("scoped identities aliased")
	}
	if _, err := s.SetProjectFavorite(ctx, gh.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectIcon(ctx, gl.ProjectID, "image"); err != nil {
		t.Fatal(err)
	}
	favorites, err := s.ProjectFavorites(ctx)
	if err != nil || len(favorites) != 1 || favorites[0].ProjectID != gh.ProjectID {
		t.Fatalf("favorites=%+v err=%v", favorites, err)
	}
	icons, err := s.ProjectIcons(ctx)
	if err != nil || len(icons) != 1 || icons[0].ProjectID != gl.ProjectID {
		t.Fatalf("icons=%+v err=%v", icons, err)
	}
	if err := s.RecordUpstreamID(ctx, nested.ProjectID, 43); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordUpstreamID(ctx, nested.ProjectID, 44); !errors.Is(err, ErrProjectIdentityConflict) {
		t.Fatalf("rebind=%v", err)
	}
	d := gh.Descriptor
	d.Namespace = "team/renamed"
	if _, err := s.ResolveProject(ctx, d); !errors.Is(err, ErrProjectIdentityConflict) {
		t.Fatalf("implicit rename=%v", err)
	}
	d = gh.Descriptor
	otherID := int64(99)
	d.UpstreamID = &otherID
	replacement, err := s.ResolveProject(ctx, d)
	if err != nil || replacement.ProjectID == gh.ProjectID || replacement.UpstreamID == nil || *replacement.UpstreamID != otherID {
		t.Fatalf("replacement identity=%+v err=%v", replacement, err)
	}
	projects, err := s.Projects(ctx)
	if err != nil || len(projects) != 5 {
		t.Fatalf("projects=%+v err=%v", projects, err)
	}
}

func TestProjectNamespaceReusePreservesKnownIdentities(t *testing.T) {
	for _, provider := range []projectidentity.Provider{projectidentity.GitHub, projectidentity.GitLab} {
		t.Run(string(provider), func(t *testing.T) {
			s := identityStore(t)
			ctx := t.Context()
			oldUpstream, newUpstream := int64(100), int64(200)
			old := identityProject(t, s, provider, identityTestInstance, "team/app", &oldUpstream)
			if _, err := s.SetProjectFavorite(ctx, old.ProjectID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.SetProjectIcon(ctx, old.ProjectID, "old icon"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.PutProjectConfig(ctx, old.ProjectID, ProjectConfig{YAML: "network: {}"}); err != nil {
				t.Fatal(err)
			}
			replacement := identityProject(t, s, provider, identityTestInstance, "team/app", &newUpstream)
			if replacement.ProjectID == old.ProjectID {
				t.Fatal("replacement rebound old project")
			}
			for _, want := range []Project{old, replacement} {
				got, err := s.ResolveProject(ctx, want.Descriptor)
				if err != nil || got.ProjectID != want.ProjectID || got.UpstreamID == nil || *got.UpstreamID != *want.UpstreamID {
					t.Fatalf("resolved=%+v want=%+v err=%v", got, want, err)
				}
			}
			unknown := old.Descriptor
			unknown.UpstreamID = nil
			if _, err := s.ResolveProject(ctx, unknown); !errors.Is(err, ErrAmbiguousProjectIdentity) {
				t.Fatalf("unknown lookup=%v", err)
			}
			favorites, err := s.ProjectFavorites(ctx)
			if err != nil || len(favorites) != 1 || favorites[0].ProjectID != old.ProjectID {
				t.Fatalf("favorites=%+v err=%v", favorites, err)
			}
			icons, err := s.ProjectIcons(ctx)
			if err != nil || len(icons) != 1 || icons[0].ProjectID != old.ProjectID || icons[0].Icon != "old icon" {
				t.Fatalf("icons=%+v err=%v", icons, err)
			}
			config, err := s.ProjectConfig(ctx, old.ProjectID)
			if err != nil || config.YAML != "network: {}" {
				t.Fatalf("old config=%+v err=%v", config, err)
			}
			config, err = s.ProjectConfig(ctx, replacement.ProjectID)
			if err != nil || config.Present {
				t.Fatalf("replacement inherited config=%+v err=%v", config, err)
			}
			movedUpstream := int64(300)
			moving := identityProject(t, s, provider, identityTestInstance, "team/old", &movedUpstream)
			if err := s.RecordProjectMove(ctx, moving.ProjectID, "team/app", movedUpstream); err != nil {
				t.Fatal(err)
			}
			moves, err := s.ProjectMoves(ctx)
			if err != nil || len(moves) != 1 || !moves[0].Refused() {
				t.Fatalf("move onto known occupants=%+v err=%v", moves, err)
			}
			if _, err := s.MoveProject(ctx, moves[0].ID, nil, nil); !errors.Is(err, ErrProjectMoveRefused) {
				t.Fatalf("move onto distinct known identities=%v", err)
			}
			for _, want := range []Project{old, replacement, moving} {
				got, err := s.Project(ctx, want.ProjectID)
				if err != nil || got.Namespace != want.Namespace || got.UpstreamID == nil || *got.UpstreamID != *want.UpstreamID {
					t.Fatalf("move rebound occupant=%+v want=%+v err=%v", got, want, err)
				}
			}
		})
	}
}

func TestProjectLegacyAdoptionRequiresAnUnambiguousNamespace(t *testing.T) {
	s := identityStore(t)
	ctx := t.Context()
	legacy := identityProject(t, s, projectidentity.GitLab, identityTestInstance, "team/legacy", nil)
	verified := legacy.Descriptor
	upstream := int64(300)
	verified.UpstreamID = &upstream
	adopted, err := s.ResolveProject(ctx, verified)
	if err != nil || adopted.ProjectID != legacy.ProjectID {
		t.Fatalf("verified adoption=%+v err=%v", adopted, err)
	}
	unknown := identityProject(t, s, projectidentity.GitLab, identityTestInstance, "team/reused", nil)
	if _, err := s.writer.ExecContext(ctx, "INSERT INTO projects(provider,instance,namespace,upstream_id) VALUES(?,?,?,?)", unknown.Provider, unknown.Instance, unknown.Namespace, 400); err != nil {
		t.Fatal(err)
	}
	verified = unknown.Descriptor
	verified.UpstreamID = &upstream
	// This upstream already belongs to another namespace: never accept its rename.
	if _, err := s.ResolveProject(ctx, verified); !errors.Is(err, ErrProjectIdentityConflict) {
		t.Fatalf("implicit rename=%v", err)
	}
	unseen := int64(500)
	verified.UpstreamID = &unseen
	if _, err := s.ResolveProject(ctx, verified); !errors.Is(err, ErrAmbiguousProjectIdentity) {
		t.Fatalf("ambiguous adoption=%v", err)
	}
	if err := s.RecordUpstreamID(ctx, unknown.ProjectID, unseen); !errors.Is(err, ErrAmbiguousProjectIdentity) {
		t.Fatalf("ambiguous ID learning=%v", err)
	}
	unchanged, err := s.Project(ctx, unknown.ProjectID)
	if err != nil || unchanged.UpstreamID != nil {
		t.Fatalf("legacy row rebound=%+v err=%v", unchanged, err)
	}
	movingUpstream := int64(600)
	moving := identityProject(t, s, projectidentity.GitLab, identityTestInstance, "team/from", &movingUpstream)
	if err := s.RecordProjectMove(ctx, moving.ProjectID, unknown.Namespace, movingUpstream); err != nil {
		t.Fatal(err)
	}
	moves, err := s.ProjectMoves(ctx)
	if err != nil || len(moves) != 1 {
		t.Fatalf("moves=%+v err=%v", moves, err)
	}
	if _, err := s.MoveProject(ctx, moves[0].ID, nil, nil); !errors.Is(err, ErrProjectMoveRefused) {
		t.Fatalf("ambiguous move target=%v", err)
	}
	unchanged, err = s.Project(ctx, moving.ProjectID)
	if err != nil || unchanged.Namespace != moving.Namespace {
		t.Fatalf("ambiguous move changed source=%+v err=%v", unchanged, err)
	}
}

func TestGitLabDeploymentSourcePinsToStoredProject(t *testing.T) {
	s := identityStore(t)
	ctx := t.Context()
	p := identityProject(t, s, projectidentity.GitLab, "https://gitlab.example:8443/deployment", "group/Sub/app", nil)
	if _, err := s.writer.ExecContext(ctx, `INSERT INTO nodes(id,name,platform,version,project_dir,home,can_checkout,credential_hash,enrolled_at,last_seen_at) VALUES('node','node','linux','1','/work','/home/a',1,'hash','now','now');
 INSERT INTO topics(id,node_id,name,project_id,dir,name_source,created_at) VALUES('topic','node','work',?,'/work/app','user','now');
 INSERT INTO topic_operations(topic_id,id,kind,status,generation,created_at,updated_at) VALUES('topic','operation','prepare','accepted',1,'now','now');`, p.ProjectID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.SSHSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := json.Marshal(sshkeys.Application{Binding: sshkeys.Binding{OperationID: "operation", Generation: 1, Epoch: 1}, Snapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.ExecContext(ctx, "INSERT INTO topic_ssh(topic_id,access_epoch,pending_json) VALUES('topic',1,?)", string(pending)); err != nil {
		t.Fatal(err)
	}
	source := protocol.RepositorySource{SSHCloneURL: "git@ssh.gitlab.example:group/Sub/app.git", HTTPSCloneURL: "https://gitlab.example:8443/deployment/group/Sub/app.git"}
	command := protocol.LifecycleCommand{TopicID: "topic", OperationID: "operation", Generation: 1, Kind: protocol.OperationPrepare, Source: &source}
	pinned, err := s.PinLifecycleCommand(ctx, command, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pinned.Project != p.Descriptor || pinned.Repo != p.Namespace {
		t.Fatalf("pinned wrong identity: %+v", pinned)
	}
	retained, err := s.TopicRepositorySource(ctx, "topic")
	if err != nil || retained == nil || *retained != source {
		t.Fatalf("retained=%+v err=%v", retained, err)
	}
	state, err := s.TopicSSHState(ctx, "topic")
	if err != nil || state.Pending == nil || state.Pending.Snapshot.Source == nil || *state.Pending.Snapshot.Source != source {
		t.Fatalf("SSH source=%+v err=%v", state, err)
	}
}
