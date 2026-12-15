package appsecret

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewStoreSupportsLegacyFileAndKeychainTogether(t *testing.T) {
	UseTestStore(t)
	if !KeychainAvailable() {
		t.Fatal("expected Keychain support")
	}
	dir := t.TempDir()
	ref, err := Store(dir, testKey)
	must(t, err)
	if Storage(ref) != "keychain" || !validRef.MatchString(strings.TrimPrefix(ref, keychainPrefix)) {
		t.Fatal("invalid Keychain reference")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("Keychain storage wrote to disk")
	}
	other := t.TempDir()
	if got, err := Load(other, ref); err == nil || got != "" {
		t.Fatal("read a different Coordinator's key")
	}
	must(t, Delete(other, ref))

	// Older file references remain valid, even with the same ID suffix.
	old := strings.TrimPrefix(ref, keychainPrefix)
	must(t, Save(dir, old, "legacy"))
	if Storage(old) != "file" {
		t.Fatal("legacy reference not identified")
	}
	second, err := Store(dir, testKey)
	must(t, err)
	if second == ref {
		t.Fatal("same secret reused a reference")
	}
	got, err := Load(dir, ref)
	must(t, err)
	if got != testKey {
		t.Fatal("Keychain key did not round trip")
	}
	must(t, Delete(dir, ref))
	must(t, Delete(dir, ref))
	if got, err := Load(dir, ref); err == nil || got != "" {
		t.Fatal("missing Keychain entry fell back to disk")
	}
	for id, want := range map[string]string{old: "legacy", second: testKey} {
		got, err := Load(dir, id)
		must(t, err)
		if got != want {
			t.Fatal("deletion affected another reference")
		}
	}
}

func TestKeychainChecksDirectoryAndReference(t *testing.T) {
	UseTestStore(t)
	dir := t.TempDir()
	for _, ref := range []string{"kc-", "kc-" + testRef + "\n", "kc-" + strings.ToUpper(testRef), "kc-../" + testRef} {
		checkRefused(t, dir, ref)
	}
	for _, key := range []string{"", strings.Repeat("k", maxKeySize+1)} {
		if ref, err := Store(dir, key); err == nil || ref != "" {
			t.Fatal("accepted invalid secret")
		}
	}
	ref, err := Store(dir, testKey)
	must(t, err)
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(dir, link))
	must(t, os.Chmod(dir, 0770))
	for _, d := range []string{"", dir, link} {
		checkRefused(t, d, ref)
		if got, err := Store(d, testKey); err == nil || got != "" {
			t.Fatal("used an unsafe Coordinator directory")
		}
	}
}

type inaccessibleKeychain struct {
	memoryKeychain
	locked, denyRemoval bool
}

func (kc *inaccessibleKeychain) add(account, value string) bool {
	return !kc.locked && kc.memoryKeychain.add(account, value)
}

func (kc *inaccessibleKeychain) read(string) (string, bool) { return "", false }

func (kc *inaccessibleKeychain) remove(account string) bool {
	return !kc.denyRemoval && kc.memoryKeychain.remove(account)
}

func TestKeychainFailuresNeverDowngradeOrPersist(t *testing.T) {
	dir := t.TempDir()
	unreadable := &inaccessibleKeychain{}
	for _, kc := range []keychain{nil, &inaccessibleKeychain{locked: true}, unreadable} {
		ref, err := store(dir, testKey, kc, true)
		if ref != "" || err != errKeychainStore {
			t.Fatal("accepted an unavailable Keychain")
		}
	}
	unreadable.items.Range(func(_, _ any) bool {
		t.Error("read-back failure left a new key behind")
		return false
	})
	ref, err := store(dir, testKey, &inaccessibleKeychain{denyRemoval: true}, true)
	if ref != "" || err == nil || !strings.Contains(err.Error(), "remove") || strings.Contains(err.Error(), testKey) {
		t.Fatal("failed rollback must issue a safe cleanup warning")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("Keychain failure wrote to disk")
	}
}

func TestFileOnlyStore(t *testing.T) {
	dir := t.TempDir()
	ref, err := store(dir, testKey, nil, false)
	must(t, err)
	if !validRef.MatchString(ref) || Storage(ref) != "file" {
		t.Fatal("invalid file reference")
	}
	if got, err := Load(dir, ref); err != nil || got != testKey {
		t.Fatal("file-backed key did not round trip")
	}
	must(t, Delete(dir, ref))
}

func TestBuildWithoutKeychain(t *testing.T) {
	if KeychainAvailable() {
		t.Skip("native Keychain support enabled")
	}
	dir := t.TempDir()
	ref, err := Store(dir, testKey)
	if runtime.GOOS == "darwin" {
		if err == nil || ref != "" {
			t.Fatal("macOS requires Keychain support")
		}
	} else {
		must(t, err)
		if Storage(ref) != "file" {
			t.Fatal("expected file-backed storage")
		}
	}
	checkRefused(t, dir, keychainPrefix+testRef)
}
