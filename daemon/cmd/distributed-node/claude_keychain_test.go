package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/diag"
)

func TestClaudeKeychainHeadlessAuthorizationDoesNotProbe(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := runWith(t.Context(), []string{"claude-keychain", "authorize", "--json"}, &stdout, &stderr, strings.NewReader(""))
	if err == nil {
		t.Fatal("headless authorization succeeded")
	}
	var got diag.ClaudeAccess
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "desktop-session-required" || got.Context != "offline" || got.ReadAccess {
		t.Fatalf("unsafe authorization: %+v", got)
	}
}

func TestClaudeKeychainOfflineProcess(t *testing.T) {
	if runtime.GOOS == "darwin" {
		return
	} // Native tests always select an isolated store.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestClaudeKeychainOfflineChild$")
	cmd.Env = append(os.Environ(), "DISTRIBUTED_CLAUDE_CHECK_CHILD=1", "CLAUDE_CONFIG_DIR=/isolated/custom")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v: %s", err, output)
	}
}

func TestClaudeKeychainOfflineChild(t *testing.T) {
	if os.Getenv("DISTRIBUTED_CLAUDE_CHECK_CHILD") == "" {
		return
	}
	var stdout, stderr bytes.Buffer
	err := runWith(t.Context(), []string{"claude-keychain", "check", "--json"}, &stdout, &stderr, strings.NewReader(""))
	if err == nil {
		t.Fatal("unsupported native build passed")
	}
	var got diag.ClaudeAccess
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	profile, err := claudeProfile()
	if err != nil {
		t.Fatal(err)
	}
	if got.Context != "offline" || got.Outcome != "unsupported-build" || got.Profile != profile.Service || got.ReadAccess {
		t.Fatalf("result: %+v", got)
	}
}
