package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const manifestCallback = "http://127.0.0.1:8786/github-app/return"

var (
	validCode     = regexp.MustCompile(`^[a-zA-Z0-9_-]{10,256}$`)
	validSlug     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,99}$`)
	errConversion = errors.New("GitHub App 创建未完成，请返回管理端重试")
)

// ValidOwner accepts a GitHub account login, never a URL or repository path.
func ValidOwner(login string) bool {
	return len(login) <= 39 && ownerPattern.MatchString(login) && !strings.HasSuffix(login, "-") && !strings.Contains(login, "--")
}

func InstallURL(slug string) string {
	if !validSlug.MatchString(slug) {
		return ""
	}
	return "https://github.com/apps/" + slug + "/installations/new"
}

func validManifestRepository(repo string) bool {
	return repoPattern.MatchString(repo) && !strings.HasSuffix(repo, "/.") && !strings.HasSuffix(repo, "/..")
}

// The manifest contains no credentials. The owner's public profile determines
// where GitHub should register the private App, even for a private repository.
func Registration(ctx context.Context, repo, state, redirect, suffix string, preview bool) (string, string, error) {
	if !validManifestRepository(repo) || redirect != manifestCallback {
		return "", "", errors.New("invalid repository")
	}
	owner, _, _ := strings.Cut(repo, "/")
	var account struct{ Login, Type string }
	if err := manifestRequest(ctx, "GET", "/users/"+owner, &account); err != nil || !strings.EqualFold(account.Login, owner) ||
		account.Type != "User" && account.Type != "Organization" {
		return "", "", errors.New("无法确认仓库所有者，请检查地址和 GitHub 连接")
	}
	return registration(owner, account.Type == "Organization", state, redirect, suffix, RegistrationOptions{WorkflowRead: preview})
}

// RegistrationOptions controls optional permissions in a new private App.
// It never changes the permissions of an existing installation.
type RegistrationOptions struct {
	WorkflowRead   bool
	VariablesWrite bool
	SmartFallback  bool
}

// RegistrationForOwner uses GitHub's signed-in account when organization is
// empty. GitHub verifies the owner during conversion, before installation.
func RegistrationForOwner(ctx context.Context, organization, state, redirect, suffix string, options RegistrationOptions) (string, string, error) {
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	if organization != "" && !ValidOwner(organization) {
		return "", "", errors.New("请填写有效的 GitHub 组织名（无需仓库地址）")
	}
	if redirect != manifestCallback || state == "" {
		return "", "", errConversion
	}
	return registration(organization, organization != "", state, redirect, suffix, options)
}

func registration(owner string, organization bool, state, redirect, suffix string, options RegistrationOptions) (string, string, error) {
	endpoint := "https://github.com/settings/apps/new"
	if organization {
		endpoint = "https://github.com/organizations/" + owner + "/settings/apps/new"
	}
	permissions := map[string]string{"administration": "write", "actions": "write"}
	if options.VariablesWrite {
		permissions["actions_variables"] = "write"
	}
	if options.SmartFallback {
		permissions["statuses"] = "write"
	}
	if options.WorkflowRead || options.SmartFallback {
		permissions["contents"] = "read"
	}
	name := owner
	if name == "" {
		name = "Personal"
	}
	if len(name) > 13 {
		name = strings.TrimRight(name[:13], "-")
	}
	data, err := json.Marshal(map[string]any{
		"name":                     "SpareMill-" + name + "-" + suffix,
		"description":              "Run GitHub Actions jobs in temporary VMs on devices paired with this SpareMill Coordinator.",
		"url":                      "https://github.com/rx1223/sparemill",
		"redirect_url":             redirect,
		"public":                   false,
		"request_oauth_on_install": false,
		"default_permissions":      permissions,
		"default_events":           []string{},
	})
	return endpoint + "?state=" + url.QueryEscape(state), string(data), err
}

// Convert a one-use browser code locally. Ignore GitHub's client secret and
// webhook secret. Neither is necessary for installation authentication.
func Convert(ctx context.Context, repo, code string) (Credentials, error) {
	if !validManifestRepository(repo) {
		return Credentials{}, errConversion
	}
	owner, _, _ := strings.Cut(repo, "/")
	creds, _, err := convert(ctx, owner, "", code)
	return creds, err
}

// ConvertForOwner binds the new private App to the account returned by GitHub.
// Personal registration learns the login here. Organization registration
// requires the exact organization chosen before opening the browser.
func ConvertForOwner(ctx context.Context, organization, code string) (Credentials, string, error) {
	kind := "User"
	if organization != "" {
		if !ValidOwner(organization) {
			return Credentials{}, "", errConversion
		}
		kind = "Organization"
	}
	return convert(ctx, organization, kind, code)
}

func convert(ctx context.Context, owner, kind, code string) (Credentials, string, error) {
	var response struct {
		ID        int64
		Slug, PEM string
		Owner     struct{ Login, Type string }
		Public    bool
	}
	if !validCode.MatchString(code) || manifestRequest(ctx, "POST", "/app-manifests/"+code+"/conversions", &response) != nil ||
		response.Public || InstallURL(response.Slug) == "" ||
		owner != "" && !strings.EqualFold(response.Owner.Login, owner) ||
		kind != "" && (response.Owner.Type != kind || !ValidOwner(response.Owner.Login)) {
		return Credentials{}, "", errConversion
	}
	creds := Credentials{AppID: response.ID, Slug: response.Slug, PrivateKey: response.PEM}
	if _, err := signingApp(creds); err != nil {
		return Credentials{}, "", errConversion
	}
	return creds, response.Owner.Login, nil
}

// DiscoverForOwner checks for the sole installation of a newly registered
// private App. Never use a browser-provided installation ID or list repositories
// until the installation has been checked against the manifest response.
func DiscoverForOwner(ctx context.Context, creds Credentials, owner string) (Credentials, []string, error) {
	if !ValidOwner(owner) || creds.AppID <= 0 || InstallURL(creds.Slug) == "" {
		return Credentials{}, nil, errResponse
	}
	found, account, err := SelectInstallation(ctx, strconv.FormatInt(creds.AppID, 10), creds.PrivateKey, "")
	if err != nil {
		return Credentials{}, nil, err
	}
	if !strings.EqualFold(account, owner) || found.Slug != creds.Slug ||
		creds.InstallationID != 0 && found.InstallationID != creds.InstallationID {
		return Credentials{}, nil, errors.New("GitHub App 身份不匹配")
	}
	names, err := PrivateRepositoriesForOwner(ctx, found, account)
	if err != nil {
		return Credentials{}, nil, err
	}
	return found, names, nil
}

func manifestRequest(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, nil)
	if err != nil {
		return errResponse
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := appClient.Do(req)
	if err != nil {
		return errResponse
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 201 {
		return errResponse
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (128<<10)+1))
	if err != nil || len(data) > 128<<10 || json.Unmarshal(data, out) != nil {
		return errResponse
	}
	return nil
}
