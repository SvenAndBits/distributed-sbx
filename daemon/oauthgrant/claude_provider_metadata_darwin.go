//go:build darwin && cgo && claude_native_refresh_proof

package oauthgrant

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>
#include <stdint.h>
#include <string.h>

// Security exports this metadata-only API in SecTrustedApplicationPriv.h.
// Apple's SecTrustedApplication.cpp/TrustedApplication.cpp show that CopyData
// returns ONLY the path; external representation retains the complete ACL
// subject, including its code requirement or legacy signature. Never infer
// the stored identity from the current executable at that path.
extern OSStatus SecTrustedApplicationCopyExternalRepresentation(SecTrustedApplicationRef app, CFDataRef *data);
// Same metadata-only version API used by the existing native proof fixtures.
extern OSStatus SecKeychainGetKeychainVersion(SecKeychainRef keychain, UInt32 *version);
static OSStatus proof_keychain_version(const char *path, UInt32 *version) {
 SecKeychainRef keychain = NULL;
 OSStatus status = SecKeychainOpen(path, &keychain);
 if (status == errSecSuccess) status = SecKeychainGetKeychainVersion(keychain, version);
 if (keychain) CFRelease(keychain);
 return status;
}

static int proof_hex_digit(unsigned char value) {
 if (value >= '0' && value <= '9') return value - '0';
 if (value >= 'a' && value <= 'f') return value - 'a' + 10;
 if (value >= 'A' && value <= 'F') return value - 'A' + 10;
 return -1;
}

// Apple securityd's PartitionAclSubject stores a property-list dictionary in
// its payload; SecACLCopySimpleContents exposes its hex encoding as description.
// Decode through CoreFoundation, not an implementation of Apple's plist format.
static OSStatus proof_partition_description(CFStringRef description, CFDictionaryRef *result) {
 if (!description) return errSecDecode;
 CFDataRef text = CFStringCreateExternalRepresentation(NULL, description, kCFStringEncodingUTF8, 0);
 if (!text) return errSecDecode;
 CFIndex length = CFDataGetLength(text);
 CFMutableDataRef bytes = CFDataCreateMutable(NULL, length / 2);
 OSStatus status = errSecSuccess;
 if (length == 0 || length % 2 != 0) status = errSecDecode;
 if (status == errSecSuccess) {
  CFDataSetLength(bytes, length / 2);
  const UInt8 *source = CFDataGetBytePtr(text);
  UInt8 *destination = CFDataGetMutableBytePtr(bytes);
  for (CFIndex index = 0; index < length; index += 2) {
   int high = proof_hex_digit(source[index]), low = proof_hex_digit(source[index + 1]);
   if (high < 0 || low < 0) { status = errSecDecode; break; }
   destination[index / 2] = (UInt8)((high << 4) | low);
  }
 }
 CFPropertyListRef value = NULL;
 if (status == errSecSuccess) {
  value = CFPropertyListCreateWithData(NULL, bytes, kCFPropertyListImmutable, NULL, NULL);
  if (!value || CFGetTypeID(value) != CFDictionaryGetTypeID()) status = errSecDecode;
 }
 if (status == errSecSuccess) {
  CFTypeRef members = CFDictionaryGetValue(value, CFSTR("Partitions"));
  // Source-reviewed dictionary has exactly this membership array. Fail on
  // unknown fields instead of silently dropping policy or assuming semantics.
  if (CFDictionaryGetCount(value) != 1 || !members || CFGetTypeID(members) != CFArrayGetTypeID()) status = errSecDecode;
  else for (CFIndex index = 0; index < CFArrayGetCount(members); index++) {
   if (CFGetTypeID(CFArrayGetValueAtIndex(members, index)) != CFStringGetTypeID()) { status = errSecDecode; break; }
  }
 }
 if (status == errSecSuccess) *result = (CFDictionaryRef)value;
 else if (value) CFRelease(value);
 CFRelease(bytes); CFRelease(text);
 return status;
}

static CFStringRef proof_partition_hex(CFDataRef bytes) {
 CFMutableStringRef text = CFStringCreateMutable(NULL, 0);
 for (CFIndex index = 0; index < CFDataGetLength(bytes); index++)
  CFStringAppendFormat(text, NULL, CFSTR("%02x"), CFDataGetBytePtr(bytes)[index]);
 return text;
}

// Synthetic encoding fixture only: exercise CoreFoundation's real XML/binary
// property-list codecs followed by the exact live metadata decoder.
static OSStatus proof_partition_encoding_fixture(const char *xml, int binary, unsigned char **output, int *length) {
 CFDataRef input = CFDataCreate(NULL, (const UInt8 *)xml, (CFIndex)strlen(xml));
 CFPropertyListRef value = CFPropertyListCreateWithData(NULL, input, kCFPropertyListImmutable, NULL, NULL);
 CFDataRef encoded = value ? CFPropertyListCreateData(NULL, value, binary ? kCFPropertyListBinaryFormat_v1_0 : kCFPropertyListXMLFormat_v1_0, 0, NULL) : NULL;
 CFStringRef hex = encoded ? proof_partition_hex(encoded) : NULL;
 CFDictionaryRef decoded = NULL;
 OSStatus status = hex ? proof_partition_description(hex, &decoded) : errSecDecode;
 CFDataRef result = status == errSecSuccess ? CFPropertyListCreateData(NULL, decoded, kCFPropertyListXMLFormat_v1_0, 0, NULL) : NULL;
 if (status == errSecSuccess && !result) status = errSecDecode;
 if (status == errSecSuccess) {
  *length = (int)CFDataGetLength(result); *output = malloc(*length);
  if (!*output) status = errSecAllocate;
  else memcpy(*output, CFDataGetBytePtr(result), *length);
 }
 if (result) CFRelease(result);
 if (decoded) CFRelease(decoded);
 if (hex) CFRelease(hex);
 if (encoded) CFRelease(encoded);
 if (value) CFRelease(value);
 CFRelease(input);
 return status;
}

// Owned temporary fixture ONLY. The supplied password is the fixed synthetic
// password of grantKeychainFixture, never an operator password. Apple's header
// documents that SetAccessWithPassword will not prompt, even on a wrong password.
extern OSStatus SecKeychainItemSetAccessWithPassword(SecKeychainItemRef item, SecAccessRef access, UInt32 length, const void *password);
static OSStatus proof_extend_owned_partition_fixture(const char *path, const char *service, const char *account) {
 if (!path[0]) return errSecParam; // Never select a default/operator store.
 SecKeychainRef keychain = NULL;
 SecKeychainSearchRef search = NULL;
 SecKeychainItemRef item = NULL;
 SecAccessRef access = NULL;
 CFArrayRef acls = NULL;
 SecKeychainAttribute attributes[] = {
  {kSecServiceItemAttr, (UInt32)strlen(service), (void *)service},
  {kSecAccountItemAttr, (UInt32)strlen(account), (void *)account}};
 SecKeychainAttributeList list = {2, attributes};
 OSStatus status = SecKeychainOpen(path, &keychain);
 if (status == errSecSuccess) status = SecKeychainSearchCreateFromAttributes(keychain, kSecGenericPasswordItemClass, &list, &search);
 if (status == errSecSuccess) status = SecKeychainSearchCopyNext(search, &item);
 if (status == errSecSuccess) status = SecKeychainItemCopyAccess(item, &access);
 if (status == errSecSuccess) status = SecAccessCopyACLList(access, &acls);
 int found = 0;
 if (status == errSecSuccess) for (CFIndex index = 0; index < CFArrayGetCount(acls); index++) {
  SecACLRef acl = (SecACLRef)CFArrayGetValueAtIndex(acls, index);
  CFArrayRef authorizations = SecACLCopyAuthorizations(acl);
  if (!authorizations) { status = errSecDecode; break; }
  int partition = CFArrayGetCount(authorizations) == 1 && CFEqual(CFArrayGetValueAtIndex(authorizations, 0), CFSTR("ACLAuthorizationPartitionID"));
  CFRelease(authorizations);
  if (!partition) continue;
  found++;
  CFArrayRef apps = NULL;
  CFStringRef description = NULL;
  CSSM_ACL_KEYCHAIN_PROMPT_SELECTOR prompt = {0};
  CFDictionaryRef decoded = NULL;
  status = SecACLCopySimpleContents(acl, &apps, &description, &prompt);
  if (status == errSecSuccess) status = proof_partition_description(description, &decoded);
  if (status == errSecSuccess) {
   CFArrayRef original = CFDictionaryGetValue(decoded, CFSTR("Partitions"));
   CFMutableArrayRef members = CFArrayCreateMutableCopy(NULL, 0, original);
   CFArrayAppendValue(members, CFSTR("teamid:distributed-proof-synthetic"));
   CFMutableDictionaryRef extended = CFDictionaryCreateMutableCopy(NULL, 0, decoded);
   CFDictionarySetValue(extended, CFSTR("Partitions"), members);
   CFDataRef encoded = CFPropertyListCreateData(NULL, extended, kCFPropertyListXMLFormat_v1_0, 0, NULL);
   if (!encoded) status = errSecDecode;
   else {
    CFStringRef hex = proof_partition_hex(encoded);
    status = SecACLSetSimpleContents(acl, apps, hex, &prompt);
    CFRelease(hex); CFRelease(encoded);
   }
   CFRelease(extended); CFRelease(members);
  }
  if (decoded) CFRelease(decoded);
  if (description) CFRelease(description);
  if (apps) CFRelease(apps);
  if (status != errSecSuccess) break;
 }
 if (status == errSecSuccess && found != 1) status = errSecDecode;
 const char *password = "distributed-oauth-fixture";
 if (status == errSecSuccess) status = SecKeychainItemSetAccessWithPassword(item, access, (UInt32)strlen(password), password);
 if (acls) CFRelease(acls);
 if (access) CFRelease(access);
 if (item) CFRelease(item);
 if (search) CFRelease(search);
 if (keychain) CFRelease(keychain);
 return status;
}

// Metadata only. No password lookup, item creation, deletion or ACL mutation.
static OSStatus proof_metadata(const char *path, const char *service, const char *account,
 unsigned char **identity, int *identityLength, unsigned char **policy, int *policyLength) {
 SecKeychainAttribute attributes[] = {
  {kSecServiceItemAttr, (UInt32)strlen(service), (void *)service},
  {kSecAccountItemAttr, (UInt32)strlen(account), (void *)account}};
 SecKeychainAttributeList list = {2, attributes};
 SecKeychainSearchRef search = NULL;
 SecKeychainRef keychain = NULL;
 SecKeychainItemRef item = NULL, second = NULL;
 SecAccessRef access = NULL;
 CFArrayRef acls = NULL;
 CFDataRef reference = NULL, serialized = NULL;
 CFMutableArrayRef rows = CFArrayCreateMutable(NULL, 0, &kCFTypeArrayCallBacks);
 OSStatus status = errSecSuccess;
 if (path[0]) status = SecKeychainOpen(path, &keychain);
 if (status == errSecSuccess) status = SecKeychainSearchCreateFromAttributes(keychain, kSecGenericPasswordItemClass, &list, &search);
 if (status == errSecSuccess) status = SecKeychainSearchCopyNext(search, &item);
 // Proof precondition, not a second implementation of newest-item selection:
 // fingerprinting one of multiple matches would not identify the item ReadNative
 // actually selects. Refuse ambiguity before requesting any password data.
 if (status == errSecSuccess) {
  OSStatus next = SecKeychainSearchCopyNext(search, &second);
  if (next == errSecSuccess) status = errSecDuplicateItem;
  else if (next != errSecItemNotFound) status = next;
 }
 if (status == errSecSuccess) status = SecKeychainItemCreatePersistentReference(item, &reference);
 if (status == errSecSuccess) status = SecKeychainItemCopyAccess(item, &access);
 if (status == errSecSuccess) status = SecAccessCopyACLList(access, &acls);
 if (status == errSecSuccess) for (CFIndex i = 0; i < CFArrayGetCount(acls); i++) {
  SecACLRef acl = (SecACLRef)CFArrayGetValueAtIndex(acls, i);
  CFArrayRef apps = NULL;
  CFStringRef description = NULL;
  CSSM_ACL_KEYCHAIN_PROMPT_SELECTOR prompt = {0};
  status = SecACLCopySimpleContents(acl, &apps, &description, &prompt);
  CFArrayRef authorizations = SecACLCopyAuthorizations(acl);
  CFDictionaryRef partition = NULL;
  if (status == errSecSuccess && authorizations && CFArrayGetCount(authorizations) == 1 &&
      CFEqual(CFArrayGetValueAtIndex(authorizations, 0), CFSTR("ACLAuthorizationPartitionID"))) {
   status = proof_partition_description(description, &partition);
  }
  CFMutableArrayRef trusted = CFArrayCreateMutable(NULL, 0, &kCFTypeArrayCallBacks);
  if (status == errSecSuccess && apps) for (CFIndex j = 0; j < CFArrayGetCount(apps); j++) {
   CFDataRef app = NULL;
   status = SecTrustedApplicationCopyExternalRepresentation((SecTrustedApplicationRef)CFArrayGetValueAtIndex(apps, j), &app);
   if (status != errSecSuccess) break;
   CFArrayAppendValue(trusted, app); CFRelease(app);
  }
  // CopyContents exposes only scalar flags. SimpleContents also returns the
  // version. Serialize these semantic fields, not native-endian memory.
  int64_t versionValue = prompt.version, flagsValue = prompt.flags;
  CFNumberRef version = CFNumberCreate(NULL, kCFNumberSInt64Type, &versionValue);
  CFNumberRef flags = CFNumberCreate(NULL, kCFNumberSInt64Type, &flagsValue);
  CFMutableDictionaryRef row = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
  if (!authorizations) status = errSecInternalComponent;
  if (status == errSecSuccess) {
   CFDictionarySetValue(row, CFSTR("authorizations"), authorizations);
   CFDictionarySetValue(row, CFSTR("description"), partition ? (CFTypeRef)partition : (description ? description : CFSTR("")));
   CFDictionarySetValue(row, CFSTR("description-present"), description ? kCFBooleanTrue : kCFBooleanFalse);
   CFDictionarySetValue(row, CFSTR("applications"), trusted);
   CFDictionarySetValue(row, CFSTR("any-application"), apps ? kCFBooleanFalse : kCFBooleanTrue);
   CFDictionarySetValue(row, CFSTR("prompt-version"), version);
   CFDictionarySetValue(row, CFSTR("prompt-flags"), flags);
   CFArrayAppendValue(rows, row);
  }
  CFRelease(row); CFRelease(version); CFRelease(flags); CFRelease(trusted);
  if (authorizations) CFRelease(authorizations);
  if (description) CFRelease(description);
  if (partition) CFRelease(partition);
  if (apps) CFRelease(apps);
  if (status != errSecSuccess) break;
 }
 if (status == errSecSuccess) {
  // Transport only. Go decodes and canonicalizes semantic values; XML/plist
  // dictionary order, indentation and array ordering never enter the digest.
  serialized = CFPropertyListCreateData(NULL, rows, kCFPropertyListXMLFormat_v1_0, 0, NULL);
  if (!serialized) status = errSecInternalComponent;
 }
 if (status == errSecSuccess) {
  *identityLength = (int)CFDataGetLength(reference);
  *policyLength = (int)CFDataGetLength(serialized);
  *identity = malloc(*identityLength); *policy = malloc(*policyLength);
  if (!*identity || !*policy) status = errSecAllocate;
  else {
   memcpy(*identity, CFDataGetBytePtr(reference), *identityLength);
   memcpy(*policy, CFDataGetBytePtr(serialized), *policyLength);
  }
 }
 if (serialized) CFRelease(serialized);
 if (reference) CFRelease(reference);
 if (acls) CFRelease(acls);
 if (access) CFRelease(access);
 if (item) CFRelease(item);
 if (second) CFRelease(second);
 if (search) CFRelease(search);
 if (keychain) CFRelease(keychain);
 CFRelease(rows);
 return status;
}
*/
import "C"

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"unsafe"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/claudecredentials"
)

const providerNativeAvailable = true

func readProviderMetadata(profile claudecredentials.Profile) (providerMetadata, error) {
	return readProviderMetadataAt("", profile)
}

// Explicit paths exist only for owned temporary-Keychain regression fixtures.
// The live proof always uses the unchanged default search list.
func readProviderMetadataAt(path string, profile claudecredentials.Profile) (providerMetadata, error) {
	store := C.CString(path)
	defer C.free(unsafe.Pointer(store))
	service, account := C.CString(profile.Service), C.CString(profile.Account)
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	var identity, policy *C.uchar
	var identityLength, policyLength C.int
	//nolint:gocritic // cgo's generated pointer checks contain 0 == 0.
	status := C.proof_metadata(store, service, account, &identity, &identityLength, &policy, &policyLength)
	defer C.free(unsafe.Pointer(identity))
	defer C.free(unsafe.Pointer(policy))
	if status == C.errSecDuplicateItem {
		return providerMetadata{}, errors.New("ambiguous native Claude credential: multiple metadata matches; refusing to select an item")
	}
	if status != C.errSecSuccess {
		return providerMetadata{}, errors.New("could not snapshot existing native item identity and ACL")
	}
	acl := C.GoBytes(unsafe.Pointer(policy), policyLength)
	canonical, err := canonicalProviderACL(acl)
	if err != nil {
		return providerMetadata{}, err
	}
	accessPolicy, partitions, err := providerAccessPolicy(acl)
	if err != nil {
		return providerMetadata{}, err
	}
	return providerMetadata{
		identity:     sha256.Sum256(C.GoBytes(unsafe.Pointer(identity), identityLength)),
		policy:       sha256.Sum256(canonical),
		accessPolicy: sha256.Sum256(accessPolicy),
		partitions:   partitions,
		acl:          acl,
	}, nil
}

func providerMetadataFixtureVersion(path string) (uint32, error) {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var version C.UInt32
	if C.proof_keychain_version(name, &version) != C.errSecSuccess {
		return 0, errors.New("could not read owned temporary Keychain format")
	}
	return uint32(version), nil
}

func providerPartitionEncodingFixture(xml string, binary bool) ([]byte, error) {
	input := C.CString(xml)
	defer C.free(unsafe.Pointer(input))
	var output *C.uchar
	var length C.int
	var format C.int
	if binary {
		format = 1
	}
	status := C.proof_partition_encoding_fixture(input, format, &output, &length)
	defer C.free(unsafe.Pointer(output))
	if status != C.errSecSuccess {
		return nil, errors.New("synthetic partition encoding was rejected")
	}
	return C.GoBytes(unsafe.Pointer(output), length), nil
}

func extendProviderOwnedPartitionFixture(path string, profile claudecredentials.Profile) error {
	store, service, account := C.CString(path), C.CString(profile.Service), C.CString(profile.Account)
	defer C.free(unsafe.Pointer(store))
	defer C.free(unsafe.Pointer(service))
	defer C.free(unsafe.Pointer(account))
	if status := C.proof_extend_owned_partition_fixture(store, service, account); status != C.errSecSuccess {
		return fmt.Errorf("extend owned synthetic partition policy: macOS status %d", int(status))
	}
	return nil
}
