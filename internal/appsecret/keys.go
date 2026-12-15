// Package appsecret stores Coordinator's GitHub App key separately from its
// other settings. Only a random key reference belongs in settings.json.
package appsecret

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

const maxKeySize = 64 << 10

var (
	validRef  = regexp.MustCompile(`^[a-f0-9]{32}$`)
	errStore  = errors.New("cannot store GitHub App private key in the private data directory")
	errRead   = errors.New("GitHub App private key is unavailable or has unsafe permissions")
	errRemove = errors.New("cannot remove GitHub App private key")
)

func owned(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == os.Geteuid()
}

// The existing Coordinator directory is the trust boundary. Reject symlinks
// and directories that other accounts could modify, rather than fixing modes
// on a directory we may not own.
func trustedDirectory(dir string) bool {
	root, err := os.Lstat(filepath.Clean(dir))
	return dir != "" && err == nil && root.IsDir() && owned(root) && root.Mode().Perm()&0022 == 0
}

func keyPath(dir, ref string, create bool) (string, error) {
	if !validRef.MatchString(ref) || !trustedDirectory(dir) {
		return "", errRead
	}
	keys := filepath.Join(dir, "github-app-keys")
	if create {
		if err := os.Mkdir(keys, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", errStore
		}
	}
	info, err := os.Lstat(keys)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !owned(info) || info.Mode().Perm() != 0700 {
		return "", errRead
	}
	return filepath.Join(keys, ref+".pem"), nil
}

// Save never overwrites a key. The caller publishes ref only after Save
// succeeds and can remove the previous key once settings have been committed.
func Save(dir, ref, pem string) error {
	if len(pem) == 0 || len(pem) > maxKeySize {
		return errStore
	}
	path, err := keyPath(dir, ref, true)
	if err != nil {
		return errStore
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return errStore
	}
	if info, statErr := f.Stat(); statErr != nil || !privateFile(info) {
		_ = f.Close()
		_ = os.Remove(path)
		return errStore
	}
	if _, err = f.WriteString(pem); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err != nil || closeErr != nil {
		_ = os.Remove(path)
		return errStore
	}
	return nil
}

func privateFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1 && info.Mode().IsRegular() && owned(info) && info.Mode().Perm() == 0600
}

func Load(dir, ref string) (string, error) {
	if Storage(ref) == "keychain" {
		return loadKeychain(dir, ref)
	}
	path, err := keyPath(dir, ref, false)
	if err != nil {
		return "", errRead
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", errRead
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !privateFile(info) || info.Size() < 1 || info.Size() > maxKeySize {
		return "", errRead
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeySize+1))
	if err != nil || int64(len(data)) != info.Size() {
		return "", errRead
	}
	return string(data), nil
}

// Delete is idempotent for missing keys. Never remove an unexpected entry.
func Delete(dir, ref string) error {
	if Storage(ref) == "keychain" {
		return deleteKeychain(dir, ref)
	}
	path, err := keyPath(dir, ref, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errRemove
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !privateFile(info) || os.Remove(path) != nil {
		return errRemove
	}
	return nil
}
