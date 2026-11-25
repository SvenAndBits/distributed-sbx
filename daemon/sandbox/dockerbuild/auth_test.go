package dockerbuild

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCancelledBuildDoesNotResolveCredentials(t *testing.T) {
	t.Parallel()

	b := &Builder{Project: "github.com-101-api", StateDir: t.TempDir()}
	var called atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := b.Digest(ctx, strings.NewReader(""), Build{
		Dockerfile: "Dockerfile",
		AuthSource: func(context.Context) ([]Auth, error) {
			called.Store(true)
			return nil, nil
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled build = %v", err)
	}
	if called.Load() {
		t.Fatal("a cancelled build fetched credentials")
	}
}
