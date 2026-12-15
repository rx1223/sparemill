package apps

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/appsecret"
	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/githubapp"
)

var errDuplicateInstallation = errors.New("此 GitHub App 安装已连接，请在现有连接上更换私钥")

// Remember the verified owner using an actual authorized repository. A
// connection alone never enables a repository or assigns a Runner Pool.
func installationAnchor(names []string) (string, error) {
	if len(names) == 0 {
		return "", errors.New("此安装没有可用的私有仓库，请在 GitHub 授权至少一个未归档的私有仓库")
	}
	return names[0], nil
}

func (h *repositoryHub) manageKey(ctx context.Context, action string, f map[string]string) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	switch action {
	case "github-inspect":
		return githubapp.Inspect(ctx, f["identifier"], f["pem"])
	case "github-import":
		creds, owner, err := githubapp.SelectInstallation(ctx, f["identifier"], f["pem"], f["installation_id"])
		if err != nil {
			return nil, err
		}
		installation := coordinator.AppInstallation{AppID: creds.AppID, InstallationID: creds.InstallationID, Slug: creds.Slug, TokenPolicy: creds.TokenPolicy}
		if h.snapshot().account(appID(&installation)) != nil {
			return nil, errDuplicateInstallation
		}
		names, err := githubapp.PrivateRepositoriesForOwner(ctx, creds, owner)
		if err != nil {
			return nil, err
		}
		anchor, err := installationAnchor(names)
		if err != nil {
			return nil, err
		}
		return nil, h.stageKey(ctx, creds.PrivateKey, func(ref string) error {
			installation.KeyRef = ref
			return h.installConnection(anchor, installation)
		})
	case "github-secure-key", "github-replace-key":
		return nil, h.changeKey(ctx, f["id"], f["pem"], action == "github-secure-key")
	default:
		return nil, errChanged
	}
}

// stageKey owns the new reference until the roster has been committed.
// Never overwrite an old key in place, including on a failed settings save.
func (h *repositoryHub) stageKey(ctx context.Context, pem string, save func(string) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ref, err := appsecret.Store(h.dir, pem)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err == nil {
		err = save(ref)
	}
	if err != nil {
		return errors.Join(err, appsecret.Delete(h.dir, ref))
	}
	return nil
}

func (h *repositoryHub) changeKey(ctx context.Context, id, pem string, migrate bool) error {
	old := h.snapshot().account(id)
	if old == nil || old.App == nil || migrate && old.Draining {
		return errChanged
	}
	next := *old.App
	if migrate {
		if !appsecret.KeychainAvailable() || appsecret.Storage(next.KeyRef) != "file" || pem != "" {
			return errors.New("仅可将本机文件中的私钥移入可用的 macOS 钥匙串")
		}
		key, err := appsecret.Load(h.dir, next.KeyRef)
		if err != nil {
			return err
		}
		pem = key
		creds := githubapp.Credentials{AppID: next.AppID, InstallationID: next.InstallationID, PrivateKey: pem}
		if _, err := githubapp.NewSource(creds, old.Anchor); err != nil {
			return err
		}
	} else {
		// Verify the new key independently. Recovery must work even if the
		// previous key has already been revoked or lost.
		creds, owner, err := githubapp.SelectInstallation(ctx, strconv.FormatInt(next.AppID, 10), pem, strconv.FormatInt(next.InstallationID, 10))
		if err != nil {
			return err
		}
		if !strings.EqualFold(owner, ownerOf(old.Anchor)) {
			return errAppScope
		}
		next.Slug = creds.Slug
		next.TokenPolicy = creds.TokenPolicy
		if previous, err := appsecret.Load(h.dir, next.KeyRef); err == nil && githubapp.SameKey(previous, pem) {
			return errors.New("这把私钥正在使用，请选择 GitHub 新生成的私钥")
		}
	}
	if err := h.stageKey(ctx, pem, func(ref string) error {
		next.KeyRef = ref
		return h.swapKey(ctx, *old, next, migrate)
	}); err != nil {
		return err
	}
	if err := h.deleteUnusedKey(old.App.KeyRef); err != nil {
		return errors.New("新私钥已生效，但未能清理旧的本机密钥，请检查本机存储权限")
	}
	return nil
}

func (h *repositoryHub) swapKey(ctx context.Context, old githubConnection, next coordinator.AppInstallation, migrate bool) error {
	h.edit.Lock()
	defer h.edit.Unlock()
	before := h.snapshot()
	if a := before.account(old.ID); a == nil || a.App != old.App || a.Draining != old.Draining {
		return errChanged
	}
	// Use the same lock order as disconnect. Include dormant App references
	// on PAT-backed panels, but leave their active token caches untouched.
	prepared := map[*control]func(){}
	for _, r := range before.Repositories {
		if appID(r.Settings.GitHubApp) != old.ID {
			continue
		}
		c := r.panel
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.retired || c.setup != nil || migrate && r.Draining || c.settings.GitHubApp == nil ||
			*c.settings.GitHubApp != *old.App || c.settings.AuthMode != r.Settings.AuthMode {
			return errChanged
		}
		prepared[c] = nil
		if r.GitHubID == old.ID {
			// Finished registrations may be stuck waiting for the replacement
			// credential to unregister. Keep the original engine and its journal.
			if c.engine == nil || c.engine.Active() != 0 {
				return errors.New("有运行中的租约，请在所有任务结束后修改配置")
			}
			if migrate && c.owns("", "") {
				return errDraining
			}
			swap, err := c.engine.PrepareAppKey(next, h.dir)
			if err != nil {
				return err
			}
			prepared[c] = swap
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.copyLocked()
	a := s.account(old.ID)
	if a == nil || a.App != old.App || a.Draining != old.Draining || ctx.Err() != nil || h.ctx.Err() != nil {
		return errChanged
	}
	a.App = &next
	a.checkSequence++
	// Repository access and runner registration have their own checks.
	// A successful key change alone cannot certify them.
	a.verified, a.problem = false, ""
	for i := range s.Repositories {
		r := &s.Repositories[i]
		if appID(r.Settings.GitHubApp) != old.ID {
			continue
		}
		if _, ok := prepared[r.panel]; !ok {
			return errChanged
		}
		r.Settings.GitHubApp = a.App
	}
	if err := h.commitLocked(s); err != nil {
		return err
	}
	for panel, publish := range prepared {
		panel.settings.GitHubApp = a.App
		if publish != nil {
			publish()
		}
	}
	return nil
}
