package appsecret

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const keychainPrefix = "kc-"

var (
	errKeychainStore = errors.New("cannot save the GitHub App private key in macOS Keychain. Check Keychain access and try again")
	errKeychainLoad  = errors.New("cannot read the GitHub App private key from macOS Keychain. Check Keychain access or reconnect the app")
)

type keychain interface {
	add(account, value string) bool
	read(account string) (string, bool)
	remove(account string) bool
}

var (
	vaultMu sync.RWMutex
	vault   = platformKeychain()
)

func currentKeychain() keychain {
	vaultMu.RLock()
	defer vaultMu.RUnlock()
	return vault
}

// KeychainAvailable reports native support. Permissions and lock status are
// checked by the OS on each operation, never by probing an existing secret.
func KeychainAvailable() bool { return currentKeychain() != nil }

// Storage describes a saved reference, independent of the current OS.
func Storage(ref string) string {
	if strings.HasPrefix(ref, keychainPrefix) {
		return "keychain"
	}
	return "file"
}

// A copied settings file must not grant access to another Coordinator's key.
// Use a digest so the account field reveals neither the path nor the reference.
func keychainAccount(dir, ref string) (string, bool) {
	id, ok := strings.CutPrefix(ref, keychainPrefix)
	if !ok || !validRef.MatchString(id) || !trustedDirectory(dir) {
		return "", false
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", false
	}
	hash := sha256.Sum256([]byte(root + "\x00" + id))
	return hex.EncodeToString(hash[:]), true
}

// Store creates a fresh reference. macOS never falls back to an unencrypted
// file, even if the binary was built without cgo or the keychain is locked.
func Store(dir, pem string) (string, error) {
	return store(dir, pem, currentKeychain(), runtime.GOOS == "darwin")
}

func store(dir, pem string, kc keychain, requireKeychain bool) (string, error) {
	var id [16]byte
	if len(pem) == 0 || len(pem) > maxKeySize {
		return "", errors.New("invalid GitHub App private key size")
	}
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("cannot create a GitHub App private key reference")
	}
	ref := hex.EncodeToString(id[:])
	if kc == nil && !requireKeychain {
		if err := Save(dir, ref, pem); err != nil {
			return "", err
		}
		return ref, nil
	}
	ref = keychainPrefix + ref
	account, ok := keychainAccount(dir, ref)
	if !ok || kc == nil || !kc.add(account, pem) {
		return "", errKeychainStore
	}
	// Check read access before a caller persists the reference in settings.
	if got, ok := kc.read(account); !ok || got != pem {
		if !kc.remove(account) {
			return "", errors.New("cannot verify or remove the new GitHub App key. Check the SpareMill entry in macOS Keychain")
		}
		return "", errKeychainStore
	}
	return ref, nil
}

func loadKeychain(dir, ref string) (string, error) {
	kc := currentKeychain()
	account, ok := keychainAccount(dir, ref)
	if !ok || kc == nil {
		return "", errKeychainLoad
	}
	value, ok := kc.read(account)
	if !ok || len(value) == 0 || len(value) > maxKeySize {
		return "", errKeychainLoad
	}
	return value, nil
}

func deleteKeychain(dir, ref string) error {
	kc := currentKeychain()
	account, ok := keychainAccount(dir, ref)
	if !ok || kc == nil || !kc.remove(account) {
		return errRemove
	}
	return nil
}
