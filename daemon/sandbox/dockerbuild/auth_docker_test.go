//go:build hostdocker

package dockerbuild

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/buildctx"
)

// A credential that expires before the build could still be pulling with it
// is refused before the build starts, rather than failing halfway through on
// an expired token. Fifteen minutes is the runtime token's life; the build's
// deadline is twenty.
func TestCredentialsThatExpireBeforeTheDeadlineAreRefused(t *testing.T) {
	b := builder(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "built"})
	var tar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &tar); err != nil {
		t.Fatal(err)
	}

	_, err := b.Digest(ctx, bytes.NewReader(tar.Bytes()), Build{
		Dockerfile: "Dockerfile",
		AuthSource: func(context.Context) ([]Auth, error) {
			return []Auth{{Host: "registry.example", Token: "derived", ExpiresAt: time.Now().Add(time.Minute)}}, nil
		},
	})
	if err == nil {
		t.Fatal("short-lived credentials were admitted for a twenty-minute build")
	}

	// The same build with a credential that covers the deadline runs.
	if _, err := b.Export(ctx, bytes.NewReader(tar.Bytes()), Build{
		Dockerfile: "Dockerfile",
		AuthSource: func(context.Context) ([]Auth, error) {
			return []Auth{{
				Host: "registry.example", Username: "oauth2accesstoken",
				Token: "derived", ExpiresAt: time.Now().Add(time.Hour),
			}}, nil
		},
	}, io.Discard); err != nil {
		t.Fatal(err)
	}
}

// Two projects build at the same time, each on its own builder: neither
// waits for the other. Each build's credential source blocks until both have
// reached it, so a single serialized builder — the shape this replaced —
// could not get past the barrier at all.
func TestTwoProjectsBuildAtTheSameTime(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	root := checkout(t, map[string]string{"Dockerfile": "FROM scratch\nCOPY payload /payload\n", "payload": "concurrent"})
	var tar bytes.Buffer
	if _, err := buildctx.Assemble(root, "Dockerfile", nil, buildctx.Exclusions{}, &tar); err != nil {
		t.Fatal(err)
	}

	var arrived sync.WaitGroup
	arrived.Add(2)
	done := make(chan error, 2)
	for _, project := range []string{fmt.Sprintf("github.com-101-api-%d", os.Getpid()), fmt.Sprintf("github.com-202-api-%d", os.Getpid())} {
		b := &Builder{Project: project, StateDir: suiteState}
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Minute)
			defer cleanupCancel()
			if err := removeTestBuilder(cleanupCtx, b); err != nil {
				t.Error(err)
			}
		})
		go func() {
			_, err := b.Digest(ctx, bytes.NewReader(tar.Bytes()), Build{
				Dockerfile: "Dockerfile",
				AuthSource: func(ctx context.Context) ([]Auth, error) {
					arrived.Done()
					waited := make(chan struct{})
					go func() { arrived.Wait(); close(waited) }()
					select {
					case <-waited:
						return nil, nil
					case <-ctx.Done():
						return nil, errors.New("this build waited for the other one to finish")
					}
				},
			})
			done <- err
		}()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatalf("concurrent build: %v", err)
		}
	}
}
