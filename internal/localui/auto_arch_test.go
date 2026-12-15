package localui

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/rx1223/sparemill/internal/coordinator"
)

func TestAutoArchitectureInBothLanguages(t *testing.T) {
	setup, err := os.ReadFile("../apps/coordinator.html")
	if err != nil {
		t.Fatal(err)
	}
	settings := NewPage("Coordinator · 管理端", string(setup))
	activity, err := os.ReadFile("../apps/activity.html")
	if err != nil {
		t.Fatal(err)
	}
	monitor := NewPage("运行状态", string(activity))
	for _, tc := range []struct{ lang, option, arch string }{
		{"en", "Auto Architecture", "ARM64 or x64"},
		{"zh-CN", "自动选择架构", "ARM64 或 x64"},
	} {
		for _, arch := range []string{"", "auto", "x64", "arm64"} {
			view := map[string]any{
				"Repo": "example/build", "FormRepo": "example/build", "HasApp": true,
				"DefaultArch": arch, "Hosted": coordinator.HostedStatus{RunsOn: coordinator.HostedRunsOn},
			}
			w := httptest.NewRecorder()
			if err := settings.ExecuteTemplate(&languageWriter{w, tc.lang}, "repo-setup", view); err != nil {
				t.Fatal(err)
			}
			_, rest, ok := strings.Cut(w.Body.String(), `<select name="defaultArch"`)
			picker, _, end := strings.Cut(rest, "</select>")
			if !ok || !end || !strings.Contains(picker, tc.option) || strings.Contains(picker, `value=""`) != (arch == "") {
				t.Fatalf("%s: wrong architecture choices for %q: %s", tc.lang, arch, picker)
			}
			for _, choice := range []string{"auto", "x64", "arm64"} {
				option := `value="` + choice + `"`
				if !strings.Contains(picker, option) || strings.Contains(picker, option+" selected") != (arch == choice) {
					t.Errorf("%s: wrong architecture selection for %q: %s", tc.lang, arch, picker)
				}
			}
		}
		w := httptest.NewRecorder()
		jobs := []map[string]any{{"Arch": "auto", "CPUs": 2, "MemoryMiB": 4096, "Labels": "sparemill"}}
		if err := monitor.ExecuteTemplate(&languageWriter{w, tc.lang}, "activity", map[string]any{"Jobs": jobs}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(w.Body.String(), tc.arch+" · 2 vCPU") {
			t.Errorf("%s: queue should describe both eligible architectures", tc.lang)
		}
	}
}
