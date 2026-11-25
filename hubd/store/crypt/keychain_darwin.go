//go:build darwin && cgo

// This file is the macOS platform root for the hub's data encryption key: a
// key encryption key (KEK) kept in the operator's login Keychain, which the hub
// reads at boot and uses to unwrap the DEK sitting in the hub's data directory. It
// implements the crypt.KeyProvider seam, so the store, the recovery keyslot and
// the setup bootstrap never see which platform they are on.
//
// WHY NOT THE SECURE ENCLAVE, which this file used to be. An Enclave key is
// non-extractable, which is strictly better than anything here — and it cannot
// be used by this product as it is distributed. Storing a permanent Enclave key
// needs kSecAttrIsPermanent, which needs a binary signed with a Developer ID and
// a provisioned entitlement; the release ships unsigned tarballs, and an
// unsigned or ad-hoc-signed binary is refused with OSStatus -34018,
// errSecMissingEntitlement. Measured on an M4 Pro, unsigned and ad-hoc signed,
// with and without a keychain-access-groups entitlement — an ad-hoc signature
// claiming that entitlement is killed outright by the kernel. So the macOS hub
// could not complete its own bootstrap.
//
// This is closed rather than deferred: the operator has decided there will be no
// Developer ID, and signing is the only thing that would open it.
//
// WHAT IT COSTS: the KEK is extractable. It is a 256-bit random value in a
// Keychain item, not a key welded into a chip. What still holds is the threat
// the design names first — the database at rest. The login Keychain is
// encrypted with the operator's login password, so a stolen disk or a copied
// backup yields the wrapped DEK and no way to open it. What is weaker than the
// Enclave: anything that can satisfy the item's ACL while the operator is
// logged in can read the KEK.
//
// WHY THE ACL IS LEFT AT ITS DEFAULT, which trusts only the application that
// created the item. That is the hub itself, so the hub reads its own key with
// no prompt, at every login, unattended — which is the requirement, because
// this daemon is started by launchd when the operator logs in and nobody is
// watching it. It is also why the item is NOT created with "any application"
// access: that would let any process running as the operator read the key with
// one command, which is the design's third clause ("a file read by something
// that is not the hub") given away.
//
// The consequence is that replacing the binary — `brew upgrade` — changes the
// application the ACL was written for, and macOS asks the operator once. That
// is deliberate and was chosen with the operator: a dialog on upgrade, never
// one at login. Measured on hardware: v1 stores and reads unattended, including
// from a LaunchAgent with no terminal; a differently-built v2 is refused with
// errSecAuthFailed until the operator approves it.
//
// It is compiled only on darwin *with cgo* (the build tag above) and reaches the
// Keychain through the Security framework. Everywhere else — every non-darwin
// build, and a darwin build with CGO_ENABLED=0 — keychain_stub.go supplies a
// stub that refuses at construction, so a macOS hub must be built on a Mac with
// cgo. `packaging/darwin-hubd.sh` does that and `packaging/darwin-hubd-verify.sh`
// refuses to package a build that answers CGO_ENABLED=0.
package crypt

/*
#cgo darwin LDFLAGS: -framework CoreFoundation -framework Security
#include <stdlib.h>
#include <string.h>
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// kc_query builds the dictionary that names one generic password: this hub's
// KEK, under a service and account the hub chooses.
static CFDictionaryRef kc_query(const char *service, const char *account,
                                const void **extraKeys, const void **extraVals, int extra) {
	CFStringRef svc = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
	CFStringRef acct = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);

	CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(q, kSecAttrService, svc);
	CFDictionarySetValue(q, kSecAttrAccount, acct);
	for (int i = 0; i < extra; i++) {
		CFDictionarySetValue(q, extraKeys[i], extraVals[i]);
	}

	CFRelease(svc);
	CFRelease(acct);
	return q;
}

// kc_load copies the KEK out of the Keychain. Returns the OSStatus; 0 is
// success and the caller frees *out.
//
// User interaction is deliberately NOT disabled. At login the hub is the
// application the item's ACL trusts and no dialog appears; after an upgrade it
// is not, and the operator is asked once. Refusing interaction would turn that
// one dialog into a hub that will not start.
static int kc_load(const char *service, const char *account, unsigned char **out, int *outLen) {
	const void *keys[] = {kSecReturnData, kSecMatchLimit};
	const void *vals[] = {kCFBooleanTrue, kSecMatchLimitOne};
	CFDictionaryRef q = kc_query(service, account, keys, vals, 2);

	CFTypeRef res = NULL;
	OSStatus st = SecItemCopyMatching(q, &res);
	CFRelease(q);
	if (st != errSecSuccess) {
		// The out-parameter is undefined on failure rather than guaranteed NULL,
		// so anything that did come back is released rather than leaked.
		if (res != NULL) {
			CFRelease(res);
		}
		return (int)st;
	}

	CFDataRef d = (CFDataRef)res;
	*outLen = (int)CFDataGetLength(d);
	*out = malloc((size_t)*outLen);
	if (*out == NULL) {
		CFRelease(d);
		return (int)errSecAllocate;
	}
	memcpy(*out, CFDataGetBytePtr(d), (size_t)*outLen);
	CFRelease(d);
	return 0;
}

// kc_delete removes the item. Used only by this package's tests — see deleteKEK.
static int kc_delete(const char *service, const char *account) {
	CFDictionaryRef q = kc_query(service, account, NULL, NULL, 0);
	OSStatus st = SecItemDelete(q);
	CFRelease(q);
	return (int)st;
}

// kc_add stores the KEK. The ACL is left at its default, which trusts the
// application that created the item and nothing else — see the file comment.
static int kc_add(const char *service, const char *account, const unsigned char *data, int len) {
	CFDataRef value = CFDataCreate(NULL, (const UInt8 *)data, (CFIndex)len);
	const void *keys[] = {kSecValueData};
	const void *vals[] = {value};
	CFDictionaryRef q = kc_query(service, account, keys, vals, 1);

	OSStatus st = SecItemAdd(q, NULL);

	CFRelease(q);
	CFRelease(value);
	return (int)st;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// DefaultKeychainService is the Keychain service name the hub's KEK is stored
// under. It is the reverse-DNS name of the daemon, so an operator looking at
// Keychain Access can tell what the item is for.
//
// The item goes to the operator's *default* keychain, which this file and the
// design call the login Keychain because that is what it is on a Mac nobody has
// reconfigured. Nothing here names a keychain explicitly: doing so needs the
// deprecated SecKeychain API, and following the operator's own default is the
// better behaviour anyway.
const DefaultKeychainService = "com.github.svenandbits.distributed-sbx.hubd.dek-kek"

// keychainAccount names the item within the service. One hub, one KEK.
const keychainAccount = "hub-dek-kek"

// The OSStatus values this code actually meets. Named, because the number on
// its own sends an operator to a search engine.
const (
	statusItemNotFound = -25300 // errSecItemNotFound
	statusAuthFailed   = -25293 // errSecAuthFailed
	statusNoInteract   = -25308 // errSecInteractionNotAllowed
	statusDuplicate    = -25299 // errSecDuplicateItem
	statusNeedInteract = -25315 // errSecInteractionRequired
	statusUserCanceled = -128   // errSecUserCanceled
)

// ErrNoKeychainKEK reports a hub whose Keychain holds no KEK. On the unwrap
// path that means the wrapped DEK in the hub's data directory was sealed under a key
// this machine no longer has — a Keychain item deleted, or a database carried
// here from another Mac. `distributed-hubd recover` is the way back: it opens
// the DEK with the recovery code the operator was shown once and wraps it to a
// KEK in this machine's Keychain.
var ErrNoKeychainKEK = errors.New("crypt: no key encryption key in the login Keychain")

// ErrKeychainRefused reports a Keychain that would not hand the KEK over. The
// usual cause is an upgrade: the item's ACL trusts the binary that created it,
// and a replaced binary must be approved once by the operator.
var ErrKeychainRefused = errors.New("crypt: the login Keychain refused this binary the KEK")

// KeychainProvider is the macOS crypt.KeyProvider: it wraps and unwraps the DEK
// under a KEK held in the operator's login Keychain.
type KeychainProvider struct {
	service string
}

// OpenKeychainProvider builds the provider. It deliberately touches nothing:
// the Keychain is reached on the first Wrap or Unwrap, so a hub that has no
// encryption bootstrapped yet — and therefore never unwraps — never asks the
// Keychain for anything and never causes a dialog.
//
// An empty service name is DefaultKeychainService.
func OpenKeychainProvider(service string) (*KeychainProvider, error) {
	if service == "" {
		service = DefaultKeychainService
	}

	return &KeychainProvider{service: service}, nil
}

// Wrap seals the DEK under the Keychain's KEK, creating that KEK on first use.
// This runs once, in setup, on a hub being bootstrapped.
func (p *KeychainProvider) Wrap(dek []byte) ([]byte, error) {
	kek, err := p.loadOrCreateKEK()
	if err != nil {
		return nil, err
	}

	software, err := NewSoftwareProvider(kek)
	if err != nil {
		return nil, fmt.Errorf("build the KEK cipher: %w", err)
	}

	return software.Wrap(dek)
}

// Unwrap opens a wrapped DEK with the Keychain's KEK. This runs at every boot.
// A missing KEK is ErrNoKeychainKEK rather than a fresh one: minting a new KEK
// here would leave the wrapped DEK on disk unopenable for ever and look like it
// had worked.
func (p *KeychainProvider) Unwrap(wrapped []byte) ([]byte, error) {
	kek, err := p.loadKEK()
	if err != nil {
		return nil, err
	}

	software, err := NewSoftwareProvider(kek)
	if err != nil {
		return nil, fmt.Errorf("build the KEK cipher: %w", err)
	}

	return software.Unwrap(wrapped)
}

// loadKEK reads the KEK, and fails if there is not one.
func (p *KeychainProvider) loadKEK() ([]byte, error) {
	service := C.CString(p.service)
	defer C.free(unsafe.Pointer(service))
	account := C.CString(keychainAccount)
	defer C.free(unsafe.Pointer(account))

	var buf *C.uchar
	var n C.int

	switch status := int(C.kc_load(service, account, &buf, &n)); status {
	case 0:
		defer C.free(unsafe.Pointer(buf))
		kek := C.GoBytes(unsafe.Pointer(buf), n)
		if len(kek) != DEKSize {
			return nil, fmt.Errorf(
				"crypt: the KEK in the login Keychain is %d bytes, want %d",
				len(kek), DEKSize,
			)
		}

		return kek, nil

	case statusItemNotFound:
		return nil, fmt.Errorf("%w (service %s)", ErrNoKeychainKEK, p.service)

	case statusAuthFailed, statusNoInteract, statusNeedInteract, statusUserCanceled:
		return nil, fmt.Errorf(
			"%w (OSStatus %d). The Keychain item was created by a different build "+
				"of this daemon — approve it once when macOS asks, and this hub reads "+
				"it unattended from then on",
			ErrKeychainRefused, status,
		)

	default:
		return nil, fmt.Errorf("crypt: read the KEK from the login Keychain: OSStatus %d", status)
	}
}

// loadOrCreateKEK reads the KEK, or draws and stores a fresh one. The read
// comes first so a second bootstrap reuses the key rather than orphaning
// everything sealed under the old one.
func (p *KeychainProvider) loadOrCreateKEK() ([]byte, error) {
	kek, err := p.loadKEK()
	if err == nil {
		return kek, nil
	}
	if !errors.Is(err, ErrNoKeychainKEK) {
		return nil, err
	}

	kek, err = NewDEK()
	if err != nil {
		return nil, fmt.Errorf("draw a KEK: %w", err)
	}

	service := C.CString(p.service)
	defer C.free(unsafe.Pointer(service))
	account := C.CString(keychainAccount)
	defer C.free(unsafe.Pointer(account))

	switch status := int(C.kc_add(service, account,
		(*C.uchar)(unsafe.Pointer(&kek[0])), C.int(len(kek)))); status {
	case 0:
		return kek, nil

	case statusDuplicate:
		// Something stored one between the read above and this write. Take
		// theirs: two hubs disagreeing about the KEK is worse than either.
		return p.loadKEK()

	default:
		return nil, fmt.Errorf(
			"crypt: store the KEK in the login Keychain: OSStatus %d", status,
		)
	}
}

// deleteKEK removes the Keychain item this provider uses, reporting a service
// that has none as success.
//
// Nothing in the product deletes the hub's KEK: doing so would leave the
// wrapped DEK in the hub's data directory unopenable for ever, which is why there is no
// verb for it. It exists for this package's tests, which must leave the
// operator's Keychain as they found it — and it cannot live in the test file,
// because cgo is not available from one.
//
// Leaving items behind is not the small untidiness it first looks like. `go
// test` builds a fresh binary whenever the package changes, and a fresh binary
// is a different application to the ACL that trusts the one which created the
// item — so the next run of an edited package would meet the approval dialog
// this design deliberately reserves for upgrades, in the middle of an
// unattended suite.
func (p *KeychainProvider) deleteKEK() error {
	service := C.CString(p.service)
	defer C.free(unsafe.Pointer(service))
	account := C.CString(keychainAccount)
	defer C.free(unsafe.Pointer(account))

	switch status := int(C.kc_delete(service, account)); status {
	case 0, statusItemNotFound:
		return nil
	default:
		return fmt.Errorf(
			"crypt: remove the KEK from the Keychain (service %s): OSStatus %d",
			p.service, status,
		)
	}
}
