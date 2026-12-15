//go:build darwin && cgo

package appsecret

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Security.h>

// Use local generic passwords in the user's default Keychain. Match both
// service and account on every operation, especially deletion.
static CFMutableDictionaryRef appKeyQuery(const UInt8 *account, CFIndex n) {
	CFStringRef name = CFStringCreateWithBytes(NULL, account, n, kCFStringEncodingASCII, false);
	if (!name) return NULL;
	CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	if (query) {
		CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
		CFDictionarySetValue(query, kSecAttrService, CFSTR("dev.local-ci.coordinator.github-app"));
		CFDictionarySetValue(query, kSecAttrAccount, name);
	}
	CFRelease(name);
	return query;
}

static bool appKeyAdd(const UInt8 *account, CFIndex n, const UInt8 *key, CFIndex length) {
	CFMutableDictionaryRef query = appKeyQuery(account, n);
	if (!query) return false;
	CFDataRef data = CFDataCreate(NULL, key, length);
	if (!data) {
		CFRelease(query);
		return false;
	}
	CFDictionarySetValue(query, kSecAttrLabel, CFSTR("SpareMill Coordinator - GitHub App"));
	CFDictionarySetValue(query, kSecValueData, data);
	CFRelease(data);
	OSStatus result = SecItemAdd(query, NULL);
	CFRelease(query);
	return result == errSecSuccess;
}

static CFIndex appKeyRead(const UInt8 *account, CFIndex n, UInt8 *out, CFIndex capacity) {
	CFMutableDictionaryRef query = appKeyQuery(account, n);
	if (!query) return 0;
	CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef data = NULL;
	OSStatus result = SecItemCopyMatching(query, &data);
	CFRelease(query);
	CFIndex length = 0;
	if (result == errSecSuccess && data && CFGetTypeID(data) == CFDataGetTypeID()) {
		CFIndex size = CFDataGetLength(data);
		if (size > 0 && size <= capacity) {
			CFDataGetBytes(data, CFRangeMake(0, size), out);
			length = size;
		}
	}
	if (data) CFRelease(data);
	return length;
}

static bool appKeyDelete(const UInt8 *account, CFIndex n) {
	CFMutableDictionaryRef query = appKeyQuery(account, n);
	if (!query) return false;
	OSStatus result = SecItemDelete(query);
	CFRelease(query);
	return result == errSecSuccess || result == errSecItemNotFound;
}
*/
import "C"

import "unsafe"

type macKeychain struct{}

func platformKeychain() keychain { return macKeychain{} }

// Both CFStringCreateWithBytes and CFDataCreate copy their inputs. The
// Security calls never retain Go pointers or expose data to a subprocess.
func (macKeychain) add(account, value string) bool {
	return bool(C.appKeyAdd(stringData(account), C.CFIndex(len(account)),
		stringData(value), C.CFIndex(len(value))))
}

func (macKeychain) read(account string) (string, bool) {
	buf := make([]byte, maxKeySize)
	defer clear(buf)
	n := C.appKeyRead(stringData(account), C.CFIndex(len(account)), (*C.UInt8)(&buf[0]), C.CFIndex(len(buf)))
	return string(buf[:n]), n > 0
}

func (macKeychain) remove(account string) bool {
	return bool(C.appKeyDelete(stringData(account), C.CFIndex(len(account))))
}

func stringData(s string) *C.UInt8 { return (*C.UInt8)(unsafe.StringData(s)) }
