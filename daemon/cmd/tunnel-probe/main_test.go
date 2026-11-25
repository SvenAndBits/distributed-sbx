package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The command line, which is all this file is. What the probe does once it has
// been given a hub and a target is the hub link's, and `e2e/tunnel_http_test.go`
// drives the whole of it against a real one.
//
// Each of these has to fail before anything is dialled, so none of them names a
// reachable address: a case that got past the parsing would hang on a
// connection rather than returning, and the test would time out rather than
// pass for the wrong reason.

func TestTheHubAndTheTargetAreBothRequired(t *testing.T) {
	for name, args := range map[string][]string{
		"neither":   {},
		"no hub":    {"--target", "127.0.0.1:1"},
		"no target": {"--hub", "ws://127.0.0.1:1/enroll"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer

			err := run(t.Context(), args, &stderr)
			if err == nil {
				t.Fatalf("%v was accepted, want a refusal", args)
			}
			if !strings.Contains(err.Error(), "required") {
				t.Errorf("error = %v, want it to name what is missing", err)
			}
		})
	}
}

// The single-dash spelling is gone rather than quietly accepted. pflag reads
// `-hub` as the shorthand cluster `-h -u -b`, so what an old command line gets
// is a complaint about a flag nobody wrote, and never a probe pointed somewhere
// unintended.
func TestTheOldSingleDashSpellingIsRefused(t *testing.T) {
	var stderr bytes.Buffer

	err := run(t.Context(), []string{"-hub", "ws://127.0.0.1:1/enroll", "-target", "127.0.0.1:1"},
		&stderr)
	if err == nil {
		t.Fatal("a single-dash command line was accepted")
	}
	if !strings.Contains(err.Error(), "shorthand") {
		t.Errorf("error = %v, want pflag's complaint about the cluster", err)
	}
}

// Nothing is positional, so a stray word is a mistake rather than something to
// take an address out of. stdlib flag ignored these.
func TestAStrayArgumentIsRefused(t *testing.T) {
	var stderr bytes.Buffer

	err := run(t.Context(), []string{
		"--hub", "ws://127.0.0.1:1/enroll", "--target", "127.0.0.1:1", "please",
	}, &stderr)
	if err == nil {
		t.Fatal("a stray argument was accepted")
	}
}

// And a well-formed one gets past the parsing and runs, which none of the
// refusals above can be told apart from a parse failure.
//
// The context is already cancelled, so the link stops the way it does under a
// signal — which is a clean exit rather than an error, so nil here means the
// command line was accepted, the probe ran, and it shut down. The hub named is
// deliberately unreachable, and never dialled: a run that got as far as the
// network would have taken the retry loop instead of returning at once.
func TestAWellFormedCommandLineRunsAndShutsDownCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var stderr bytes.Buffer

	err := run(ctx, []string{
		"--hub", "ws://127.0.0.1:1/enroll",
		"--target", "127.0.0.1:1",
		"--credentials", filepath.Join(t.TempDir(), "probe.json"),
	}, &stderr)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}
