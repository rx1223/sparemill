//go:build darwin && cgo

package appsecret

import (
	"os"
	"testing"
)

// Opt in explicitly: this creates and removes one synthetic generic password
// using a temporary data directory and a fresh random reference.
func TestNativeKeychainRoundTrip(t *testing.T) {
	if os.Getenv("SPAREMILL_TEST_KEYCHAIN") != "1" {
		t.Skip("set SPAREMILL_TEST_KEYCHAIN=1 to exercise macOS Keychain")
	}
	dir := t.TempDir()
	ref, err := Store(dir, testKey)
	must(t, err)
	t.Cleanup(func() { must(t, Delete(dir, ref)) })
	if Storage(ref) != "keychain" {
		t.Fatal("expected a Keychain reference")
	}
	if got, err := Load(dir, ref); err != nil || got != testKey {
		t.Fatal("synthetic key did not round trip")
	}
	must(t, Delete(dir, ref))
	if got, err := Load(dir, ref); err == nil || got != "" {
		t.Fatal("deleted key still readable")
	}
}
