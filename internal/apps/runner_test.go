package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func TestRunnerOffersPlatformInstallerWhenMultipassIsMissing(t *testing.T) {
	for _, platform := range []struct {
		macOS bool
		link  string
	}{
		{true, "https://canonical.com/multipass/download/macos"},
		{false, "https://snapcraft.io/multipass"},
	} {
		var page bytes.Buffer
		err := runnerPage.ExecuteTemplate(&page, "page", runnerView{Idle: true, CanPair: true, MacOS: platform.macOS, MultipassState: "missing"})
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{platform.link, "重新检测", "配对并开始共享", "仅配对"} {
			if !strings.Contains(page.String(), text) {
				t.Errorf("missing setup instruction: %s", text)
			}
		}
	}
}

func TestRunnerRejectsIncompleteOrUnsafeTeamInvite(t *testing.T) {
	h, stop, err := Runner(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for _, invite := range []string{"", "private-test-code", "https://ci.example private-test-code extra", "http://ci.example private-test-code", "https://ci.example/?token=private-test-code x"} {
		w := runnerRequest(h, "POST", "/pair", url.Values{"code": {invite}, "share": {"start"}})
		if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "private-test-code") || w.Header().Get("Location") != "" {
			t.Fatal("invalid invitation was accepted, echoed or redirected")
		}
	}
	if s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", "")); s.Paired || s.State != "paused" {
		t.Fatal("invalid invitation changed device state")
	}
}

func TestRunnerTeamInviteRetainsPairIfStartNeedsSetup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	// The real host can have Multipass installed. This probe cannot create a VM.
	probe := filepath.Join(dir, "multipass")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var pairs atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/pair" {
			pairs.Add(1)
			var p protocol.PairRequest
			if json.NewDecoder(r.Body).Decode(&p) != nil || p.Code != "private-test-code" || p.Name == "" {
				t.Error("incorrect invite or empty default device name")
			}
			_ = json.NewEncoder(w).Encode(protocol.Credential{Token: "returned-device-token"})
			return
		}
		if r.URL.Path != "/v1/heartbeat" && r.URL.Path != "/v1/claim" {
			t.Errorf("unexpected device request: %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	form := url.Values{"code": {"  " + api.URL + "   private-test-code  "}, "share": {"start"}}
	for range 2 {
		w := runnerRequest(h, "POST", "/pair", form)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "设备已配对") || !strings.Contains(w.Body.String(), "服务暂不可用") || strings.Contains(w.Body.String(), "private-test-code") {
			t.Fatal("start failure should show the saved pair and next action")
		}
	}
	s := runnerResult(t, runnerCommand(h, "GET", "/cli/status", ""))
	if pairs.Load() != 1 || !s.Paired || s.State != "paused" || s.CoordinatorURL != api.URL || s.Name == "" || s.ReserveCPU < 1 || s.ReserveMemoryMiB < 1 {
		t.Fatalf("retry lost the pairing/default reservations: %+v", s)
	}
	if err := os.WriteFile(probe, []byte("#!/bin/sh\n[ \"$1\" = list ] || exit 1\necho '{\"list\":[]}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if w := runnerRequest(h, "POST", "/pair", form); w.Code != http.StatusSeeOther || pairs.Load() != 1 {
		t.Fatalf("pair and start should succeed after fixing the runtime: %d", w.Code)
	}
}

func TestRunnerRepeatedTeamInviteDoesNotRestartWorker(t *testing.T) {
	const address, name, code = "https://ci.example", "Office Mac", "private-code"
	drain := make(chan struct{})
	a := &runnerApp{ctx: context.Background(), phase: "share", drain: drain,
		prefs: runnerPrefs{Name: name, Token: "device-token", CoordinatorURL: address, PairingDigest: invitationDigest(code)}}
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			w := runnerRequest(a.action(a.pair), "POST", "/pair", url.Values{"code": {address + " " + code}, "share": {"start"}})
			if w.Code != http.StatusSeeOther {
				t.Errorf("duplicate combined submission failed: %d", w.Code)
			}
		}()
	}
	group.Wait()
	if a.phase != "share" || a.drain != drain {
		t.Fatal("duplicate submission replaced the active worker")
	}
}
func TestRunnerRuntimeCheckDoesNotEnableSharing(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "multipass")
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "probes")
	t.Setenv("MP_TEST_LOG", log)
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho checking >> \"$MP_TEST_LOG\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	app, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	check := func(state, text string) {
		t.Helper()
		page := runnerRequest(app, "GET", "/", nil)
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), text) {
			t.Fatalf("unexpected page for runtime state %s", state)
		}
		status := runnerResult(t, runnerCommand(app, "GET", "/cli/status", ""))
		if status.MultipassState != state || status.Paired || status.State != "paused" {
			t.Fatalf("unexpected state after runtime check: %+v", status)
		}
	}
	check("unchecked", "检测运行环境")
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("opening the panel or status invoked Multipass")
	}
	checkAction := func() {
		t.Helper()
		if w := runnerRequest(app, "POST", "/check-runtime", nil); w.Code != http.StatusSeeOther {
			t.Fatalf("unexpected check status: %d", w.Code)
		}
	}
	checkAction()
	check("unavailable", "服务暂不可用")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho checking >> \"$MP_TEST_LOG\"\necho '{\"list\":[]}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	checkAction()
	check("ready", "检测已就绪")
	hits, err := os.ReadFile(log)
	if err != nil || string(hits) != "checking\nchecking\n" {
		t.Fatal("expected one daemon probe per explicit check")
	}
}

func runnerRequest(h http.Handler, method, path string, fields url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(fields.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestRunnerPairsBeforeInstallingMultipassAndRestartsPaused(t *testing.T) {
	const token = "test-device-token"
	paused := make(chan struct{}, 1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/heartbeat" {
			var h protocol.Heartbeat
			if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+token || json.NewDecoder(r.Body).Decode(&h) != nil || (h.State != "paused" && h.State != "recovering") {
				t.Errorf("invalid paused heartbeat")
				w.WriteHeader(400)
				return
			}
			if h.State == "paused" {
				select {
				case paused <- struct{}{}:
				default:
				}
			}
			w.WriteHeader(204)
			return
		}
		var p protocol.PairRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v1/pair" || json.NewDecoder(r.Body).Decode(&p) != nil || p.Name != "Design Mac" || p.Code != "one-use-code" {
			t.Errorf("unexpected pairing request")
			http.Error(w, "invalid", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(protocol.Credential{Token: token})
	}))
	t.Cleanup(api.Close)
	dir := t.TempDir()
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	w := runnerRequest(h, "POST", "/pair", url.Values{"url": {api.URL}, "name": {"Design Mac"}, "code": {"one-use-code"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("pair returned %d: %s", w.Code, w.Body.String())
	}
	// Pasting the same team's one-line invitation without opting in must retain
	// the legacy form's identity and keep sharing paused.
	w = runnerRequest(h, "POST", "/pair", url.Values{"code": {api.URL + " one-use-code"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/?saved=paired" || runnerResult(t, runnerCommand(h, "GET", "/cli/status", "")).State != "paused" {
		t.Fatal("pair-only team invitation started sharing or failed to reuse the device")
	}
	w = runnerRequest(h, "GET", w.Header().Get("Location"), nil)
	page := w.Body.String()
	if w.Code != 200 || !strings.Contains(page, "Design Mac") || !strings.Contains(page, "配对成功") || !strings.Contains(page, `action="/start"`) || strings.Contains(page, token) || strings.Contains(page, "one-use-code") {
		t.Fatal("paired UI should offer manual start and keep secrets out of HTML")
	}
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("paired device did not report paused status")
	}
	stop()
	h, stop, err = Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(4 * time.Second)
	for {
		w = runnerRequest(h, "GET", "/", nil)
		page = w.Body.String()
		if strings.Contains(page, "Design Mac") && strings.Contains(page, "已暂停") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("device identity and paused startup did not survive restart")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRunnerPauseIsIdempotentAndDrainsBeforeReconfigure(t *testing.T) {
	a := &runnerApp{ctx: context.Background(), phase: "share", drain: make(chan struct{})}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.pause(nil)
		}()
	}
	wg.Wait()
	select {
	case <-a.drain:
	default:
		t.Fatal("pause did not signal the worker")
	}
	if a.phase != "drain" || a.ctx.Err() != nil {
		t.Fatal("pause should drain pending work without cancelling its context")
	}
	if _, err := a.idlePrefs(); err == nil {
		t.Fatal("a draining worker must retain its settings and device identity")
	}
}

func TestRunnerReservesFractionalGiBAndRejectsInvalidUpdates(t *testing.T) {
	dir := t.TempDir()
	h, stop, err := Runner(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	for _, value := range []string{"0.5", "NaN", "-1", "999999999"} {
		w := runnerRequest(h, "POST", "/settings", url.Values{"cpus": {"1"}, "memoryGiB": {value}})
		want := http.StatusBadRequest
		if value == "0.5" {
			want = http.StatusSeeOther
		}
		if w.Code != want {
			t.Fatalf("reserving %s GiB returned %d, want %d", value, w.Code, want)
		}
		if want == http.StatusSeeOther {
			back := runnerRequest(h, "GET", w.Header().Get("Location"), nil)
			if !strings.Contains(back.Body.String(), "资源设置已保存") {
				t.Fatal("reservation did not show a success confirmation")
			}
		}
	}
	var p runnerPrefs
	if err := store.Load(filepath.Join(dir, "runner.json"), &p); err != nil || p.ReserveCPUs != 1 || p.ReserveMemoryMiB != 512 {
		t.Fatalf("expected to retain last valid reservation, got %d CPUs, %d MiB, error %v", p.ReserveCPUs, p.ReserveMemoryMiB, err)
	}
}
