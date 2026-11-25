//go:build darwin && cgo

package claudecredentials

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func nativeFailureIs(err error, kind Failure) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Kind == kind
}

func TestNativeClaudeKeychainSelectedUpdatePreservesDocumentAndACL(t *testing.T) {
	k, service := nativeFixture(t)
	profile := Profile{Service: service, Account: "selected"}
	initial := []byte(`{"claudeAiOauth":{"accessToken":"old-secret","refreshToken":"refresh-secret","unknown":true},"mcpOAuth":{"unknown":"日本語 \" secret"},"padding":"` + strings.Repeat("synthetic-", 600) + `"}`)
	if err := k.writeFixture(service, profile.Account, initial); err != nil {
		t.Fatal(err)
	}
	if err := k.writeFixture(service, "unrelated", []byte(`{"unrelated":true}`)); err != nil {
		t.Fatal(err)
	}
	before, err := aclUsageKeychainFixture(k.path, service, profile.Account)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := k.ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewKeychain(k.path).ReadNative(profile)
	if err != nil || !bytes.Equal(selected.payload, second.payload) || !bytes.Equal(selected.reference, second.reference) {
		t.Fatal("consumers selected different items")
	}
	for cycle := range 3 {
		changes := map[string]json.RawMessage{"accessToken": json.RawMessage(fmt.Sprintf(`"new-secret-%d"`, cycle))}
		if err := k.UpdateOAuth(selected, changes); err != nil {
			t.Fatal(err)
		}
		updated, err := k.ReadNative(profile)
		if err != nil {
			t.Fatal(err)
		}
		want, err := patchOAuth(initial, changes)
		if err != nil || !bytes.Equal(updated.payload, want) || !bytes.Equal(updated.reference, selected.reference) {
			t.Fatal("update changed item identity or unrelated document fields")
		}
		after, err := aclUsageKeychainFixture(k.path, service, profile.Account)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("shared-tool update changed full ACL or partition policy")
		}
		selected = updated
	}
	unrelated, err := k.ReadNative(Profile{Service: service, Account: "unrelated"})
	if err != nil || string(unrelated.payload) != `{"unrelated":true}` {
		t.Fatal("update changed another account")
	}
	stale := selected
	if err := k.writeFixture(service, profile.Account, initial); err != nil {
		t.Fatal(err)
	}
	if err := k.UpdateOAuth(stale, nil); !nativeFailureIs(err, Conflict) {
		t.Fatal("stale update did not conflict")
	}
}

func TestNativeClaudeKeychainMalformedAndMissing(t *testing.T) {
	if _, err := readSelected(Item{}); !nativeFailureIs(err, Unavailable) {
		t.Fatal("missing selection metadata was not refused before tool execution")
	}
	k, service := nativeFixture(t)
	profile := Profile{Service: service, Account: "selected"}
	if _, err := k.ReadNative(profile); !nativeFailureIs(err, Missing) {
		t.Fatal("missing item was not reported")
	}
	for _, payload := range [][]byte{[]byte(`{"secret":`), []byte(`null`)} {
		if err := k.writeFixture(service, profile.Account, payload); err != nil {
			t.Fatal(err)
		}
		item, err := k.ReadNative(profile)
		if !nativeFailureIs(err, Malformed) || len(item.payload) != 0 || len(item.reference) != 0 {
			t.Fatal("malformed item was accepted or returned")
		}
		if strings.Contains(err.Error(), "secret") {
			t.Fatal("malformed item error exposed payload")
		}
	}
}

// Locked/denied tool calls may now display OS dialogs. Unattended tests must
// not invoke them and then kill the helper as if the write were rolled back.
// Keep real metadata-only lock coverage here and safe status mapping in portable
// tests; dialog outcomes require the explicitly foreground authorization proof.
func TestNativeClaudeKeychainLockedMetadata(t *testing.T) {
	k, service := nativeFixture(t)
	profile := Profile{Service: service, Account: "selected"}
	if err := k.writeFixture(service, profile.Account, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := lockUsageKeychainFixture(k.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unlockUsageKeychainFixture(k.path); err != nil {
			t.Error(err)
		}
	})
	item, err := nativeIdentity(k.path, profile)
	if (err != nil && !nativeFailureIs(err, Locked)) || (err == nil && !item.locked) || len(item.payload) != 0 {
		t.Fatal("locked store metadata was not identified without reading a secret")
	}
}

func TestNativeClaudeKeychainCreationMatchesSecurityPolicy(t *testing.T) {
	k, service := nativeFixture(t)
	profile := Profile{Service: service, Account: `synthetic"\é`}
	initial := []byte(`{"claudeAiOauth":{"accessToken":"creation-secret"},"unrelated":true}`)
	if err := k.InitializeNative(profile, initial); err != nil {
		t.Fatal(err)
	}
	item, err := k.ReadNative(profile)
	if err != nil || !bytes.Equal(item.payload, initial) {
		t.Fatal("initialized item was not readable through shared tool")
	}
	if err := k.InitializeNative(profile, []byte(`{}`)); !nativeFailureIs(err, Conflict) {
		t.Fatal("duplicate initialization did not conflict")
	}
	current, err := k.ReadNative(profile)
	if err != nil || !bytes.Equal(current.reference, item.reference) || !bytes.Equal(current.payload, initial) {
		t.Fatal("duplicate initialization changed item")
	}
	if err := k.InitializeNative(Profile{Service: service, Account: "empty"}, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func TestNativeClaudeKeychainDuplicateIdentityUsesSearchOrder(t *testing.T) {
	first, service := nativeFixture(t)
	second, _ := nativeFixture(t)
	profile := Profile{Service: service, Account: "same-account"}
	for index, k := range []Keychain{first, second} {
		if err := k.writeFixture(service, profile.Account, []byte(fmt.Sprintf(`{"index":%d}`, index))); err != nil {
			t.Fatal(err)
		}
	}
	for _, order := range []struct{ first, second string }{{first.path, second.path}, {second.path, first.path}, {first.path, second.path}} {
		want, err := NewKeychain(order.first).ReadNative(profile)
		if err != nil {
			t.Fatal(err)
		}
		selected, err := nativeSearchOrderFixture(order.first, order.second, profile)
		if err != nil || !bytes.Equal(selected.reference, want.reference) || !bytes.Equal(selected.payload, want.payload) {
			t.Fatal("selector did not use first duplicate identity in explicit search order")
		}
	}
}

func TestNativeClaudeKeychainReadAllowedWriteRefusedAtBoundary(t *testing.T) {
	k, service := nativeFixture(t)
	profile := Profile{Service: service, Account: "read-allowed"}
	if err := k.writeFixture(service, profile.Account, []byte(`{"claudeAiOauth":{"accessToken":"old-secret"}}`)); err != nil {
		t.Fatal(err)
	}
	selected, err := k.ReadNative(profile)
	if err != nil {
		t.Fatal(err)
	}
	before, err := aclUsageKeychainFixture(k.path, service, profile.Account)
	if err != nil {
		t.Fatal(err)
	}
	var original unix.Stat_t
	if err := unix.Stat(k.path, &original); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { restoreWriteBoundaryFlags(t, k.path, original.Flags) })
	if err := unix.Chflags(k.path, int(original.Flags)|unix.UF_IMMUTABLE); err != nil {
		t.Fatal(err)
	}
	var protected unix.Stat_t
	if err := unix.Stat(k.path, &protected); err != nil || protected.Flags&unix.UF_IMMUTABLE == 0 {
		t.Fatal("temporary store was not made immutable")
	}
	read, err := k.ReadNative(profile)
	if err != nil || !bytes.Equal(read.payload, selected.payload) {
		t.Fatal("protected fixture did not allow reads")
	}
	err = k.UpdateOAuth(selected, map[string]json.RawMessage{"accessToken": json.RawMessage(`"new-secret"`)})
	var failure *Error
	if err == nil {
		t.Log("immutable store update result: error=nil")
	} else if errors.As(err, &failure) {
		t.Logf("immutable store update result: type=claudecredentials.Error kind=%s status=%d security-exit=%d", failure.Kind, failure.Status, failure.ExitCode)
	} else {
		t.Log("immutable store update result: unexpected error type; raw error suppressed")
	}
	if !nativeFailureIs(err, Unavailable) {
		t.Fatal("immutable store update did not report an unavailable write boundary")
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatal("tool failure exposed payload")
	}
	current, err := k.ReadNative(profile)
	if err != nil || !bytes.Equal(current.payload, selected.payload) || !bytes.Equal(current.reference, selected.reference) {
		t.Fatal("refused write changed item")
	}
	after, err := aclUsageKeychainFixture(k.path, service, profile.Account)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("refused write changed full access policy")
	}
}

func restoreWriteBoundaryFlags(t *testing.T, path string, flags uint32) {
	t.Helper()
	if err := unix.Chflags(path, int(flags)); err != nil {
		t.Error(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Error(err)
		return
	}
	for _, entry := range entries {
		// Owned-fixture cleanup only: a refused safe-save may leave immutable
		// sidecars. Do not follow symlinks or touch unrelated names.
		if !strings.HasPrefix(entry.Name(), filepath.Base(path)+".sb-") {
			continue
		}
		path := filepath.Join(filepath.Dir(path), entry.Name())
		var info unix.Stat_t
		if err := unix.Lstat(path, &info); err != nil {
			t.Error(err)
			continue
		}
		if info.Mode&unix.S_IFMT != unix.S_IFREG {
			t.Error("safe-save sidecar is not regular")
			continue
		}
		if err := unix.Chflags(path, int(info.Flags&^unix.UF_IMMUTABLE)); err != nil {
			t.Error(err)
		}
	}
}
