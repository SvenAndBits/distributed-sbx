//go:build darwin && cgo

package main

// Go cannot import C in a _test.go file. These helpers touch only the explicit
// temporary store supplied by native process tests, never the search list.

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <string.h>
#include <stdlib.h>

static OSStatus diagnostic_fixture_create(const char *path) {
 SecKeychainRef keychain = NULL;
 const char *password = "distributed-diagnostic-fixture";
 OSStatus status = SecKeychainCreate(path, strlen(password), password, false, NULL, &keychain);
 if (keychain) CFRelease(keychain);
 return status;
}
static OSStatus diagnostic_fixture_delete(const char *path) {
 SecKeychainRef keychain = NULL;
 OSStatus status = SecKeychainOpen(path, &keychain);
 if (status == errSecSuccess) status = SecKeychainDelete(keychain);
 if (keychain) CFRelease(keychain);
 return status;
}
*/
import "C"

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"unsafe"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

func createClaudeDiagnosticFixture(path string, profile claudecredentials.Profile, payload string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create temporary diagnostic Keychain directory: %w", err)
	}
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	if status := C.diagnostic_fixture_create(p); status != 0 {
		return fmt.Errorf("create isolated diagnostic store: macOS status %d", status)
	}
	if payload != "" {
		return writeClaudeDiagnosticFixture(path, profile, payload)
	}
	return nil
}

func deleteClaudeDiagnosticFixture(path string) error {
	p := C.CString(path)
	defer C.free(unsafe.Pointer(p))
	if status := C.diagnostic_fixture_delete(p); status != 0 {
		return fmt.Errorf("delete isolated diagnostic store: macOS status %d", status)
	}
	return nil
}

func writeClaudeDiagnosticFixture(path string, profile claudecredentials.Profile, payload string) error {
	// Fixture integrity: a missing explicit path must never select a login store.
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() {
		return fmt.Errorf("temporary diagnostic Keychain must exist")
	}
	cmd := exec.CommandContext(context.Background(), "/usr/bin/security", "add-generic-password", "-U", "-a", profile.Account, "-s", profile.Service, "-w", payload, path)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write temporary diagnostic Keychain failed")
	}
	return nil
}
