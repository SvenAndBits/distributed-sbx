//go:build darwin && cgo

package claudecredentials

/*
#cgo LDFLAGS: -framework CoreFoundation -framework Security
#include <stdlib.h>
#include <string.h>
#include <limits.h>
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// Match security's first service/account match in native search order. This
// selector obtains only metadata, persistent identity and the owning store.
static OSStatus native_select(const char *path, const char *service, const char *account, CFTypeRef searchOverride,
 SecKeychainItemRef *item, SecKeychainRef *keychain) {
 *item = NULL; *keychain = NULL;
 SecKeychainRef searchKeychain = NULL;
 OSStatus status = errSecSuccess;
 if (path[0]) {
  status = SecKeychainOpen(path, &searchKeychain);
  if (status != errSecSuccess) return status;
 }
 SecKeychainAttribute attrs[] = {
  {kSecServiceItemAttr, (UInt32)strlen(service), (void *)service},
  {kSecAccountItemAttr, (UInt32)strlen(account), (void *)account}
 };
 SecKeychainAttributeList attributes = {2, attrs};
 SecKeychainSearchRef search = NULL;
 status = SecKeychainSearchCreateFromAttributes(searchOverride ? searchOverride : searchKeychain, kSecGenericPasswordItemClass, &attributes, &search);
 if (status == errSecSuccess) status = SecKeychainSearchCopyNext(search, item);
 if (search) CFRelease(search);
 if (status == errSecSuccess) status = SecKeychainItemCopyKeychain(*item, keychain);
 else if (searchKeychain) *keychain = (SecKeychainRef)CFRetain(searchKeychain);
 if (searchKeychain) CFRelease(searchKeychain);
 return status;
}

static OSStatus native_metadata(const char *path, const char *service, const char *account, CFTypeRef searchOverride,
 unsigned char **reference, int *length, char **owningPath, int *locked) {
 SecKeychainItemRef item = NULL;
 SecKeychainRef keychain = NULL;
 CFDataRef ref = NULL;
 OSStatus status = native_select(path, service, account, searchOverride, &item, &keychain);
 SecKeychainStatus state = 0;
 if (keychain && SecKeychainGetStatus(keychain, &state) == errSecSuccess) *locked = !(state & kSecUnlockStateStatus);
 if (status == errSecSuccess) status = SecKeychainItemCreatePersistentReference(item, &ref);
 if (status == errSecSuccess) {
  UInt32 size = PATH_MAX;
  char buffer[PATH_MAX];
  status = SecKeychainGetPath(keychain, &size, buffer);
  if (status == errSecSuccess) {
   *owningPath = strndup(buffer, size);
   *length = (int)CFDataGetLength(ref);
   *reference = malloc(*length ? (size_t)*length : 1);
   if (!*owningPath || !*reference) status = errSecAllocate;
   else memcpy(*reference, CFDataGetBytePtr(ref), (size_t)*length);
  }
 }
 if (ref) CFRelease(ref);
 if (item) CFRelease(item);
 if (keychain) CFRelease(keychain);
 return status;
}

static OSStatus native_search_order_fixture(const char *first, const char *second,
 const char *service, const char *account, unsigned char **reference, int *length, char **path, int *locked) {
 SecKeychainRef stores[2] = {NULL, NULL};
 CFArrayRef list = NULL;
 OSStatus status = SecKeychainOpen(first, &stores[0]);
 if (status == errSecSuccess) status = SecKeychainOpen(second, &stores[1]);
 if (status == errSecSuccess) {
  const void *values[] = {stores[0], stores[1]};
  list = CFArrayCreate(NULL, values, 2, &kCFTypeArrayCallBacks);
  status = native_metadata("", service, account, list, reference, length, path, locked);
 }
 if (list) CFRelease(list);
 for (int i = 0; i < 2; i++) if (stores[i]) CFRelease(stores[i]);
 return status;
}
*/
import "C"

import (
	"bytes"
	"encoding/json"
	"errors"
	"unsafe"
)

type Keychain struct{ path string }

// NewKeychain selects storage only. Explicit paths never fall back to a default.
func NewKeychain(path string) Keychain { return Keychain{path: path} }

func Available() bool { return true }

// ReadNative selects metadata in native search order, then reads the selected
// store through Claude's Apple tool identity. The tool may show macOS dialogs.
// Diagnostic response deadlines do not cancel its in-flight observation.
func (k Keychain) ReadNative(profile Profile) (Item, error) {
	item, err := nativeIdentity(k.path, profile)
	if err != nil {
		return Item{}, err
	}
	return readSelected(item)
}

func readSelected(item Item) (Item, error) {
	// Metadata integrity: never let missing owning-store or identity metadata
	// turn a selected read into security's default-Keychain lookup.
	if item.keychain == "" || len(item.reference) == 0 {
		return Item{}, &Error{Kind: Unavailable}
	}
	output, err := runSecurity(item.keychain, item.profile, "find-generic-password", "-w")
	if err != nil {
		return Item{}, keychainToolError(item, err)
	}
	item.payload, err = securityPayload(output)
	if err != nil {
		return Item{}, err
	}
	return item, nil
}

// UpdateOAuth preserves unrelated JSON fields and checks the selected identity
// and payload immediately before writing. This is best-effort conflict detection,
// not CAS: an external writer can race the check, and -U can recreate a deleted
// item. Wait for definitive tool completion; cancellation is not rollback.
func (Keychain) UpdateOAuth(item Item, changes map[string]json.RawMessage) error {
	// Caller validation: never write without a previously selected store/item.
	if len(item.reference) == 0 || len(item.payload) == 0 || item.keychain == "" {
		return &Error{Kind: InvalidRequest}
	}
	next, err := patchOAuth(item.payload, changes)
	if err != nil {
		return err
	}
	current, err := NewKeychain(item.keychain).ReadNative(item.profile)
	if err != nil {
		return err
	}
	if !bytes.Equal(current.reference, item.reference) || !bytes.Equal(current.payload, item.payload) {
		return &Error{Kind: Conflict}
	}
	_, err = runSecurity(item.keychain, item.profile, "add-generic-password", "-U", "-w", string(next))
	if err != nil {
		return keychainToolError(item, err)
	}
	return nil
}

func keychainToolError(item Item, err error) error {
	// Preserve a known locked-store diagnosis without interpreting secret
	// stderr. A fresh metadata check avoids blaming an earlier lock state.
	current, metadataErr := nativeIdentity(item.keychain, item.profile)
	var failure *Error
	if errors.As(metadataErr, &failure) && failure.Kind == Locked {
		return metadataErr
	}
	if metadataErr == nil && current.locked {
		return &Error{Kind: Locked}
	}
	return err
}

func nativeIdentity(path string, profile Profile) (Item, error) {
	if err := validateToolTarget(path, profile); err != nil {
		return Item{}, err
	}
	name, service, account := C.CString(path), C.CString(profile.Service), C.CString(profile.Account)
	defer C.free(unsafe.Pointer(name))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var reference *C.uchar
	var length, locked C.int
	var owning *C.char
	//nolint:gocritic // cgo output-pointer checking emits 0 == 0.
	status := C.native_metadata(name, service, account, C.CFTypeRef(0), &reference, &length, &owning, &locked)
	defer C.free(unsafe.Pointer(reference))
	defer C.free(unsafe.Pointer(owning))
	if status != C.errSecSuccess {
		return Item{}, nativeError(int(status), locked != 0)
	}
	return Item{reference: C.GoBytes(unsafe.Pointer(reference), length), profile: profile, keychain: C.GoString(owning), locked: locked != 0}, nil
}

func nativeSearchOrderFixture(first, second string, profile Profile) (Item, error) {
	if err := validateToolTarget(first, profile); err != nil {
		return Item{}, err
	}
	if err := validateToolTarget(second, profile); err != nil {
		return Item{}, err
	}
	a, b, service, account := C.CString(first), C.CString(second), C.CString(profile.Service), C.CString(profile.Account)
	defer C.free(unsafe.Pointer(a))
	defer C.free(unsafe.Pointer(b))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var reference *C.uchar
	var length, locked C.int
	var path *C.char
	status := C.native_search_order_fixture(a, b, service, account, &reference, &length, &path, &locked)
	defer C.free(unsafe.Pointer(reference))
	defer C.free(unsafe.Pointer(path))
	if status != C.errSecSuccess {
		return Item{}, nativeError(int(status), locked != 0)
	}
	return readSelected(Item{reference: C.GoBytes(unsafe.Pointer(reference), length), profile: profile, keychain: C.GoString(path)})
}
