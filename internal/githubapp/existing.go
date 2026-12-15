package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// AppInfo is the full public result of inspection. Keep signing material,
// installation permissions and GitHub's raw responses out of the picker.
type AppInfo struct {
	AppID         int64          `json:"app_id"`
	AppSlug       string         `json:"app_slug"`
	Installations []Installation `json:"installations"`
}

type Installation struct {
	ID         string `json:"id"`
	Owner      string `json:"owner"`
	Suspended  bool   `json:"suspended"`
	sufficient bool
	policy     TokenPolicy
}

// Existing Apps may also be used by unrelated tools. Do not inherit their
// extra grants. Guided registrations already have a minimal manifest.
type TokenPolicy string

const (
	ciOnly        TokenPolicy = "ci"
	ciWithPreview TokenPolicy = "ci-with-preview"
)

func (p TokenPolicy) permissions() (map[string]string, error) {
	switch p {
	case "":
		return nil, nil
	case ciOnly, ciWithPreview:
		m := map[string]string{"actions": "write", "administration": "write", "metadata": "read"}
		if p == ciWithPreview {
			m["contents"] = "read"
		}
		return m, nil
	default:
		return nil, ErrAccessDenied
	}
}

type installationResponse struct {
	ID          int64
	AppID       int64  `json:"app_id"`
	Slug        string `json:"app_slug"`
	Account     struct{ Login string }
	SuspendedAt *time.Time `json:"suspended_at"`
	Permissions struct{ Actions, Administration, Contents string }
}

var (
	ownerPattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*$`)
	clientPattern         = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{1,99}$`)
	errChooseInstallation = errors.New("请选择一个 GitHub App 安装账号")
)

// Read the canonical App ID from GitHub even when the administrator only
// knows the Client ID. Only the short-lived JWT is sent over the network.
func identify(ctx context.Context, identifier, pem string) (app, AppInfo, error) {
	var a app
	identifier = strings.TrimSpace(identifier)
	if clientPattern.MatchString(identifier) {
		a.clientID = identifier
	} else if id, err := strconv.ParseInt(identifier, 10, 64); err == nil && id > 0 && strconv.FormatInt(id, 10) == identifier {
		a.id = id
	} else {
		return app{}, AppInfo{}, errors.New("请填写有效的 App ID 或 Client ID")
	}
	key, err := parseKey(pem)
	if err != nil {
		return app{}, AppInfo{}, err
	}
	a.key = key
	var info struct {
		ID       int64
		Slug     string
		ClientID string `json:"client_id"`
	}
	if err := a.request(ctx, http.MethodGet, "/app", nil, &info); err != nil {
		return app{}, AppInfo{}, err
	}
	if info.ID <= 0 || InstallURL(info.Slug) == "" ||
		a.id != 0 && a.id != info.ID || a.clientID != "" && a.clientID != info.ClientID {
		return app{}, AppInfo{}, errors.New("GitHub App 身份不匹配")
	}
	a.id = info.ID
	return a, AppInfo{AppID: info.ID, AppSlug: info.Slug, Installations: []Installation{}}, nil
}

func (info AppInfo) installation(r installationResponse) (Installation, error) {
	if r.ID <= 0 || r.AppID != info.AppID || r.Slug != info.AppSlug || !ownerPattern.MatchString(r.Account.Login) {
		return Installation{}, errResponse
	}
	policy := ciOnly
	if r.Permissions.Contents == "read" || r.Permissions.Contents == "write" {
		policy = ciWithPreview
	}
	return Installation{ID: strconv.FormatInt(r.ID, 10), Owner: r.Account.Login, Suspended: r.SuspendedAt != nil, policy: policy,
		sufficient: r.Permissions.Actions == "write" && r.Permissions.Administration == "write"}, nil
}

// Inspect never persists the key or issues an installation access token.
func Inspect(ctx context.Context, identifier, pem string) (AppInfo, error) {
	a, info, err := identify(ctx, identifier, pem)
	if err != nil {
		return AppInfo{}, err
	}
	seen := map[string]bool{}
	for page := 1; page <= 100; page++ {
		var batch []installationResponse
		path := fmt.Sprintf("/app/installations?per_page=100&page=%d", page)
		if err := a.request(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return AppInfo{}, err
		}
		if batch == nil || len(batch) > 100 {
			return AppInfo{}, errResponse
		}
		for _, record := range batch {
			item, err := info.installation(record)
			if err != nil || seen[item.ID] {
				return AppInfo{}, errResponse
			}
			seen[item.ID] = true
			info.Installations = append(info.Installations, item)
		}
		if len(batch) < 100 {
			return info, nil
		}
	}
	return AppInfo{}, errResponse
}

// SelectInstallation always verifies the choice with GitHub. Never rely on
// a prior inspection or an owner name supplied by the local client.
func SelectInstallation(ctx context.Context, identifier, pem, selected string) (Credentials, string, error) {
	var info AppInfo
	var item Installation
	if selected == "" {
		found, err := Inspect(ctx, identifier, pem)
		if err != nil {
			return Credentials{}, "", err
		}
		if len(found.Installations) == 0 {
			return Credentials{}, "", ErrNotInstalled
		}
		if len(found.Installations) != 1 {
			return Credentials{}, "", errChooseInstallation
		}
		info, item = found, found.Installations[0]
	} else {
		id, err := strconv.ParseInt(selected, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != selected {
			return Credentials{}, "", errChooseInstallation
		}
		a, found, err := identify(ctx, identifier, pem)
		if err != nil {
			return Credentials{}, "", err
		}
		var record installationResponse
		if err := a.request(ctx, http.MethodGet, "/app/installations/"+selected, nil, &record); err != nil {
			return Credentials{}, "", err
		}
		item, err = found.installation(record)
		if err != nil || item.ID != selected {
			return Credentials{}, "", errResponse
		}
		info = found
	}
	if item.Suspended {
		return Credentials{}, "", errors.New("此 GitHub App 安装已暂停，请先在 GitHub 恢复")
	}
	if !item.sufficient {
		return Credentials{}, "", errors.New("请为此安装授予 Actions 和 Administration 读写权限，并在 GitHub 确认授权")
	}
	id, _ := strconv.ParseInt(item.ID, 10, 64)
	return Credentials{AppID: info.AppID, InstallationID: id, Slug: info.AppSlug, PrivateKey: pem, TokenPolicy: item.policy}, item.Owner, nil
}
