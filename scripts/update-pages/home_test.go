package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductPages(t *testing.T) {
	out := t.TempDir()
	icons := filepath.Join("..", "macos", "icons")
	if err := publishHome("latest", out, icons); err == nil {
		t.Fatal("expected a versioned release")
	}
	if err := publishHome("v1.2.3", out, icons); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fleet.svg", "coordinator.svg", "runner.svg", "site.css", "site.js"} {
		if s, err := os.Stat(filepath.Join(out, name)); err != nil || s.Size() == 0 {
			t.Errorf("missing %s", name)
		}
	}
	for _, tc := range []struct{ folder, prefix, alternate, lang, video, feature string }{
		{"", "./", "./zh/", "en", "En", "Smart Scheduling"},
		{"zh", "../", "../", "zh", "Zh", "智能调度"},
	} {
		data, err := os.ReadFile(filepath.Join(out, tc.folder, "index.html"))
		if err != nil {
			t.Fatal(err)
		}
		page := string(data)
		if strings.Contains(page, "ZgotmplZ") || strings.Contains(page, "<no value>") {
			t.Fatal("unsafe or incomplete template")
		}
		for _, want := range []string{
			tc.feature, tc.prefix + "watch/" + tc.lang + "/#t=87", tc.prefix + "watch/SpareMill-Quickstart-" + tc.video + ".mp4?v=v1.2.3",
			tc.prefix + "site.js?v=v1.2.3", tc.prefix + "site.css?v=v1.2.3", tc.prefix + "fleet.svg?v=v1.2.3",
			`id="lang" href="` + tc.alternate + `"`, `id="scheduling"`, `id="download"`, "sparemill-coordinator-macos-universal.zip",
			"sparemill-runner-macos-universal.pkg", "SHA256SUMS.txt",
			`/releases/tag/v1.2.3" class="news"><b>v1.2.3</b>`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s lacks %s", tc.lang, want)
			}
		}
		if strings.Count(page, `id="copy"`) != 1 || !strings.Contains(page, `<button id="copy"`) {
			t.Error("copy selector must identify the button only")
		}
		if strings.Count(page, "/releases/download/v1.2.3/") != 7 {
			t.Error("missing versioned download")
		}
	}
}
