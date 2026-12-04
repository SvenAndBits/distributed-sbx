package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/sshkeys"
)

// bootRepository reads the identity owned by one accepted or applied boot. A
// current project namespace is not evidence about a running pre-Move guest.
func (a *API) bootRepository(ctx context.Context, topic store.Topic, generation uint64, operationID string, pinned *protocol.LifecycleCommand) (protocol.ProjectDescriptor, *protocol.RepositorySource, error) {
	command := pinned
	if command == nil || command.OperationID != operationID {
		var err error
		command, err = a.Store.LifecycleCommand(ctx, topic.ID, operationID)
		// The operation row tracks only the latest request. A retained older
		// resource instead proves its identity through its bound SSH application.
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return protocol.ProjectDescriptor{}, nil, fmt.Errorf("read saved boot command: %w", err)
		}
	}
	if command != nil {
		// Resource custody: neither a newer replacement nor another topic's
		// command can authorize this generation's project or source endpoints.
		if command.TopicID != topic.ID || command.OperationID != operationID || command.Generation != generation || (command.Kind != protocol.OperationPrepare && command.Kind != protocol.OperationRestart && command.Kind != protocol.OperationRecreate) {
			return protocol.ProjectDescriptor{}, nil, errors.New("saved boot command does not match the running resource")
		}
		// Caller validation: projectless boots cannot authorize repository inputs.
		if topic.ProjectID == 0 {
			if command.Project != (protocol.ProjectDescriptor{}) || command.Source != nil || command.Dir != "" || command.Repo != "" {
				return protocol.ProjectDescriptor{}, nil, errors.New("ad-hoc sandbox boot contains repository or host directory inputs")
			}
			return protocol.ProjectDescriptor{}, nil, nil
		}
		if err := command.Project.Validate(); err != nil {
			return protocol.ProjectDescriptor{}, nil, fmt.Errorf("invalid saved boot project: %w", err)
		}
		if command.Source != nil {
			if err := command.Source.ValidateProject(command.Project); err != nil {
				return protocol.ProjectDescriptor{}, nil, fmt.Errorf("invalid saved boot source: %w", err)
			}
		}
		return command.Project, command.Source, nil
	}
	ssh, err := a.Store.TopicSSHState(ctx, topic.ID)
	if err != nil {
		return protocol.ProjectDescriptor{}, nil, fmt.Errorf("read saved boot SSH application: %w", err)
	}
	for _, application := range []*sshkeys.Application{ssh.Applied, ssh.Pending} {
		// Persisted boots may predate retained command bytes. Only their exact
		// SSH application can recover historical identity, never current metadata.
		if application == nil || application.Binding.OperationID != operationID || application.Binding.Generation != generation {
			continue
		}
		// Ad-hoc boots retain SSH custody but no repository identity, including
		// when a later operation has replaced their original saved command row.
		if topic.ProjectID == 0 {
			if application.Snapshot.Project != nil || application.Snapshot.Source != nil {
				return protocol.ProjectDescriptor{}, nil, errors.New("ad-hoc sandbox SSH snapshot contains a repository identity")
			}
			return protocol.ProjectDescriptor{}, nil, nil
		}
		// Project boots require a recorded identity, never current metadata.
		if application.Snapshot.Project == nil {
			continue
		}
		project := *application.Snapshot.Project
		if err := project.Validate(); err != nil {
			return protocol.ProjectDescriptor{}, nil, fmt.Errorf("invalid saved SSH project: %w", err)
		}
		if application.Snapshot.Source != nil {
			if err := application.Snapshot.Source.ValidateProject(project); err != nil {
				return protocol.ProjectDescriptor{}, nil, fmt.Errorf("invalid saved SSH source: %w", err)
			}
		}
		return project, application.Snapshot.Source, nil
	}
	return protocol.ProjectDescriptor{}, nil, errors.New("running sandbox has no saved boot project identity")
}
