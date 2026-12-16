package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchPlayers(t *testing.T) {
	docs := t.TempDir()
	asset := func(name string) {
		t.Helper()
		path := filepath.Join(docs, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	asset("images/sparemill.svg")
	asset("videos/unrelated.mp4")
	asset("videos/index.html")
	for _, suffix := range []string{"En", "Zh"} {
		asset("videos/SpareMill-Quickstart-" + suffix + ".jpg")
		asset("videos/SpareMill-Quickstart-" + suffix + ".mp4")
	}
	out := t.TempDir()
	if err := publishWatch(docs, out); err != nil {
		t.Fatal(err)
	}
	watch := filepath.Join(out, "watch")
	files, err := os.ReadDir(watch)
	if err != nil || len(files) != 7 { // two languages, four media files, one logo
		t.Fatal("unexpected player assets", files, err)
	}
	for lang, suffix := range map[string]string{"en": "En", "zh": "Zh"} {
		page, err := os.ReadFile(filepath.Join(watch, lang, "index.html"))
		if err != nil {
			t.Fatal(err)
		}
		media := "SpareMill-Quickstart-" + suffix
		home, sharing, scheduling := "../../", "Smart Sharing", "Smart Scheduling"
		if lang == "zh" {
			home, sharing, scheduling = "../../zh/", "智能共享", "智能调度"
		}
		for _, want := range []string{
			"<video controls playsinline", media + ".mp4?v=0.23.0", media + ".jpg?v=0.23.0",
			`class="brand" href="` + home + `"`, "1:52", sharing, scheduling,
		} {
			if !strings.Contains(string(page), want) {
				t.Errorf("%s missing %s", lang, want)
			}
		}
		next := string(page)
		for _, start := range []string{"4", "32", "48", "62", "80", "87", "95", "101"} {
			var ok bool
			_, next, ok = strings.Cut(next, `href="#t=`+start+`"><time datetime="PT`+start+`S">`)
			if !ok {
				t.Fatalf("%s missing or out of order chapter at %ss", lang, start)
			}
		}
		for _, ext := range []string{".mp4", ".jpg"} {
			data, err := os.ReadFile(filepath.Join(watch, media+ext))
			if err != nil || string(data) != "videos/"+media+ext {
				t.Errorf("%s missing or changed %s", lang, media+ext)
			}
		}
	}
	if err := os.Remove(filepath.Join(docs, "videos/SpareMill-Quickstart-En.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := publishWatch(docs, t.TempDir()); err == nil {
		t.Fatal("built a player without its video")
	}
}
