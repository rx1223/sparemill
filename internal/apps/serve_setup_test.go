package apps

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/localui"
)

const (
	testServeNode  = `{"BackendState":"Running","Self":{"Online":true,"DNSName":"ci.example.ts.net."},"CurrentTailnet":{"MagicDNSEnabled":true,"MagicDNSSuffix":"example.ts.net"},"CertDomains":["ci.example.ts.net"]}`
	testServeRoute = `{"TCP":{"8443":{"HTTPS":true}},"Web":{"ci.example.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787/"}}}}}`
)

// The fixture accepts only a fixed private HTTPS route. Neither this test nor
// any failure case can accidentally run a developer's real Tailscale client.
type serveFixture struct {
	t                   *testing.T
	node, before, after string
	port                string
	writes, reads       int
	fail                string
}

func (f *serveFixture) call(ctx context.Context, args ...string) ([]byte, error) {
	f.t.Helper()
	var output string
	switch strings.Join(args, " ") {
	case "status --json --peers=false":
		output = f.node
	case "serve status --json":
		f.reads++
		output = f.before
		if f.writes > 0 {
			output = f.after
		}
	case "serve --bg --https=" + f.port + " http://127.0.0.1:8787":
		f.writes++
		if f.fail != "" {
			return []byte(f.fail), errors.New(f.fail)
		}
		output = "CLI stdout is not a trusted source of URLs"
	default:
		f.t.Fatalf("unexpected Tailscale operation %q", args)
	}
	return []byte(output), ctx.Err()
}

func TestServeRequiresExplicitConfirmationAndLiveRepository(t *testing.T) {
	c := &control{engine: &coordinator.Coordinator{}}
	if _, err := c.setupServe(context.Background(), false); err != errServeConfirm {
		t.Fatal(err)
	}
	c.retired = true
	if _, err := c.setupServe(context.Background(), true); err == nil {
		t.Fatal("retired panel allowed setup")
	}
	c.retired = false
	c.engine = nil
	if _, err := c.setupServe(context.Background(), true); err == nil {
		t.Fatal("unconfigured panel allowed setup")
	}
	for _, err := range []error{errServeConfirm, errServeBusy, errServeMissing, errServeOffline, errServeDNS, errServeRead, errServeConflict, errServeWrite} {
		if localui.EnglishMessage(err.Error()) == err.Error() {
			t.Errorf("missing setup translation for %v", err)
		}
	}
}

func TestServeUsesAppExecutableInCLIMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX test executable")
	}
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	if findTailscale([]string{missing}) != nil {
		t.Fatal("unexpected client")
	}
	exe := filepath.Join(root, "Tailscale")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nprintf '%s' \"$TAILSCALE_BE_CLI $*\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TAILSCALE_BE_CLI", "0")
	cli := findTailscale([]string{missing, exe})
	if cli == nil {
		t.Fatal("client not found")
	}
	output, err := cli(context.Background(), "serve", "status", "--json")
	if err != nil || string(output) != "1 serve status --json" {
		t.Fatalf("unexpected CLI mode or arguments %q %v", output, err)
	}
}

func TestServePrivateSetupAndReadOnlyDetection(t *testing.T) {
	for _, tc := range []struct {
		name, before, port string
	}{
		{"first setup", "null", "8443"},
		{"empty", "{}", "8443"},
		{"other https", `{"TCP":{"443":{"HTTPS":true}}}`, "8443"},
		{"occupied TCP", `{"TCP":{"8443":{"TCPForward":"localhost:8000"}}}`, "10000"},
		{"web handler", `{"Web":{"ci.example.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://localhost:8786"}}}}}`, "10000"},
		{"reserved for Funnel", `{"AllowFunnel":{"ci.example.ts.net:8443":true}}`, "10000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serveFixture{t: t, node: testServeNode, before: tc.before, after: strings.ReplaceAll(testServeRoute, "8443", tc.port), port: tc.port}
			ctx := context.Background()
			got, err := inspectServe(ctx, f.call, false)
			if err != nil || got["address"] != "" || f.writes != 0 {
				t.Fatalf("detection changed state %+v %v", got, err)
			}
			got, err = inspectServe(ctx, f.call, true)
			expected := "https://ci.example.ts.net:" + tc.port
			if err != nil || got["address"] != expected || got["state"] != "created" || f.writes != 1 || f.reads != 3 {
				t.Fatalf("setup failed %+v %v", got, err)
			}
			got, err = inspectServe(ctx, f.call, true)
			if err != nil || got["address"] != expected || got["state"] != "existing" || f.writes != 1 {
				t.Fatalf("repeated setup changed state %+v %v", got, err)
			}
		})
	}
}

func TestServeSetupPreservesUnsafeOrUnknownState(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         error
	}{
		{"status failed", "not json", errServeRead},
		{"unknown schema", `{"Listeners":[]}`, errServeRead},
		{"both occupied", `{"TCP":{"8443":{"HTTPS":true},"10000":{"HTTPS":true}}}`, errServeConflict},
		{"temporary foreground", `{"Foreground":{"session":{}}}`, errServeConflict},
		{"public device API", strings.Replace(testServeRoute, `"TCP"`, `"AllowFunnel":{"ci.example.ts.net:8443":true},"TCP"`, 1), errServeConflict},
		{"private and public device routes", strings.Replace(testServeRoute, `"Web":{`, `"AllowFunnel":{"ci.example.ts.net:443":true},"Web":{"ci.example.ts.net:443":{"Handlers":{"/":{"Proxy":"http://localhost:8787"}}},`, 1), errServeConflict},
		{"different node", strings.ReplaceAll(testServeRoute, "ci.example", "other.example"), errServeConflict},
		{"additional path", strings.Replace(testServeRoute, `"/":`, `"/extra":{"Proxy":"http://localhost:8000"},"/":`, 1), errServeConflict},
		{"conflicting TCP", strings.Replace(testServeRoute, `"HTTPS":true`, `"HTTPS":true,"TCPForward":"localhost:8786"`, 1), errServeConflict},
		{"additional path handler", strings.Replace(testServeRoute, `"Proxy"`, `"Path":"/tmp","Proxy"`, 1), errServeConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serveFixture{t: t, node: testServeNode, before: tc.config}
			got, err := inspectServe(context.Background(), f.call, true)
			if err != tc.want || got != nil || f.writes != 0 {
				t.Fatalf("unsafe setup %+v %v", got, err)
			}
		})
	}
}

func TestServeSetupValidatesMachineAndApproval(t *testing.T) {
	for _, tc := range []struct {
		name, node string
		want       error
	}{
		{"invalid", "bad", errServeOffline},
		{"offline", strings.Replace(testServeNode, "Running", "Stopped", 1), errServeOffline},
		{"disconnected", strings.Replace(testServeNode, `"Online":true`, `"Online":false`, 1), errServeOffline},
		{"magicdns off", strings.Replace(testServeNode, `"MagicDNSEnabled":true`, `"MagicDNSEnabled":false`, 1), nil},
		{"HTTPS disabled", strings.Replace(testServeNode, `["ci.example.ts.net"]`, `[],"AuthURL":"https://unexpected.example"`, 1), nil},
		{"certificate mismatch", strings.Replace(testServeNode, `["ci.example.ts.net"]`, `["wrong.example.ts.net"]`, 1), errServeDNS},
		{"other network", strings.Replace(testServeNode, `"MagicDNSSuffix":"example.ts.net"`, `"MagicDNSSuffix":"other.ts.net"`, 1), errServeDNS},
		{"bad DNS", strings.ReplaceAll(testServeNode, "ci.example.ts.net", "evil.example@ci.example.ts.net"), errServeDNS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := serveFixture{t: t, node: tc.node}
			got, err := inspectServe(context.Background(), f.call, true)
			if err != tc.want || f.reads != 0 || f.writes != 0 || got["address"] != "" {
				t.Fatalf("unexpected operation %+v %v", got, err)
			}
			if err == nil && (got["state"] != "approval" || got["approval_url"] != "https://login.tailscale.com/admin/dns") {
				t.Fatalf("unsafe approval URL %+v", got)
			}
		})
	}
}

func TestServeSetupRejectsUnverifiedWrites(t *testing.T) {
	for _, after := range []string{"", "{}", strings.ReplaceAll(testServeRoute, "8787", "8786"), strings.Replace(testServeRoute, `"TCP"`, `"AllowFunnel":{"ci.example.ts.net:8443":true},"TCP"`, 1), strings.ReplaceAll(testServeRoute, "ci.example", "another.example")} {
		f := serveFixture{t: t, node: testServeNode, before: "{}", port: "8443", after: after}
		if after == "" {
			f.fail = "private CLI error https://unexpected.example"
		}
		got, err := inspectServe(context.Background(), f.call, true)
		if err != errServeWrite || got != nil || f.writes != 1 {
			t.Fatalf("unverified destination %+v %v", got, err)
		}
	}
}
