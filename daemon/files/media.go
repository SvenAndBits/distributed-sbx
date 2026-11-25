package files

import (
	"context"
)

// PinnedPath owns a guest descriptor until Close. DescriptorPath names that
// descriptor, not the mutable caller path; ResolvedPath identifies its target.
type PinnedPath interface {
	ResolvedPath() string
	DescriptorPath() string
	Close(context.Context) error
}
