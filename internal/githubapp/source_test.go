package githubapp

import (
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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Leave the real GitHub origin and redirect policy in place, but never send a
// network request, even when testing a malicious redirect.
type testTransport func(*http.Request) (*http.Response, error)

func (rt testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r) }

func mockAPI(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	original := appClient
	client := *original
	client.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.github.com" ||
			(r.URL.RawQuery != "" && r.URL.Path != "/installation/repositories" && r.URL.Path != "/app/installations") {
			t.Error("App JWT sent outside GitHub API")
			return nil, errors.New("untrusted endpoint")
		}
		w := httptest.NewRecorder()
		handler(w, r)
		return w.Result(), nil
	})
	appClient = &client
	t.Cleanup(func() { appClient = original })
}

func credentials(t *testing.T) (Credentials, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	value := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return Credentials{AppID: 73, PrivateKey: string(value)}, key
}

func verifyJWT(t *testing.T, r *http.Request, key *rsa.PublicKey) {
	t.Helper()
	verifyJWTIssuer(t, r, key, "73")
}

func verifyJWTIssuer(t *testing.T, r *http.Request, key *rsa.PublicKey, issuer string) {
	t.Helper()
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	if !bearer || len(parts) != 3 {
		t.Fatal("expected App JWT")
	}
	decode := base64.RawURLEncoding.DecodeString
	header, _ := decode(parts[0])
	claims, _ := decode(parts[1])
	sig, _ := decode(parts[2])
	var h struct{ Alg, Typ string }
	var c struct {
		Iss      json.RawMessage
		Iat, Exp int64
	}
	if json.Unmarshal(header, &h) != nil || h.Alg != "RS256" || h.Typ != "JWT" ||
		json.Unmarshal(claims, &c) != nil || string(c.Iss) != issuer {
		t.Fatal("unexpected JWT claims")
	}
	now := time.Now().Unix()
	if c.Iat > now-50 || c.Iat < now-90 || c.Exp < now+480 || c.Exp > now+600 {
		t.Fatal("invalid JWT validity period")
	}
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, hash[:], sig) != nil {
		t.Fatal("invalid JWT signature")
	}
}

func tokenJSON(n int32) string {
	return fmt.Sprintf(`{"token":"ghs_73.fake.%d","expires_at":%q,"repository_selection":"selected","repositories":[{"full_name":"Team/Project"}]}`,
		n, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
}

func TestDiscoverAndMint(t *testing.T) {
	creds, key := credentials(t)
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		verifyJWT(t, r, &key.PublicKey)
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/team/project/installation":
			io.WriteString(w, `{"id":42,"app_id":73,"app_slug":"sparemill-team","account":{"login":"Team"}}`)
		case "POST /app/installations/42/access_tokens":
			data, err := io.ReadAll(r.Body)
			if err != nil || string(data) != `{"repositories":["project"]}` || r.Header.Get("Content-Type") != "application/json" {
				t.Fatal("expected a token restricted to project")
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, tokenJSON(1))
		default:
			t.Fatal("unexpected GitHub API request")
		}
	})
	// Manifest conversion returns PKCS#1. An imported key can also use PKCS#8.
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{creds.PrivateKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))} {
		creds.PrivateKey = value
		got, err := Discover(context.Background(), creds, "team/project")
		if err != nil || got.AppID != 73 || got.Slug != "sparemill-team" || got.InstallationID != 42 || got.PrivateKey != value {
			t.Fatalf("discovery failed: %v", err)
		}
		src, err := NewSource(got, "team/project")
		if err != nil {
			t.Fatal(err)
		}
		token, err := src.Token(context.Background())
		if err != nil || token != "ghs_73.fake.1" {
			t.Fatalf("issuance failed: %v", err)
		}
	}
}

func TestRejectInvalidCredentialsAndInstallation(t *testing.T) {
	creds, _ := credentials(t)
	creds.InstallationID = 42
	for _, repo := range []string{"", "team", "team/..", "team/repo?query", "team/project/other", "a/%2e"} {
		if _, err := NewSource(creds, repo); err == nil {
			t.Errorf("accepted invalid repository %q", repo)
		}
	}
	bad := creds
	bad.PrivateKey = "private-sentinel"
	if _, err := NewSource(bad, "team/project"); !errors.Is(err, errPrivateKey) || strings.Contains(err.Error(), bad.PrivateKey) {
		t.Fatal("invalid key must be rejected without being exposed")
	}
	for _, res := range []string{
		`{"id":123,"app_id":73,"account":{"login":"team"}}`,
		`{"id":42,"app_id":17,"account":{"login":"team"}}`,
		`{"id":42,"app_id":73,"account":{"login":"other"}}`,
		`{"id":42,"app_id":73,"account":{"login":"team"},"suspended_at":"2026-03-23T00:00:00Z"}`,
	} {
		mockAPI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, res) })
		got, err := Discover(context.Background(), creds, "team/project")
		if !errors.Is(err, ErrAccessDenied) || got != (Credentials{}) {
			t.Fatalf("installation mismatch was not rejected: %v", err)
		}
	}
}

func TestRejectWrongScopeAndMalformedToken(t *testing.T) {
	creds, _ := credentials(t)
	creds.InstallationID = 42
	for _, body := range []string{
		strings.Replace(tokenJSON(1), "Team/Project", "other/project", 1),
		strings.Replace(tokenJSON(1), "selected", "all", 1),
		strings.Replace(tokenJSON(1), `"}]`, `"},{"full_name":"team/other"}]`, 1),
		`{"token":"ghs_private","expires_at":"2024-01-01T00:00:00Z"}`,
		`{"token":"ghs_private","expires_at":"ghs_private"}`,
		`{"token":"ghs_private\n","expires_at":"3030-01-01T00:00:00Z"}`,
		`{"token":"ghs_private\\n","expires_at":"3030-01-01T00:00:00Z"}`,
	} {
		mockAPI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
		src, err := NewSource(creds, "team/project")
		if err != nil {
			t.Fatal(err)
		}
		if token, err := src.Token(context.Background()); token != "" || !errors.Is(err, errResponse) || strings.Contains(err.Error(), "ghs_") {
			t.Fatal("invalid token reply was accepted or exposed")
		}
	}
}

func TestNoRedirectsAndSanitizedAuthErrors(t *testing.T) {
	creds, _ := credentials(t)
	for _, tc := range []struct {
		code    int
		limited bool
		want    error
	}{
		{302, false, nil}, {401, false, ErrAccessDenied}, {403, false, ErrAccessDenied},
		{404, false, ErrNotInstalled}, {422, false, ErrAccessDenied}, {403, true, ErrUnavailable},
		{429, false, ErrUnavailable}, {502, false, ErrUnavailable},
	} {
		mockAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "https://redirect.invalid/private-sentinel")
			if tc.limited {
				w.Header().Set("X-RateLimit-Remaining", "0")
			}
			w.WriteHeader(tc.code)
			io.WriteString(w, "private-sentinel")
		})
		_, err := Discover(context.Background(), creds, "team/project")
		if err == nil || strings.Contains(err.Error(), "private-sentinel") || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("unexpected error classification for status %d", tc.code)
		}
	}
}

func TestConcurrentRefreshAndInvalidation(t *testing.T) {
	creds, _ := credentials(t)
	creds.InstallationID = 42
	src, err := NewSource(creds, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int32
	first, release := make(chan struct{}), make(chan struct{})
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		if n == 1 {
			close(first)
			<-release
		}
		io.WriteString(w, tokenJSON(n))
	})
	check := func(n int32) {
		token, err := src.Token(context.Background())
		if err != nil || token != fmt.Sprintf("ghs_73.fake.%d", n) {
			t.Errorf("unexpected refresh %d: %v", n, err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); check(1) }()
	}
	<-first
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := src.Token(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Error("waiter ignored its own deadline")
	}
	close(release)
	wg.Wait()
	check(1)
	src.current.ExpiresAt = time.Now().Add(2 * time.Minute)
	check(2)
	src.Invalidate("ghs_73.fake.1")
	check(2)
	src.Invalidate("ghs_73.fake.2")
	check(3)
	if count.Load() != 3 {
		t.Fatal("unexpected number of token requests")
	}
}
