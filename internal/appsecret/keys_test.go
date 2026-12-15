package appsecret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testRef = "0123456789abcdef0123456789abcdef"
	testKey = "isolated test key\n"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestKeyLifecycle(t *testing.T) {
	dir := t.TempDir()
	must(t, Delete(dir, testRef))
	must(t, Save(dir, testRef, testKey))
	path := filepath.Join(dir, "github-app-keys", testRef+".pem")
	for p, mode := range map[string]os.FileMode{filepath.Dir(path): 0700, path: 0600} {
		info, err := os.Lstat(p)
		must(t, err)
		if info.Mode().Perm() != mode {
			t.Fatalf("permissions %04o, want %04o", info.Mode().Perm(), mode)
		}
	}
	if err := Save(dir, testRef, "replacement"); err == nil {
		t.Fatal("overwrote existing key")
	}
	got, err := Load(dir, testRef)
	must(t, err)
	if got != testKey {
		t.Fatal("key did not round trip")
	}
	must(t, Delete(dir, testRef))
	must(t, Delete(dir, testRef))
	if got, err := Load(dir, testRef); err == nil || got != "" {
		t.Fatal("deleted key still readable")
	}
}

func checkRefused(t *testing.T, dir, ref string) {
	t.Helper()
	got, readErr := Load(dir, ref)
	if got != "" {
		t.Fatal("returned unsafe entry")
	}
	for _, err := range []error{readErr, Save(dir, ref, testKey), Delete(dir, ref)} {
		if err == nil {
			t.Fatal("accepted unsafe path")
		}
		for _, sensitive := range []string{dir, ref, testKey} {
			if sensitive != "" && strings.Contains(err.Error(), sensitive) {
				t.Fatal("error disclosed key material or storage location")
			}
		}
	}
}

func TestRefValidation(t *testing.T) {
	dir := t.TempDir()
	for _, ref := range []string{"", testRef[1:], strings.ToUpper(testRef), "../" + testRef, testRef + "\n", testKey} {
		checkRefused(t, dir, ref)
	}
	for _, key := range []string{"", strings.Repeat("a", maxKeySize+1)} {
		if err := Save(dir, testRef, key); err == nil {
			t.Fatal("accepted empty or oversized key")
		}
	}
}

func TestUnsafeStore(t *testing.T) {
	for _, kind := range []string{"root-symlink", "root-writable", "directory-symlink", "directory-shared", "symlink", "hardlink", "shared-file"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			must(t, Save(dir, testRef, testKey))
			keys := filepath.Join(dir, "github-app-keys")
			path := filepath.Join(keys, testRef+".pem")
			switch kind {
			case "root-symlink":
				link := filepath.Join(t.TempDir(), "root")
				must(t, os.Symlink(dir, link))
				dir = link
			case "root-writable":
				must(t, os.Chmod(dir, 0770))
			case "directory-symlink":
				dir = t.TempDir()
				must(t, os.Symlink(keys, filepath.Join(dir, "github-app-keys")))
			case "directory-shared":
				must(t, os.Chmod(keys, 0755))
			case "symlink":
				must(t, os.Rename(path, path+".original"))
				must(t, os.Symlink(path+".original", path))
			case "hardlink":
				must(t, os.Link(path, path+".linked"))
			case "shared-file":
				must(t, os.Chmod(path, 0644))
			}
			checkRefused(t, dir, testRef)
			if _, err := os.Lstat(path); err != nil {
				t.Fatal("unexpected entry removed")
			}
		})
	}
}
