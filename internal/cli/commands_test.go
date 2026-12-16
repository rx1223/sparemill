package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRoleCommandsUseLocalSocket(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		role, path string
		args       []string
		payload    object
	}{
		{"coordinator", "/cli/connection", []string{"connection", "pause", "--id", "acme/ci", "--json"}, object{"id": "acme/ci", "action": "pause"}},
		{"coordinator", "/cli/connection", []string{"connection", "resume", "--id", "acme/ci", "--json"}, object{"id": "acme/ci", "action": "resume"}},
		{"runner", "/cli/connection", []string{"connection", "switch", "--id", "legacy", "--json"}, object{"id": "legacy", "action": "switch"}},
		{"runner", "/cli/connection", []string{"connection", "disconnect", "--id", "legacy", "--json"}, object{"id": "legacy", "action": "disconnect"}},
		{"coordinator", "/cli/app-repositories", []string{"connection", "available", "--id", "acme/ci", "--json"}, object{"id": "acme/ci"}},
		{"coordinator", "/cli/connection-add", []string{"connection", "add", "--repo", "acme/web", "--from", "acme/ci", "--repo", "acme/api", "--json"}, object{"id": "acme/ci", "auth_mode": "app", "repositories": "acme/web\nacme/api"}},
		{"coordinator", "/cli/connection-add", []string{"connection", "add", "--repo", "acme/web", "--token-stdin", "--json"}, object{"auth_mode": "pat", "repository": "acme/web", "token": "private-input"}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--personal", "--json"}, object{"account_type": "personal", "workflow_read": false}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--personal", "--smart-fallback-permissions", "--json"}, object{"account_type": "personal", "workflow_read": false, "smart_fallback_permissions": true}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--personal", "--variables-write", "--json"}, object{"account_type": "personal", "workflow_read": false, "variables_write": true}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--org", "acme", "--variables-write", "--workflow-read", "--json"}, object{"account_type": "organization", "organization": "acme", "workflow_read": true, "variables_write": true}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--org", "acme", "--workflow-read", "--json"}, object{"account_type": "organization", "organization": "acme", "workflow_read": true}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--repo", "acme/web", "--workflow-read", "--json"}, object{"repository": "acme/web", "workflow_read": true}},
		{"coordinator", "/cli/github-connect", []string{"github", "connect", "--repo", "acme/web", "--json"}, object{"repository": "acme/web", "workflow_read": false}},
		{"coordinator", "/cli/github-cancel", []string{"github", "cancel", "--json"}, object{}},
		{"coordinator", "/cli/github-inspect", []string{"github", "inspect", "--identifier", "Iv1ABC", "--pem-stdin", "--json"}, object{"identifier": "Iv1ABC", "pem": "private-input\n"}},
		{"coordinator", "/cli/github-inspect", []string{"github", "inspect", "--identifier", "Iv1.ab1112223334445c", "--pem-stdin", "--json"}, object{"identifier": "Iv1.ab1112223334445c", "pem": "private-input\n"}},
		{"coordinator", "/cli/github-import", []string{"github", "import", "--identifier", "42", "--pem-stdin", "--json"}, object{"identifier": "42", "pem": "private-input\n"}},
		{"coordinator", "/cli/github-import", []string{"github", "import", "--identifier", "Iv1ABC", "--installation-id", "75", "--pem-stdin", "--json"}, object{"identifier": "Iv1ABC", "installation_id": "75", "pem": "private-input\n"}},
		{"coordinator", "/cli/github-replace-key", []string{"github", "replace-key", "--id", "app-42-75", "--pem-stdin", "--json"}, object{"id": "app-42-75", "pem": "private-input\n"}},
		{"coordinator", "/cli/github-secure-key", []string{"github", "secure-key", "--id", "app-42-75", "--json"}, object{"id": "app-42-75"}},
		{"coordinator", "/cli/github-connection", []string{"github", "verify", "--id", "app-1", "--json"}, object{"id": "app-1", "action": "verify"}},
		{"coordinator", "/cli/github-connection", []string{"github", "pause", "--id", "app-1", "--json"}, object{"id": "app-1", "action": "pause"}},
		{"coordinator", "/cli/github-connection", []string{"github", "resume", "--id", "app-1", "--json"}, object{"id": "app-1", "action": "resume"}},
		{"coordinator", "/cli/github-connection", []string{"github", "disconnect", "--id", "app-1", "--json"}, object{"id": "app-1", "action": "disconnect"}},
		{"coordinator", "/cli/github-connection", []string{"github", "reauthorize", "--id", "app-1", "--json"}, object{"id": "app-1", "action": "reauthorize"}},
		{"coordinator", "/cli/app-repositories", []string{"connection", "available", "--id", "app-1", "--json"}, object{"id": "app-1"}},
		{"coordinator", "/cli/connection-add", []string{"connection", "add", "--from", "app-1", "--repo", "acme/web", "--repo", "acme/api", "--pool", "p-1", "--json"}, object{"id": "app-1", "auth_mode": "app", "repositories": "acme/web\nacme/api", "pool_id": "p-1"}},
		{"coordinator", "/cli/connection-add", []string{"connection", "add", "--repo", "acme/web", "--token-stdin", "--pool", "none", "--json"}, object{"auth_mode": "pat", "repository": "acme/web", "token": "private-input", "pool_id": "none"}},
		{"coordinator", "/cli/pool-save", []string{"pool", "create", "--name", "Team Macs", "--device", "device-1", "--device", "device-2", "--json"}, object{"name": "Team Macs", "devices": "device-1,device-2"}},
		{"coordinator", "/cli/pool-save", []string{"pool", "update", "--id", "p-1", "--name", "Team Macs", "--device", "device-2", "--json"}, object{"id": "p-1", "name": "Team Macs", "devices": "device-2"}},
		{"coordinator", "/cli/pool-save", []string{"pool", "update", "--id", "p-1", "--name", "Team Macs", "--empty", "--json"}, object{"id": "p-1", "name": "Team Macs", "devices": ""}},
		{"coordinator", "/cli/pool-assign", []string{"pool", "assign", "--repo", "acme/web", "--pool", "p-1", "--json"}, object{"id": "acme/web", "pool_id": "p-1"}},
		{"coordinator", "/cli/pool-assign", []string{"pool", "assign", "--repo", "acme/web", "--pool", "none", "--json"}, object{"id": "acme/web", "pool_id": "none"}},
		{"coordinator", "/cli/pool-delete", []string{"pool", "delete", "--id", "p-1", "--json"}, object{"id": "p-1"}},
		{"runner", "/cli/pair", []string{"pair", "--add", "--name", "Design Mac", "--url", "https://ci.example.ts.net", "--code-stdin", "--json"}, object{"name": "Design Mac", "url": "https://ci.example.ts.net", "code": "private-input", "add": true}},
		{"runner", "/cli/pair", []string{"pair", "--name", "Design Mac", "--url", "https://ci.example.ts.net", "--code-stdin", "--json"}, object{"name": "Design Mac", "url": "https://ci.example.ts.net", "code": "private-input"}},
		{"runner", "/cli/pause", []string{"pause", "--for", "1h", "--json"}, object{"for": "1h"}},
		{"runner", "/cli/pause", []string{"pause", "--until", "tomorrow", "--json"}, object{"until": "tomorrow"}},
		{"runner", "/cli/pause", []string{"pause", "--json"}, object{}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "4", "--memory", "1.5GiB", "--json"}, object{"cpu": float64(4), "memory_mib": float64(1536)}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "4", "--warm-pool", "3", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "max_runners": float64(4), "warm_pool": float64(3)}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--warm-pool", "0", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "warm_pool": float64(0)}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "1", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "max_runners": float64(1)}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "4", "--idle-only", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "max_runners": float64(4), "idle_only": true}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--smart-sharing", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "smart_sharing": true}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--smart-sharing=false", "--json"}, object{"cpu": float64(2), "memory_mib": float64(8192), "smart_sharing": false}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "4", "--memory", "1.5GiB", "--only-on-ac=false", "--json"}, object{"cpu": float64(4), "memory_mib": float64(1536), "only_on_ac": false}},
		{"runner", "/cli/reserve", []string{"reserve", "--cpu", "2", "--memory", "1024MiB", "--idle-only=true", "--schedule", "weekdays@18:00-08:00", "--json"}, object{"cpu": float64(2), "memory_mib": float64(1024), "idle_only": true, "schedule": "weekdays@18:00-08:00"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--auth", "app", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "auth_mode": "app"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--auth", "pat", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "auth_mode": "pat"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--token-stdin", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "token": "private-input"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--default-arch", "arm64", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "default_arch": "arm64"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--default-arch", "auto", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "default_arch": "auto"}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--auto-retry-runner-loss=true", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "auto_retry_runner_loss": true}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--auto-retry-runner-loss=false", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "auto_retry_runner_loss": false}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--trusted-branches=true", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "trusted_branches": true}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--trusted-branches=false", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "trusted_branches": false}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--smart-fallback", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "smart_fallback": true}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--smart-fallback=false", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "smart_fallback": false}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--hosted-fallback", "--docker=false", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "hosted_fallback": true, "docker": false}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--hosted-fallback=false", "--docker", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "hosted_fallback": false, "docker": true}},
		{"coordinator", "/cli/configure", []string{"configure", "--smart-scheduling=true", "--json"}, object{"smart_scheduling": true}},
		{"coordinator", "/cli/configure", []string{"configure", "--smart-scheduling=false", "--json"}, object{"smart_scheduling": false}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--smart-scheduling", "--scheduling-min-cpus", "1", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "smart_scheduling": true, "scheduling_min_cpus": float64(1)}},
		{"coordinator", "/cli/configure", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--smart-scheduling=false", "--scheduling-min-cpus", "0", "--json"}, object{"repository": "acme/ci", "cpus": float64(2), "memory_mib": float64(3072), "smart_scheduling": false, "scheduling_min_cpus": float64(0)}},
		{"coordinator", "/cli/cache", []string{"cache", "--json"}, nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body object
				if tc.payload == nil {
					if r.Method != http.MethodGet || r.URL.RequestURI() != tc.path || r.ContentLength != 0 {
						t.Error("expected a read-only request with no payload")
					}
				} else if r.Method != http.MethodPost || r.URL.Path != tc.path || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("wrong command request")
				}
				if len(body) != len(tc.payload) {
					t.Errorf("unexpected command request fields")
				}
				for key, val := range tc.payload {
					if body[key] != val {
						t.Errorf("wrong field %s", key)
					}
				}
				io.WriteString(w, `{"ok":true}`)
			})
			stop, err := Serve(tc.role, dir, handler, func() {})
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			path, err := socketPath(tc.role, dir)
			if err != nil {
				t.Fatal(err)
			}
			stat, err := os.Stat(path)
			if err != nil || stat.Mode().Perm() != 0600 {
				t.Fatal("unexpected socket permissions")
			}
			var out bytes.Buffer
			if err := Run(context.Background(), tc.role, dir, tc.args, false, strings.NewReader("private-input\n"), &out, nil); err != nil {
				t.Fatal(err)
			}
			if out.String() != "{\"ok\":true}\n" {
				t.Fatal("unexpected CLI output or secret in output")
			}
		})
	}
}

func TestSmokeTimeoutIncludesFirstRequest(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	stop, err := Serve("coordinator", dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}), func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var out bytes.Buffer
	before := time.Now()
	err = Run(context.Background(), "coordinator", dir, []string{"smoke", "run", "--wait", "--timeout", "250ms", "--json"}, false, strings.NewReader(""), &out, nil)
	if !errors.Is(err, ErrReported) || time.Since(before) > 2*time.Second || !strings.Contains(out.String(), "smoke status") {
		t.Fatalf("unbounded or unreported initial dispatch: %v %s", err, &out)
	}
	select {
	case <-started:
	default:
		t.Fatal("test did not reach initial request")
	}
}

func TestOfflineAndInvalidCommandsNeverStartService(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uncreated")
	for _, tc := range []struct {
		role    string
		args    []string
		wantErr bool
	}{
		{"runner", []string{"skills", "show"}, false}, {"coordinator", []string{"smoke", "template"}, false},
		{"runner", []string{"pair", "--help"}, false}, {"runner", []string{"smoke", "template"}, true},
		{"coordinator", []string{"connection", "add", "--from", "acme/ci", "--repo", "acme/web", "--token-stdin"}, true},
		{"coordinator", []string{"connection", "add", "--repo", "acme/web", "--repo", "acme/api", "--token-stdin"}, true},
		{"coordinator", []string{"connection", "add", "--repo", "acme/web\nacme/api", "--from", "acme/ci"}, true},
		{"coordinator", []string{"connection", "add", "--repo", "acme/web", "--token", "sensitive-input"}, true},
		{"coordinator", []string{"connection", "add", "--repo", "acme/web"}, true},
		{"coordinator", []string{"connection", "available"}, true},
		{"coordinator", []string{"github", "connect", "--token", "sensitive-input"}, true},
		{"coordinator", []string{"github", "connect"}, true},
		{"coordinator", []string{"github", "connect", "--org", "org/repo"}, true},
		{"coordinator", []string{"github", "connect", "--org", "org", "--personal"}, true},
		{"coordinator", []string{"github", "connect", "--personal", "--repo", "org/web"}, true},
		{"coordinator", []string{"github", "connect", "--repo", "org/web", "--smart-fallback-permissions"}, true},
		{"coordinator", []string{"github", "connect", "--repo", "org/web", "--variables-write"}, true},
		{"coordinator", []string{"github", "connect", "--variables-write"}, true},
		{"coordinator", []string{"github", "connect", "--repo", "acme/web\nother/repo"}, true},
		{"coordinator", []string{"github", "verify"}, true},
		{"runner", []string{"github", "inspect", "--identifier", "42", "--pem-stdin"}, true},
		{"runner", []string{"github", "secure-key", "--id", "app-42-75"}, true},
		{"coordinator", []string{"github", "inspect", "--identifier", "42", "--pem", "sensitive-input"}, true},
		{"coordinator", []string{"github", "inspect", "--identifier", "42", "--pem-stdin", "--installation-id", "75"}, true},
		{"coordinator", []string{"github", "import", "--identifier", "42", "--pem-stdin", "--installation-id", "-1"}, true},
		{"coordinator", []string{"github", "import", "--identifier", "42", "--pem-stdin", "--installation-id", "0"}, true},
		{"coordinator", []string{"github", "import", "--identifier", "org/app", "--pem-stdin"}, true},
		{"coordinator", []string{"github", "import", "--identifier", "0", "--pem-stdin"}, true},
		{"coordinator", []string{"github", "import", "--identifier", "42"}, true},
		{"coordinator", []string{"github", "replace-key", "--pem-stdin"}, true},
		{"coordinator", []string{"github", "replace-key", "--id", "app-42-75", "--pem", "sensitive-input"}, true},
		{"coordinator", []string{"github", "secure-key", "--id", "app-42-75", "--pem-stdin"}, true},
		{"coordinator", []string{"github", "disconnect", "--id", "  "}, true},
		{"runner", []string{"github", "pause", "--id", "app-1"}, true},
		{"runner", []string{"github", "connect", "--repo", "acme/web"}, true},
		{"coordinator", []string{"pool", "create", "--name", "   "}, true},
		{"coordinator", []string{"pool", "create", "--name", "Team Macs", "--device", "a,b"}, true},
		{"coordinator", []string{"pool", "create", "--name", "Team Macs", "--device", "a\nb"}, true},
		{"coordinator", []string{"pool", "update", "--name", "Team Macs", "--device", "a"}, true},
		{"coordinator", []string{"pool", "update", "--id", "p-1", "--name", "Team Macs"}, true},
		{"coordinator", []string{"pool", "update", "--id", "p-1", "--name", "Team Macs", "--device", "a", "--empty"}, true},
		{"coordinator", []string{"pool", "assign", "--repo", "acme/web"}, true},
		{"coordinator", []string{"pool", "assign", "--pool", "all"}, true},
		{"coordinator", []string{"pool", "delete"}, true},
		{"runner", []string{"pool", "assign", "--repo", "acme/web", "--pool", "all"}, true},
		{"runner", []string{"pool", "create", "--name", "Team Macs"}, true},
		{"runner", []string{"connection", "available", "--id", "acme/ci"}, true},
		{"runner", []string{"connection", "add", "--from", "acme/ci", "--repo", "acme/web"}, true},
		{"runner", []string{"connection", "disconnect"}, true},
		{"runner", []string{"connection", "finalize", "--id", "legacy"}, true},
		{"coordinator", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--scheduling-min-cpus", "-1"}, true},
		{"coordinator", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--scheduling-min-cpus", "3"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "3GiB", "--smart-scheduling"}, true},
		{"coordinator", []string{"configure", "--smart-scheduling", "--scheduling-min-cpus", "1"}, true},
		{"coordinator", []string{"configure", "--smart-scheduling", "--token-stdin"}, true},
		{"coordinator", []string{"configure", "--token", "sensitive-input"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "-3GiB"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "-1"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "0"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--warm-pool", "5"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--warm-pool", "-1"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--warm-pool", "1.5"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "2", "--warm-pool", "3"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "5"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--max-runners", "1.5"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--docker"}, true},
		{"runner", []string{"reserve", "--cpu", "2", "--memory", "8GiB", "--hosted-fallback"}, true},
		{"coordinator", []string{"configure", "--repo", "acme/ci", "--cpu", "2", "--memory", "3GiB", "--max-runners", "2"}, true},
		{"runner", []string{"cache"}, true},
		{"coordinator", []string{"cache", "--csv"}, true},
	} {
		var out bytes.Buffer
		err := Run(context.Background(), tc.role, dir, tc.args, true, strings.NewReader(""), &out, nil)
		var body object
		if (err != nil) != tc.wantErr || json.Unmarshal(out.Bytes(), &body) != nil || strings.Contains(out.String(), "sensitive-input") {
			t.Fatal("invalid offline command result")
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("offline command created service state")
		}
	}
}

func TestGitHubKeyStdin(t *testing.T) {
	args := []string{"github", "import", "--identifier", "Iv1_Ab-CD", "--pem-stdin"}
	const limit = 32 << 10
	input := "fake\r\n" + strings.Repeat("a", limit-7) + "\n"
	op, err := parse("coordinator", args, strings.NewReader(input))
	if err != nil || op.body["pem"] != input || op.path != "github-import" {
		t.Fatal("must preserve multiline input up to 32 KiB")
	}
	for _, bad := range []string{"", " \t\n", input + "a", "sensitive-input\xff", "sensitive-input\x00"} {
		op, err = parse("coordinator", args, strings.NewReader(bad))
		if err == nil || strings.Contains(err.Error(), "sensitive-input") || op.body["pem"] != nil {
			t.Fatal("invalid key input accepted or exposed in error")
		}
	}
	for _, args := range [][]string{
		{"github", "import", "--identifier", "42"},
		{"github", "replace-key", "--pem-stdin"},
		{"github", "import", "--identifier", "42", "--pem-stdin", "--installation-id", "0"},
		{"github", "inspect", "--identifier", "secret?input", "--pem-stdin"},
	} {
		r := strings.NewReader(input)
		if _, err := parse("coordinator", args, r); err == nil || r.Len() != len(input) {
			t.Fatal("invalid flags must fail before reading the key")
		}
	}
}

func TestLocalizedCLILeavesNamesAndProtocolValuesIntact(t *testing.T) {
	job := object{"name": "排队中", "device": "开发电脑", "status": "queued", "reason": "排队中"}
	stage := object{"name": "设备接单", "seen": true, "detail": "09:31 · 排队中"}
	connection := object{"name": "开发电脑", "connection_issue": "http_503", "connection_hint": "检查代理"}
	result := object{"jobs": []any{job}, "stages": []any{stage}, "content": "runs-on: sparemill", "repository": "team/example", "connections": []any{connection}}
	localizeDisplay(result, func(s string) string { return "[" + s + "]" })
	if connection["name"] != "开发电脑" || connection["connection_issue"] != "http_503" || connection["connection_hint"] != "[检查代理]" {
		t.Fatalf("unexpected localized connection: %+v", connection)
	}
	if job["name"] != "排队中" || job["device"] != "开发电脑" || job["status"] != "queued" || job["reason"] != "[排队中]" || stage["detail"] != "09:31 · 排队中" || stage["name"] != "[设备接单]" || result["content"] != "runs-on: sparemill" {
		t.Fatalf("unexpected localized response: %+v", result)
	}
}

func TestRunnerHelpSeparatesTemplateFromWarmPool(t *testing.T) {
	for english, phrases := range map[bool][]string{
		true:  {"stopped template", "only disk space", "--warm-pool defaults to 0"},
		false: {"关机模板", "只占磁盘", "--warm-pool 默认为 0"},
	} {
		help := Help("runner", english)
		for _, phrase := range phrases {
			if !strings.Contains(help, phrase) {
				t.Errorf("runner help missing %q", phrase)
			}
		}
	}
}
