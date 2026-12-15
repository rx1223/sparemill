// Package githubapp authenticates a Coordinator as an installation of a GitHub App.
package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Credentials belong to the Coordinator alone. Never send them to a Runner.
type Credentials struct {
	AppID          int64
	InstallationID int64
	PrivateKey     string `json:"-"`
	Slug           string
	TokenPolicy    TokenPolicy
}

var (
	// App authorization errors are separate from repository API errors. A 404
	// here does not mean that an individual job or runner has disappeared.
	ErrAccessDenied = errors.New("GitHub App authorization denied")
	ErrNotInstalled = fmt.Errorf("%w. Install the App for this repository and finish any required organization approval", ErrAccessDenied)
	ErrUnavailable  = errors.New("GitHub App authentication is temporarily unavailable")
	errPrivateKey   = errors.New("select a valid RSA private key for this GitHub App")
	errResponse     = errors.New("GitHub returned an invalid App authorization response")
	repoPattern     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_.-]+$`)
	bearerPattern   = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`) // RFC 6750, including GitHub's JWT-based tokens
	appClient       = &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
)

func parseKey(value string) (*rsa.PrivateKey, error) {
	if len(value) > 32<<10 {
		return nil, errPrivateKey
	}
	value = strings.TrimSpace(value)
	if !strings.HasPrefix(value, "-----BEGIN ") || strings.Count(value, "-----BEGIN ") != 1 {
		return nil, errPrivateKey
	}
	block, rest := pem.Decode([]byte(value))
	if block == nil || len(bytes.TrimSpace(rest)) != 0 || len(block.Headers) != 0 {
		return nil, errPrivateKey
	}
	var key *rsa.PrivateKey
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, _ = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		raw, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
		key, _ = raw.(*rsa.PrivateKey)
	}
	if key == nil || key.N.BitLen() < 2048 || key.Validate() != nil {
		return nil, errPrivateKey
	}
	return key, nil
}

// SameKey compares RSA public keys even across PKCS #1 and PKCS #8 files.
func SameKey(left, right string) bool {
	a, errA := parseKey(left)
	b, errB := parseKey(right)
	return errA == nil && errB == nil && a.PublicKey.Equal(&b.PublicKey)
}

type app struct {
	id       int64
	clientID string
	key      *rsa.PrivateKey
}

func loadApp(creds Credentials, repository string) (app, error) {
	_, name, _ := strings.Cut(repository, "/")
	if !repoPattern.MatchString(repository) || name == "." || name == ".." {
		return app{}, errors.New("a valid owner/repository is required")
	}
	return signingApp(creds)
}

func signingApp(creds Credentials) (app, error) {
	if creds.AppID < 1 || creds.InstallationID < 0 {
		return app{}, errors.New("check the GitHub App ID and installation ID")
	}
	key, err := parseKey(creds.PrivateKey)
	if err != nil {
		return app{}, err
	}
	return app{id: creds.AppID, key: key}, nil
}

func (a app) jwt(now time.Time) (string, error) {
	// Backdate iat for clock skew while keeping the lifetime within ten minutes.
	issuer := strconv.FormatInt(a.id, 10)
	if a.clientID != "" {
		issuer = strconv.Quote(a.clientID)
	}
	claims := fmt.Sprintf(`{"iat":%d,"exp":%d,"iss":%s}`, now.Unix()-60, now.Unix()+540, issuer)
	encode := base64.RawURLEncoding.EncodeToString
	unsigned := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode([]byte(claims))
	hash := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, hash[:])
	if err != nil {
		return "", errPrivateKey
	}
	return unsigned + "." + encode(sig), nil
}

// App JWTs go exclusively to these GitHub API endpoints. Do not surface
// transport errors, response bodies, or decoder errors that can carry secrets.
func (a app) request(ctx context.Context, method, path string, payload []byte, out any) error {
	jwt, err := a.jwt(time.Now())
	if err != nil {
		return err
	}
	return authenticatedRequest(ctx, method, path, jwt, payload, out, 512<<10)
}

func authenticatedRequest(ctx context.Context, method, path, token string, payload []byte, out any, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, method, "https://api.github.com"+path, bytes.NewReader(payload))
	if err != nil {
		return errors.New("invalid GitHub App request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := appClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusCreated:
		body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil || int64(len(body)) > limit || json.Unmarshal(body, out) != nil {
			return errResponse
		}
		return nil
	case http.StatusNotFound:
		return ErrNotInstalled
	case http.StatusUnauthorized:
		return fmt.Errorf("%w. Check the App ID, private key and system clock", ErrAccessDenied)
	case http.StatusForbidden:
		if resp.Header.Get("Retry-After") != "" || resp.Header.Get("X-RateLimit-Remaining") == "0" {
			return ErrUnavailable
		}
		return ErrAccessDenied
	case http.StatusUnprocessableEntity:
		return fmt.Errorf("%w. Verify that this repository is selected for the installation", ErrAccessDenied)
	default:
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
			return ErrUnavailable
		}
		return fmt.Errorf("GitHub App authorization failed (HTTP %d)", resp.StatusCode)
	}
}

// Discover verifies the installation with GitHub, independently of any
// installation ID returned by the browser during setup.
func Discover(ctx context.Context, creds Credentials, repository string) (Credentials, error) {
	a, err := loadApp(creds, repository)
	if err != nil {
		return Credentials{}, err
	}
	var result struct {
		ID          int64
		AppID       int64  `json:"app_id"`
		Slug        string `json:"app_slug"`
		Account     struct{ Login string }
		SuspendedAt *time.Time `json:"suspended_at"`
	}
	if err := a.request(ctx, http.MethodGet, "/repos/"+repository+"/installation", nil, &result); err != nil {
		return Credentials{}, err
	}
	owner, _, _ := strings.Cut(repository, "/")
	if result.ID < 1 || result.AppID != creds.AppID || !strings.EqualFold(result.Account.Login, owner) ||
		(creds.InstallationID != 0 && result.ID != creds.InstallationID) {
		return Credentials{}, fmt.Errorf("%w. The installation does not match this repository", ErrAccessDenied)
	}
	if result.SuspendedAt != nil {
		return Credentials{}, fmt.Errorf("%w. The installation is suspended", ErrAccessDenied)
	}
	creds.InstallationID, creds.Slug = result.ID, result.Slug
	return creds, nil
}

type installationToken struct {
	Token     string
	ExpiresAt time.Time `json:"expires_at"`
}

type refresh struct {
	done chan struct{}
	err  error
}

// Source caches short-lived installation credentials in memory for one repository.
type Source struct {
	app            app
	installationID int64
	repository     string
	permissions    map[string]string

	mu      sync.Mutex
	current installationToken
	pending *refresh
}

func NewSource(creds Credentials, repository string) (*Source, error) {
	a, err := loadApp(creds, repository)
	if err != nil {
		return nil, err
	}
	if creds.InstallationID == 0 {
		return nil, ErrNotInstalled
	}
	permissions, err := creds.TokenPolicy.permissions()
	if err != nil {
		return nil, err
	}
	return &Source{app: a, installationID: creds.InstallationID, repository: repository, permissions: permissions}, nil
}

func (s *Source) issue(ctx context.Context) (installationToken, error) {
	// Omitting repositories would grant access to every repository in the installation.
	_, name, _ := strings.Cut(s.repository, "/")
	body, err := json.Marshal(struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions,omitempty"`
	}{[]string{name}, s.permissions})
	if err != nil {
		return installationToken{}, err
	}
	var result struct {
		installationToken
		Permissions  map[string]string
		Selection    string `json:"repository_selection"`
		Repositories []struct {
			FullName string `json:"full_name"`
		}
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", s.installationID)
	if err := s.app.request(ctx, http.MethodPost, path, body, &result); err != nil {
		return installationToken{}, err
	}
	if !bearerPattern.MatchString(result.Token) || !result.ExpiresAt.After(time.Now()) ||
		(s.permissions != nil && !maps.Equal(s.permissions, result.Permissions)) ||
		(result.Selection != "" && result.Selection != "selected") ||
		(result.Repositories != nil && (len(result.Repositories) != 1 || !strings.EqualFold(result.Repositories[0].FullName, s.repository))) {
		return installationToken{}, errResponse
	}
	return result.installationToken, nil
}

// Token coalesces concurrent refreshes without holding a lock across a
// network request or tying waiters to the first caller's deadline.
func (s *Source) Token(ctx context.Context) (string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		s.mu.Lock()
		if s.current.ExpiresAt.After(time.Now().Add(5 * time.Minute)) {
			token := s.current.Token
			s.mu.Unlock()
			return token, nil
		}
		if f := s.pending; f != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-f.done:
				if f.err != nil && !errors.Is(f.err, context.Canceled) && !errors.Is(f.err, context.DeadlineExceeded) {
					return "", f.err
				}
				continue
			}
		}
		f := &refresh{done: make(chan struct{})}
		s.pending = f
		s.mu.Unlock()

		result, err := s.issue(ctx)
		s.mu.Lock()
		s.current, s.pending, f.err = result, nil, err
		close(f.done)
		s.mu.Unlock()
		return result.Token, err
	}
}

// Invalidate discards a rejected token unless another request already rotated it.
func (s *Source) Invalidate(rejectedToken string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Token == rejectedToken {
		s.current = installationToken{}
	}
}

// VariableSource shares only the signing identity. The repository variable
// writer has a separate token cache and never needs access to job contents.
func (s *Source) VariableSource() *Source {
	return &Source{app: s.app, installationID: s.installationID, repository: s.repository,
		permissions: map[string]string{"metadata": "read", "actions_variables": "write"}}
}

// StatusSource uses a separate, repository-scoped installation token. Only
// commit status publishing needs this optional permission.
func (s *Source) StatusSource() *Source {
	return &Source{app: s.app, installationID: s.installationID, repository: s.repository,
		permissions: map[string]string{"metadata": "read", "statuses": "write"}}
}

// BranchSource checks a ref without inheriting any administration grants.
// Existing connections may have been added before Contents read was granted.
func (s *Source) BranchSource() *Source {
	return &Source{app: s.app, installationID: s.installationID, repository: s.repository,
		permissions: map[string]string{"metadata": "read", "contents": "read"}}
}
