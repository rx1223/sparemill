package localui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanelRequiresLocalSessionAndSameOrigin(t *testing.T) {
	addr := "127.0.0.1:8786"
	secret := "private-key"
	called := false
	panel := guard("coordinator", addr, secret, func() {}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }), func() string { return "en" })
	request := func(method, path, host, origin string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		panel.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", "/", addr, "", nil); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request("GET", "/open?key=wrong&desktop=1", addr, "", nil); w.Code != 403 {
		t.Fatal("unauthenticated login")
	}
	w := request("GET", "/open?key="+secret, addr, "", nil)
	if w.Code != 303 || len(w.Result().Cookies()) != 1 || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("no local session")
	}
	for _, endpoint := range []string{"/github-app/start", "/github-app/return"} {
		if w := request("GET", endpoint, addr, "", nil); !called || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("GitHub App callback must reach single-use state validation without a browser session or referrer")
		}
		called = false
		if w := request("GET", endpoint, "external.example", "", nil); w.Code != 403 || called {
			t.Fatal("foreign Host reached GitHub setup")
		}
	}
	if w := request("GET", "/github-setup-status", addr, "", nil); w.Code != 403 || called {
		t.Fatal("GitHub setup status reachable without a session")
	}
	for _, endpoint := range []string{"/github-app/new", "/github-app/cancel", "/github-app/start", "/github-app/return", "/github-connect"} {
		if w := request("POST", endpoint, addr, "http://"+addr, nil); w.Code != 403 || called {
			t.Fatal("setup POST reachable without a session")
		}
	}
	cookie := w.Result().Cookies()[0]
	if w := request("POST", "/cli/quit", addr, "http://"+addr, cookie); w.Code != 404 || called {
		t.Fatal("CLI is exposed through the browser panel")
	}
	if w := request("GET", "/", addr, "", cookie); w.Code != 200 || !called || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("authenticated forms need a same-origin referrer policy")
	}
	called = false
	for _, attempt := range []struct{ host, origin string }{{"untrusted.example", "http://untrusted.example"}, {addr, "https://foreign.example"}, {addr, "http://127.0.0.1:8788"}, {addr, "null"}, {addr, ""}} {
		if w := request("POST", "/settings", attempt.host, attempt.origin, cookie); w.Code != 403 || called {
			t.Fatal("foreign form reached panel")
		}
	}
	if w := request("POST", "/settings", addr, "http://"+addr, cookie); w.Code != 200 || !called {
		t.Fatal("valid request blocked")
	}
}
