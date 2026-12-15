package deviceapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAddressCheckThroughHTTPSProxyAndRealPairing(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(Handler(reg, nil, nil))
	defer api.Close()
	target, _ := url.Parse(api.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	var seen sync.Map
	var probes atomic.Int32
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if nonce := r.Header.Get(checkHeader); nonce != "" {
			b, err := io.ReadAll(r.Body)
			if _, duplicate := seen.LoadOrStore(nonce, true); duplicate || err != nil || len(b) != 0 || r.Method != "POST" || r.RequestURI != "/v1/pair" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("check must be a fresh credential-free POST")
			}
			probes.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
	defer tls.Close()
	ctx := context.Background()
	_, items, err := reg.IssueInvitations([]string{"Member"}, tls.URL, "", true)
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(tls.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	client.httpClient.Transport = tls.Client().Transport
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if e := reg.CheckAddress(ctx, tls.URL, client.httpClient.Transport); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if probes.Load() != 6 || len(reg.List()) != 0 || reg.Invitations()[0].Status != "pending" {
		t.Fatal("check changed device state")
	}
	// A previous nonce cannot be used a second time, even on the same route.
	seen.Range(func(key, _ any) bool {
		w := httptest.NewRecorder()
		reg.answerCheck(w, key.(string))
		if w.Code != 409 || w.Header().Get(proofHeader) != "" {
			t.Error("stale check returned a proof")
		}
		return true
	})
	token, err := client.Pair(ctx, "Test device", items[0].Code)
	if err != nil || token == "" || len(reg.List()) != 1 {
		t.Fatal("pair after check failed", err)
	}
	if _, err = client.Pair(ctx, "Duplicate", items[0].Code); err == nil {
		t.Fatal("code reused")
	}
}

func TestAddressCheckRejectsIncorrectOrUntrustedEndpoints(t *testing.T) {
	reg, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var followed atomic.Bool
	for _, tc := range []struct {
		name    string
		handler http.Handler
		want    string
	}{
		{"different Coordinator", Handler(other, nil, nil), "身份检查"},
		{"echo", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(proofHeader, r.Header.Get(checkHeader))
			w.WriteHeader(204)
		}), "身份检查"},
		{"admin page", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "private upstream error") }), "身份检查"},
		{"denied", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "private upstream error", 403) }), "403"},
		{"redirect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/pair" {
				followed.Store(true)
			}
			http.Redirect(w, r, "/private", 307)
		}), "307"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(tc.handler)
			defer server.Close()
			err := reg.CheckAddress(context.Background(), server.URL, server.Client().Transport)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private") || followed.Load() {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
	tls := httptest.NewTLSServer(Handler(reg, nil, nil))
	defer tls.Close()
	if err := reg.CheckAddress(context.Background(), tls.URL, nil); err == nil || !strings.Contains(err.Error(), "证书") {
		t.Fatalf("expected TLS trust failure: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := reg.CheckAddress(ctx, tls.URL, tls.Client().Transport); err == nil || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("canceled check succeeded")
	}
	reg.checks.Range(func(_, _ any) bool { t.Error("probe was retained after error"); return false })
}
