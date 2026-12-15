package localui

import (
	"html"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/coordinator"
)

func TestHostedAndCacheOptionsInBothLanguages(t *testing.T) {
	body, err := os.ReadFile("../apps/coordinator.html")
	if err != nil {
		t.Fatal(err)
	}
	page := NewPage("Coordinator · 管理端", string(body))
	recipes := coordinator.CacheRecipes()
	for _, lang := range []string{"en", "zh-CN"} {
		for _, enabled := range []bool{false, true} {
			status := coordinator.HostedStatus{RunsOn: coordinator.HostedRunsOn, Enabled: enabled}
			if enabled {
				status.Target = "arm64"
				status.CheckedAt = time.Now()
			}
			view := map[string]any{
				"Repo": "example/build", "FormRepo": "example/build", "Docker": enabled, "HostedFallback": enabled,
				"Hosted": status, "CacheRecipes": recipes, "HasApp": true,
			}
			w := httptest.NewRecorder()
			if err := page.ExecuteTemplate(&languageWriter{w, lang}, "repo-setup", view); err != nil {
				t.Fatal(err)
			}
			out := html.UnescapeString(w.Body.String())
			for _, flag := range []string{"hostedFallback", "docker"} {
				if strings.Contains(out, `type="checkbox" name="`+flag+`" checked`) != enabled ||
					!strings.Contains(out, `type="hidden" name="`+flag+`" value="off"`) {
					t.Fatalf("%s: incorrect toggle for %s with setting %v", lang, flag, enabled)
				}
			}
			if !strings.Contains(out, coordinator.HostedRunsOn) || !strings.Contains(out, `data-copy-yaml="hosted-yaml"`) ||
				strings.Contains(out, "Ubuntu 24.04 ARM64") != enabled || !strings.Contains(out, "Variables") {
				t.Fatalf("%s: missing opt-in YAML, permission warning or incorrect last target", lang)
			}
			for _, recipe := range recipes {
				if !strings.Contains(out, recipe.YAML) || !strings.Contains(out, `data-copy-yaml="cache-`+recipe.ID+`"`) {
					t.Fatalf("%s: cache recipe %s changed in the web UI", lang, recipe.ID)
				}
			}
		}
	}
}
