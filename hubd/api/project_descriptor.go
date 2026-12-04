package api

import (
	"context"
	"fmt"

	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
)

func (a *API) projectDescriptor(ctx context.Context, id int64) (protocol.ProjectDescriptor, error) {
	if id == 0 {
		return protocol.ProjectDescriptor{}, nil
	}
	p, err := a.Store.Project(ctx, id)
	if err != nil {
		return p.Descriptor, fmt.Errorf("read project %d identity: %w", id, err)
	}
	return p.Descriptor, nil
}
