//go:build darwin && cgo

package claudecredentials

/*
// Go cannot import C in _test.go. These helpers operate only on explicitly
// named temporary Keychains for native retrieval and access-policy tests.
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>
#include <stdlib.h>
#include <string.h>

static int usage_create_keychain_fixture(const char *path) {
	const char *password = "distributed-usage-fixture";
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainCreate(path, (UInt32)strlen(password), password, false, NULL, &keychain);
	if (keychain) CFRelease(keychain);
	return status;
}

static int usage_delete_keychain_fixture(const char *path) {
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status == errSecSuccess) status = SecKeychainDelete(keychain);
	if (keychain) CFRelease(keychain);
	return status;
}

static int usage_lock_keychain_fixture(const char *path) {
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status == errSecSuccess) status = SecKeychainLock(keychain);
	if (keychain) CFRelease(keychain);
	return status;
}

static int usage_unlock_keychain_fixture(const char *path) {
	const char *password = "distributed-usage-fixture";
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status == errSecSuccess) status = SecKeychainUnlock(keychain, (UInt32)strlen(password), password, true);
	if (keychain) CFRelease(keychain);
	return status;
}

static CFComparisonResult usage_compare_acl_fixture(const void *left, const void *right, void *context) {
	CFStringRef a = CFCopyDescription(CFDictionaryGetValue((CFDictionaryRef)left, CFSTR("authorizations")));
	CFStringRef b = CFCopyDescription(CFDictionaryGetValue((CFDictionaryRef)right, CFSTR("authorizations")));
	CFComparisonResult result = CFStringCompare(a, b, 0);
	CFRelease(a); CFRelease(b);
	return result;
}

// Serialize every ACL entry, including partition-ID descriptions and trusted
// application data. No credential payload is read by this metadata fixture.
static OSStatus usage_acl_fixture(const char *path, const char *service, const char *account,
	unsigned char **out, int *length) {
	SecKeychainRef keychain = NULL;
	SecKeychainItemRef item = NULL;
	SecAccessRef access = NULL;
	CFArrayRef acls = NULL;
	CFMutableArrayRef rows = CFArrayCreateMutable(NULL, 0, &kCFTypeArrayCallBacks);
	CFDataRef serialized = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status == errSecSuccess) status = SecKeychainFindGenericPassword(keychain,
		(UInt32)strlen(service), service, (UInt32)strlen(account), account, NULL, NULL, &item);
	if (status == errSecSuccess) status = SecKeychainItemCopyAccess(item, &access);
	if (status == errSecSuccess) status = SecAccessCopyACLList(access, &acls);
	if (status == errSecSuccess) {
		for (CFIndex i = 0; i < CFArrayGetCount(acls); i++) {
			SecACLRef acl = (SecACLRef)CFArrayGetValueAtIndex(acls, i);
			CFArrayRef apps = NULL;
			CFStringRef description = NULL;
			SecKeychainPromptSelector prompt = {0};
			status = SecACLCopyContents(acl, &apps, &description, &prompt);
			CFArrayRef authorizations = SecACLCopyAuthorizations(acl);
			CFMutableArrayRef trusted = CFArrayCreateMutable(NULL, 0, &kCFTypeArrayCallBacks);
			if (status == errSecSuccess && apps) {
				for (CFIndex j = 0; j < CFArrayGetCount(apps); j++) {
					CFDataRef app = NULL;
					status = SecTrustedApplicationCopyData((SecTrustedApplicationRef)CFArrayGetValueAtIndex(apps, j), &app);
					if (status != errSecSuccess) break;
					CFArrayAppendValue(trusted, app);
					CFRelease(app);
				}
			}
			CFDataRef selector = CFDataCreate(NULL, (const UInt8 *)&prompt, sizeof(prompt));
			CFMutableDictionaryRef row = CFDictionaryCreateMutable(NULL, 0,
				&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
			if (!authorizations) status = errSecInternalComponent;
			if (status == errSecSuccess) {
				CFDictionarySetValue(row, CFSTR("authorizations"), authorizations);
				CFDictionarySetValue(row, CFSTR("description"), description ? description : CFSTR(""));
				CFDictionarySetValue(row, CFSTR("applications"), trusted);
				CFDictionarySetValue(row, CFSTR("any-application"), apps ? kCFBooleanFalse : kCFBooleanTrue);
				CFDictionarySetValue(row, CFSTR("prompt"), selector);
				CFArrayAppendValue(rows, row);
			}
			CFRelease(row);
			CFRelease(selector);
			CFRelease(trusted);
			if (authorizations) CFRelease(authorizations);
			if (description) CFRelease(description);
			if (apps) CFRelease(apps);
			if (status != errSecSuccess) break;
		}
	}
	if (status == errSecSuccess) {
		// Equivalent native Access objects can enumerate entries in different
		// orders. Compare their policies, not that incidental enumeration order.
		CFArraySortValues(rows, CFRangeMake(0, CFArrayGetCount(rows)), usage_compare_acl_fixture, NULL);
		serialized = CFPropertyListCreateData(NULL, rows, kCFPropertyListBinaryFormat_v1_0, 0, NULL);
		if (!serialized) status = errSecInternalComponent;
	}
	if (status == errSecSuccess) {
		CFIndex size = CFDataGetLength(serialized);
		*out = malloc((size_t)size);
		if (!*out) status = errSecAllocate;
		else { memcpy(*out, CFDataGetBytePtr(serialized), (size_t)size); *length = (int)size; }
	}
	if (serialized) CFRelease(serialized);
	CFRelease(rows);
	if (acls) CFRelease(acls);
	if (access) CFRelease(access);
	if (item) CFRelease(item);
	if (keychain) CFRelease(keychain);
	return status;
}

*/
import "C"

import (
	"fmt"
	"unsafe"
)

func (k Keychain) writeFixture(service, account string, payload []byte) error {
	// Fixture integrity: creation must never select the login/default Keychain.
	if k.path == "" {
		return &Error{Kind: InvalidRequest}
	}
	_, err := runSecurity(k.path, Profile{Service: service, Account: account}, "add-generic-password", "-U", "-w", string(payload))
	return err
}

func keychainError(operation, service string, status C.int) error {
	return fmt.Errorf("%s Keychain item %s: macOS status %d", operation, service, int(status))
}

func createUsageKeychainFixture(path string) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if status := C.usage_create_keychain_fixture(name); status != C.errSecSuccess {
		return keychainError("create fixture", path, status)
	}
	return nil
}

func deleteUsageKeychainFixture(path string) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if status := C.usage_delete_keychain_fixture(name); status != C.errSecSuccess {
		return keychainError("delete fixture", path, status)
	}
	return nil
}

func lockUsageKeychainFixture(path string) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if status := C.usage_lock_keychain_fixture(name); status != C.errSecSuccess {
		return keychainError("lock fixture", path, status)
	}
	return nil
}

func unlockUsageKeychainFixture(path string) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	if status := C.usage_unlock_keychain_fixture(name); status != C.errSecSuccess {
		return keychainError("unlock fixture", path, status)
	}
	return nil
}

func aclUsageKeychainFixture(path, service, account string) ([]byte, error) {
	name, svc, acct := C.CString(path), C.CString(service), C.CString(account)
	defer C.free(unsafe.Pointer(name))
	defer C.free(unsafe.Pointer(svc))
	defer C.free(unsafe.Pointer(acct))
	var data *C.uchar
	var length C.int
	//nolint:gocritic // cgo emits _cgoCheckPointer(..., 0 == 0) for this C output pointer.
	status := C.usage_acl_fixture(name, svc, acct, &data, &length)
	defer C.free(unsafe.Pointer(data))
	if status != C.errSecSuccess {
		return nil, keychainError("ACL fixture", service, status)
	}
	return C.GoBytes(unsafe.Pointer(data), length), nil
}
