package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
)

//go:embed watch.html
var watchHTML string

// Only copy the images and videos referenced by the two players. Never
// include the entire documentation tree or files from the release directory.
func publishWatch(docs, out string) error {
	t, err := template.New("watch").Parse(watchHTML)
	if err != nil {
		return err
	}
	watch := filepath.Join(out, "watch")
	if err := os.Mkdir(watch, 0755); err != nil {
		return err
	}
	copyAsset := func(folder, filename string) error {
		path := filepath.Join(docs, folder, filename)
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("missing or invalid media file %s", path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(watch, filename), b, 0644)
	}
	if err := copyAsset("images", "sparemill.svg"); err != nil {
		return err
	}
	for locale, suffix := range map[string]string{"en": "En", "zh": "Zh"} {
		name := "SpareMill-Quickstart-" + suffix
		for _, ext := range []string{".mp4", ".jpg"} {
			if err := copyAsset("videos", name+ext); err != nil {
				return err
			}
		}
		dir := filepath.Join(watch, locale)
		if err := os.Mkdir(dir, 0755); err != nil {
			return err
		}
		var page bytes.Buffer
		if err := t.Execute(&page, struct {
			Zh    bool
			Media string
		}{locale == "zh", name}); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), page.Bytes(), 0644); err != nil {
			return err
		}
	}
	return nil
}
