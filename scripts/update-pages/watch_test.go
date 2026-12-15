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
		for _, want := range []string{"<video controls playsinline", media + ".mp4", media + ".jpg", "#t=32", "#t=62"} {
			if !strings.Contains(string(page), want) {
				t.Errorf("%s missing %s", lang, want)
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
