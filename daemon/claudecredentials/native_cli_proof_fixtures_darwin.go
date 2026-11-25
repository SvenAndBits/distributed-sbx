//go:build darwin && cgo && claude_native_cli_proof

package claudecredentials

// Go does not support import C in _test.go. These helpers are compiled only
// for the separately opted-in installed-CLI proof, never normal native CI.

/*
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>
#include <limits.h>
#include <stdlib.h>
#include <string.h>

// Private, read-only diagnostic API declared in Apple's SecKeychainPriv.h.
// It returns the database blob version, unlike SecKeychainGetVersion, which
// returns a fixed framework version. Never used by production credentials code.
extern OSStatus SecKeychainGetKeychainVersion(SecKeychainRef keychain, UInt32 *version);

static OSStatus usage_proof_keychain_version(const char *path, UInt32 *version) {
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status == errSecSuccess) status = SecKeychainGetKeychainVersion(keychain, version);
	if (keychain) CFRelease(keychain);
	return status;
}

// Extract only partition metadata from our synthetic ACL snapshot. The snapshot
// contains no item payload; CoreFoundation reads its own property-list format.
static OSStatus usage_proof_partition(const unsigned char *snapshot, int length, unsigned char **out, int *outLength) {
	CFDataRef data = CFDataCreate(NULL, snapshot, length);
	CFPropertyListRef rows = CFPropertyListCreateWithData(NULL, data, kCFPropertyListImmutable, NULL, NULL);
	CFRelease(data);
	if (!rows) return errSecDecode;
	OSStatus status = errSecItemNotFound;
	for (CFIndex i = 0; i < CFArrayGetCount(rows); i++) {
		CFDictionaryRef row = CFArrayGetValueAtIndex(rows, i);
		CFArrayRef authorizations = CFDictionaryGetValue(row, CFSTR("authorizations"));
		if (!CFArrayContainsValue(authorizations, CFRangeMake(0, CFArrayGetCount(authorizations)), kSecACLAuthorizationPartitionID)) continue;
		CFStringRef description = CFDictionaryGetValue(row, CFSTR("description"));
		CFDataRef text = CFStringCreateExternalRepresentation(NULL, description, kCFStringEncodingUTF8, 0);
		*outLength = (int)CFDataGetLength(text);
		*out = malloc((size_t)*outLength);
		if (*out) { memcpy(*out, CFDataGetBytePtr(text), (size_t)*outLength); status = errSecSuccess; }
		else status = errSecAllocate;
		CFRelease(text);
		break;
	}
	CFRelease(rows);
	return status;
}

static OSStatus usage_default_keychain_path_fixture(unsigned char **out, int *length) {
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainCopyDefault(&keychain);
	if (status != errSecSuccess) return status;
	char *path = calloc(PATH_MAX, 1);
	if (!path) { CFRelease(keychain); return errSecAllocate; }
	UInt32 size = PATH_MAX;
	status = SecKeychainGetPath(keychain, &size, path);
	CFRelease(keychain);
	if (status != errSecSuccess) { free(path); return status; }
	*out = (unsigned char *)path;
	*length = (int)size;
	return status;
}

// Metadata only, using SecItemCopyMatching's persistent-reference format. Legacy
// SecKeychainItemCreatePersistentReference bytes are not interchangeable.
static OSStatus usage_proof_identity(const char *path, const char *service, const char *account, const char *ownership, CFTypeRef *result) {
	SecKeychainRef keychain = NULL;
	OSStatus status = SecKeychainOpen(path, &keychain);
	if (status != errSecSuccess) return status;
	CFArrayRef search = CFArrayCreate(NULL, (const void **)&keychain, 1, &kCFTypeArrayCallBacks);
	CFStringRef svc = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
	CFStringRef acct = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
	CFDataRef marker = CFDataCreate(NULL, (const UInt8 *)ownership, (CFIndex)strlen(ownership));
	const void *keys[] = {kSecClass, kSecAttrService, kSecAttrAccount, kSecMatchSearchList, kSecReturnPersistentRef, kSecMatchLimit, kSecUseAuthenticationUI, kSecAttrGeneric};
	const void *values[] = {kSecClassGenericPassword, svc, acct, search, kCFBooleanTrue, kSecMatchLimitOne, kSecUseAuthenticationUIFail, marker};
	CFDictionaryRef query = CFDictionaryCreate(NULL, keys, values, ownership[0] ? 8 : 7, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	status = SecItemCopyMatching(query, result);
	CFRelease(query);
	CFRelease(marker);
	CFRelease(acct);
	CFRelease(svc);
	CFRelease(search);
	CFRelease(keychain);
	return status;
}

*/
import "C"

import (
	"strings"
	"unsafe"
)

func defaultUsageKeychainPathFixture() (string, error) {
	var data *C.uchar
	var length C.int
	//nolint:gocritic // cgo emits _cgoCheckPointer(..., 0 == 0) for this C output pointer.
	status := C.usage_default_keychain_path_fixture(&data, &length)
	defer C.free(unsafe.Pointer(data))
	if status != C.errSecSuccess {
		return "", nativeError(int(status), false)
	}
	return strings.TrimSuffix(string(C.GoBytes(unsafe.Pointer(data), length)), "\x00"), nil
}

func proofIdentityFixture(path string, profile Profile) ([]byte, error) {
	return proofOwnedIdentityFixture(path, profile, "")
}

func proofOwnedIdentityFixture(path string, profile Profile, ownership string) ([]byte, error) {
	name, service, account := C.CString(path), C.CString(profile.Service), C.CString(profile.Account)
	marker := C.CString(ownership)
	defer C.free(unsafe.Pointer(marker))
	defer C.free(unsafe.Pointer(name))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var result C.CFTypeRef
	//nolint:gocritic // cgo emits _cgoCheckPointer(..., 0 == 0) for this C output pointer.
	status := C.usage_proof_identity(name, service, account, marker, &result)
	if result != 0 {
		defer C.CFRelease(result)
	}
	if status != C.errSecSuccess {
		return nil, nativeError(int(status), false)
	}
	data := C.CFDataRef(result)
	return C.GoBytes(unsafe.Pointer(C.CFDataGetBytePtr(data)), C.int(C.CFDataGetLength(data))), nil
}

func proofKeychainVersionFixture(path string) (uint32, error) {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var version C.UInt32
	status := C.usage_proof_keychain_version(name, &version)
	if status != C.errSecSuccess {
		return 0, nativeError(int(status), false)
	}
	return uint32(version), nil
}

func proofPartitionFixture(snapshot []byte) ([]byte, error) {
	var data *C.uchar
	var length C.int
	//nolint:gocritic // cgo emits _cgoCheckPointer(..., 0 == 0) for this C output pointer.
	status := C.usage_proof_partition((*C.uchar)(unsafe.Pointer(unsafe.SliceData(snapshot))), C.int(len(snapshot)), &data, &length)
	defer C.free(unsafe.Pointer(data))
	if status != C.errSecSuccess {
		return nil, nativeError(int(status), false)
	}
	return C.GoBytes(unsafe.Pointer(data), length), nil
}
