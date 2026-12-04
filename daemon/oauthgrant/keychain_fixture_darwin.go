//go:build darwin && cgo

package oauthgrant

/*
// Go cannot import C in _test.go. These helpers create/delete only a named
// temporary Keychain; they never change the user's Keychain search list.
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>
static int grant_keychain_create(const char *path) {
 const char *password = "distributed-oauth-fixture";
 SecKeychainRef keychain = NULL;
 OSStatus status = SecKeychainCreate(path, (UInt32)strlen(password), password, false, NULL, &keychain);
 if (keychain) CFRelease(keychain);
 return status;
}
static int grant_keychain_delete(const char *path) {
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

func grantKeychainFixture(path string, create bool) error {
	if create {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("create temporary OAuth Keychain directory: %w", err)
		}
	}
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var status C.int
	if create {
		status = C.grant_keychain_create(name)
	} else {
		status = C.grant_keychain_delete(name)
	}
	if status != 0 {
		return fmt.Errorf("temporary OAuth Keychain: macOS status %d", int(status))
	}
	return nil
}

func grantKeychainWriteFixture(path string, profile claudecredentials.Profile, payload []byte) error {
	// Fixture integrity: refuse a missing explicit store before security can
	// fall back to the operator's default Keychain. Payload may be malformed.
	info, err := os.Lstat(path)
	if err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() {
		return fmt.Errorf("temporary OAuth Keychain must exist")
	}
	cmd := exec.CommandContext(context.Background(), "/usr/bin/security", "add-generic-password", "-U", "-a", profile.Account, "-s", profile.Service, "-w", string(payload), path)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("write temporary OAuth Keychain failed")
	}
	return nil
}
