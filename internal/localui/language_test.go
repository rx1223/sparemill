package localui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestLanguageSwitchPersistsAndKeepsTemplateData(t *testing.T) {
	dir := t.TempDir()
	render := NewPage("软件更新", updatesBody)
	view := updateView{Role: "runner", Version: "0.10.0", Available: true, Automatic: true, Message: "检查超时，请确认网络连接后重试。"}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := "page"
		if r.URL.Path == "/updates/status" {
			name = "update-status"
		}
		if err := render.ExecuteTemplate(w, name, view); err != nil {
			t.Fatal(err)
		}
	})
	request := func(method, path, lang string) *httptest.ResponseRecorder {
		prefs, err := newLanguagePreference(dir)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "http://127.0.0.1:8786"+path, strings.NewReader(url.Values{"language": {lang}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Referer", "http://127.0.0.1:8786/updates")
		prefs.panel(handler).ServeHTTP(w, r)
		return w
	}
	before := request("GET", "/updates", "")
	if before.Code != 200 || !strings.Contains(before.Body.String(), `lang="en"`) || !strings.Contains(before.Body.String(), `value="zh-CN"`) || strings.Contains(before.Body.String(), view.Message) {
		t.Fatal("default English view or translation missing", before.Body.String())
	}
	if w := request("POST", "/language", "zh-CN"); w.Code != 303 || w.Header().Get("Location") != "/updates" {
		t.Fatal(w.Code, w.Header())
	}
	if body := request("GET", "/updates/status", "").Body.String(); !strings.Contains(body, view.Message) {
		t.Fatal("polling fragment lost saved language", body)
	}
	if w := request("POST", "/language", "bogus"); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := request("GET", "/updates", ""); !strings.Contains(w.Body.String(), `lang="zh-CN"`) {
		t.Fatal("invalid input changed the language")
	}
	if w := request("POST", "/language", "en"); w.Code != 303 {
		t.Fatal(w.Code)
	}
	if w := request("GET", "/updates", ""); w.Header().Get("Content-Language") != "en" {
		t.Fatal(w.Header())
	}
}

func TestUpdatePageUsesOfficialReleasesForBothApps(t *testing.T) {
	for _, lang := range []string{"en", "zh-CN"} {
		for _, role := range []string{"coordinator", "runner"} {
			for _, available := range []bool{true, false} {
				w := httptest.NewRecorder()
				v := updateView{Role: role, Version: Version, Available: available}
				if err := updatesPage.ExecuteTemplate(&languageWriter{w, lang}, "page", v); err != nil {
					t.Fatal(err)
				}
				body := w.Body.String()
				if !strings.Contains(body, `href="https://github.com/rx1223/sparemill/releases"`) ||
					strings.Contains(body, "/update-source") || strings.Contains(body, "release_token") ||
					strings.Contains(body, `value="check"`) != available || strings.Contains(body, `value="enable"`) != available {
					t.Errorf("unexpected update options for %s in %s, available=%t", role, lang, available)
				}
			}
		}
	}
}

func TestMenuDestinationStaysOnTrustedPages(t *testing.T) {
	for _, s := range []string{"https://example.com", "//example.com", "/open?key=secret", "/quit", "/\\other"} {
		if got := menuDestination(s); got != "/" {
			t.Fatal(fmt.Sprintf("%q led to %q", s, got))
		}
	}
}
