package githubapp

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// PrivateRepositories lists repositories the administrator may choose from.
// A repository-scoped job token cannot enumerate its siblings, so use a
// separate metadata-only token strictly for the installation picker. Never
// cache it in Source, expose it to the UI, or follow pagination URLs.
func PrivateRepositories(ctx context.Context, creds Credentials, repository string) ([]string, error) {
	a, err := loadApp(creds, repository)
	if err != nil {
		return nil, err
	}
	owner, _, _ := strings.Cut(repository, "/")
	return a.privateRepositories(ctx, creds, owner)
}

// PrivateRepositoriesForOwner is used before the first repository has been
// chosen. The owner must come from the verified installation.
func PrivateRepositoriesForOwner(ctx context.Context, creds Credentials, owner string) ([]string, error) {
	if !ownerPattern.MatchString(owner) {
		return nil, errResponse
	}
	a, err := signingApp(creds)
	if err != nil {
		return nil, err
	}
	return a.privateRepositories(ctx, creds, owner)
}

func (a app) privateRepositories(ctx context.Context, creds Credentials, owner string) ([]string, error) {
	if creds.InstallationID == 0 {
		return nil, ErrNotInstalled
	}

	var listing struct {
		installationToken
		Permissions map[string]string
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", creds.InstallationID)
	body := []byte(`{"permissions":{"metadata":"read"}}`)
	if err := a.request(ctx, http.MethodPost, path, body, &listing); err != nil {
		return nil, err
	}
	if !bearerPattern.MatchString(listing.Token) || !listing.ExpiresAt.After(time.Now()) ||
		len(listing.Permissions) != 1 || listing.Permissions["metadata"] != "read" {
		return nil, errResponse
	}

	repos := make([]string, 0)
	seen := make(map[string]bool)
	const perPage = 100
	for page := 1; ; page++ {
		var data struct {
			Total        *int `json:"total_count"`
			Repositories []struct {
				FullName                    string `json:"full_name"`
				Private, Archived, Disabled bool
				Visibility                  string
			}
		}
		path := fmt.Sprintf("/installation/repositories?per_page=%d&page=%d", perPage, page)
		if err := authenticatedRequest(ctx, http.MethodGet, path, listing.Token, nil, &data, 8<<20); err != nil {
			return nil, err
		}
		if data.Total == nil || *data.Total < 0 || data.Repositories == nil || len(data.Repositories) > perPage {
			return nil, errResponse
		}
		for _, r := range data.Repositories {
			org, name, _ := strings.Cut(r.FullName, "/")
			if !r.Private || r.Visibility != "private" || r.Archived || r.Disabled ||
				!repoPattern.MatchString(r.FullName) || name == "." || name == ".." || !strings.EqualFold(org, owner) {
				continue
			}
			if key := strings.ToLower(r.FullName); !seen[key] {
				seen[key] = true
				repos = append(repos, r.FullName)
			}
		}
		if (page-1)*perPage+len(data.Repositories) >= *data.Total {
			break
		}
		if len(data.Repositories) < perPage {
			// Don't represent an incomplete listing as the full selection.
			return nil, errResponse
		}
	}
	sort.Slice(repos, func(i, j int) bool { return strings.ToLower(repos[i]) < strings.ToLower(repos[j]) })
	return repos, nil
}
