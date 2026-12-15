package coordinator

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/githubapp"
)

func TestAppKeySharedAcrossIndependentRepositoryJournals(t *testing.T) {
	root := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	install := &AppInstallation{AppID: 1, InstallationID: 2, KeyRef: strings.Repeat("c", 32)}
	privateKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := appsecret.Save(root, install.KeyRef, string(privateKey)); err != nil {
		t.Fatal(err)
	}
	cfg := Settings{
		Repository: "team/project", CPUs: 2, MemoryMiB: 2048, GitHubToken: "unused",
		AuthMode: "app", GitHubApp: install,
	}
	first, err := New(cfg, root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Repository = "team/another"
	dir := filepath.Join(root, "another")
	second, err := NewWithKeyDir(cfg, dir, root)
	if err != nil {
		t.Fatal(err)
	}
	if first.api.appErr != nil || second.api.appErr != nil || first.api.app == nil || second.api.app == nil ||
		first.api.app == second.api.app || first.api.token != "" || second.api.token != "" || first.file == second.file {
		t.Fatal("shared key must preserve separate App token caches and separate lease journals without using PAT")
	}
	if _, err := os.Stat(filepath.Join(dir, "github-app-keys")); !os.IsNotExist(err) {
		t.Fatal("shared App key must not be copied to an individual repository directory")
	}

	// Permissions errors and missing app credentials are reported before any
	// GitHub calls. The saved PAT cannot enumerate repositories in their place.
	if repos, err := AppRepositories(context.Background(), cfg, dir); repos != nil || err == nil || strings.Contains(err.Error(), install.KeyRef) {
		t.Fatal("unexpected key fallback or error disclosure")
	}
	cfg.GitHubApp = nil
	if repos, err := AppRepositories(context.Background(), cfg, root); repos != nil || !errors.Is(err, githubapp.ErrNotInstalled) {
		t.Fatal("unconfigured App must never consult PAT")
	}
}
