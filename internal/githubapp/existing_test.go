package githubapp

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const existingIdentity = `{"id":73,"client_id":"Iv1.fixture","slug":"mill-fixture","client_secret":"never-echo"}`
const activeInstallation = `{"id":42,"app_id":73,"app_slug":"mill-fixture","account":{"login":"team"},"permissions":{"actions":"write","administration":"write"}}`

func TestInspectPaginatedClientIDAndSelectByAppID(t *testing.T) {
	ctx := context.Background()
	creds, key := credentials(t)
	issuer := `"Iv1.fixture"`
	calls := 0
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		verifyJWTIssuer(t, r, &key.PublicKey, issuer)
		body, _ := io.ReadAll(r.Body)
		if r.Method != "GET" || len(body) > 0 || strings.Contains(r.URL.String(), "PRIVATE") {
			t.Fatal("unexpected credentials or request")
		}
		switch r.URL.RequestURI() {
		case "/app":
			io.WriteString(w, existingIdentity)
		case "/app/installations?per_page=100&page=1":
			var rows []string
			for id := 100; id < 200; id++ {
				rows = append(rows, fmt.Sprintf(`{"id":%d,"app_id":73,"app_slug":"mill-fixture","account":{"login":"org-%d"},"suspended_at":"2026-01-02T03:04:05Z"}`, id, id))
			}
			w.Header().Set("Link", `<https://untrusted.invalid/>; rel="next"`)
			fmt.Fprintf(w, "[%s]", strings.Join(rows, ","))
		case "/app/installations?per_page=100&page=2":
			fmt.Fprintf(w, "[%s]", activeInstallation)
		case "/app/installations/42":
			io.WriteString(w, activeInstallation)
		default:
			t.Fatal("unexpected API request")
		}
	})
	info, err := Inspect(ctx, " Iv1.fixture ", creds.PrivateKey)
	if err != nil || calls != 3 || len(info.Installations) != 101 || !info.Installations[0].Suspended || info.Installations[100].Owner != "team" || info.AppID != 73 {
		t.Fatalf("incomplete inspection: %v", err)
	}
	encoded, _ := json.Marshal(info)
	if strings.Contains(string(encoded), "never-echo") || strings.Contains(string(encoded), "PRIVATE") || strings.Contains(string(encoded), "permission") {
		t.Fatal("unnecessary credential or permissions in picker")
	}
	issuer = "73"
	if _, _, err := SelectInstallation(ctx, "73", creds.PrivateKey, ""); !errors.Is(err, errChooseInstallation) {
		t.Fatal("automatically chose among multiple installations")
	}
	chosen, owner, err := SelectInstallation(ctx, "73", creds.PrivateKey, "42")
	if err != nil || chosen.AppID != 73 || chosen.Slug != "mill-fixture" || chosen.InstallationID != 42 || owner != "team" || chosen.PrivateKey != creds.PrivateKey {
		t.Fatalf("bad installation selection: %v", err)
	}
}

func TestManualAuthenticationFailsClosed(t *testing.T) {
	creds, key := credentials(t)
	ctx := context.Background()
	record := activeInstallation
	calls := 0
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch r.URL.Path {
		case "/app":
			io.WriteString(w, existingIdentity)
		case "/app/installations":
			fmt.Fprintf(w, "[%s]", record)
		case "/app/installations/42":
			io.WriteString(w, record)
		default:
			t.Fatal("unexpected endpoint")
		}
	})
	for _, value := range []string{"", "secret", "x\n" + creds.PrivateKey, creds.PrivateKey + creds.PrivateKey, strings.Repeat(" ", 32<<10) + creds.PrivateKey} {
		if _, err := Inspect(ctx, "73", value); !errors.Is(err, errPrivateKey) {
			t.Fatal("invalid key accepted")
		}
	}
	for _, identifier := range []string{"", "0", "-73", "foo/abc", "99999999999999999999999"} {
		if _, err := Inspect(ctx, identifier, creds.PrivateKey); err == nil {
			t.Fatal("invalid identifier accepted")
		}
	}
	for _, id := range []string{"/1", "../bad", "-42", "42?bad", "0", "00042"} {
		if _, _, err := SelectInstallation(ctx, "73", creds.PrivateKey, id); err == nil {
			t.Fatal("invalid id accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid input reached GitHub")
	}
	for _, identifier := range []string{"99", "Iv1_other"} {
		if _, err := Inspect(ctx, identifier, creds.PrivateKey); err == nil {
			t.Fatal("mismatched app accepted")
		}
	}
	if _, _, err := SelectInstallation(ctx, "73", creds.PrivateKey, ""); err != nil {
		t.Fatal("single trusted installation not selected", err)
	}
	for _, bad := range []string{
		`null`, `{}`, `"never-echo"`,
		strings.Replace(record, `"id":42`, `"id":43`, 1),
		strings.Replace(record, `"app_id":73`, `"app_id":74`, 1),
		strings.Replace(record, `"team"`, `"team/another"`, 1),
		strings.Replace(record, `"permissions"`, `"suspended_at":"2026-01-02T03:04:05Z","permissions"`, 1),
		strings.Replace(record, `"actions":"write"`, `"actions":"read"`, 1),
		strings.Replace(record, `"administration":"write"`, `"administration":"read"`, 1),
	} {
		record = bad
		if got, owner, err := SelectInstallation(ctx, "73", creds.PrivateKey, "42"); err == nil || owner != "" || got != (Credentials{}) || strings.Contains(err.Error(), "never-echo") {
			t.Fatal("accepted or exposed bad installation")
		}
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if !SameKey(creds.PrivateKey, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))) {
		t.Fatal("failed to identify duplicate key in a different encoding")
	}
}

func TestImportedTokenRequestsMinimumPermissions(t *testing.T) {
	creds, _ := credentials(t)
	ctx := context.Background()
	excessive := false
	mockAPI(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			io.WriteString(w, existingIdentity)
		case "/app/installations/42":
			io.WriteString(w, strings.Replace(activeInstallation, `"actions":"write"`, `"actions":"write","contents":"write","issues":"write"`, 1))
		case "/app/installations/42/access_tokens":
			var body struct {
				Repositories []string
				Permissions  map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Repositories) != 1 || body.Repositories[0] != "project" ||
				len(body.Permissions) != 4 || body.Permissions["actions"] != "write" || body.Permissions["administration"] != "write" ||
				body.Permissions["contents"] != "read" || body.Permissions["metadata"] != "read" {
				t.Fatal("did not restrict the job credential")
			}
			if excessive {
				body.Permissions["issues"] = "write"
			}
			perms, _ := json.Marshal(body.Permissions)
			io.WriteString(w, strings.Replace(tokenJSON(1), "{", fmt.Sprintf(`{"permissions":%s,`, perms), 1))
		default:
			t.Fatal("unexpected endpoint")
		}
	})
	chosen, _, err := SelectInstallation(ctx, "73", creds.PrivateKey, "42")
	if err != nil {
		t.Fatal(err)
	}
	source, err := NewSource(chosen, "team/project")
	if err != nil {
		t.Fatal(err)
	}
	token, err := source.Token(ctx)
	if token == "" || err != nil {
		t.Fatal("expected a scoped token", err)
	}
	source.Invalidate(token)
	excessive = true
	if token, err := source.Token(ctx); err == nil || token != "" {
		t.Fatal("accepted excess privileges")
	}
	chosen.TokenPolicy = "unknown"
	if _, err := NewSource(chosen, "team/project"); err == nil {
		t.Fatal("unexpected policy accepted")
	}
}
