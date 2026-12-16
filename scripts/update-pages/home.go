package main

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
)

// Only these static files may enter the site. The two videos and the logo
// live under watch/ and are shared with the standalone chapter players.
//
//go:embed home/index.html home/site.js home/site.css home/fleet.svg
var homepage embed.FS

func publishHome(tag, out, icons string) error {
	if len(tag) < 2 || tag[0] != 'v' || !versionRE.MatchString(tag[1:]) {
		return fmt.Errorf("invalid home page version")
	}
	for _, name := range []string{"site.js", "site.css", "fleet.svg", "runner.svg", "coordinator.svg"} {
		var data []byte
		var err error
		if name == "runner.svg" || name == "coordinator.svg" {
			file := filepath.Join(icons, name)
			info, e := os.Lstat(file)
			if e != nil || !info.Mode().IsRegular() || info.Size() == 0 {
				return fmt.Errorf("invalid application icon %s", name)
			}
			data, err = os.ReadFile(file)
		} else {
			data, err = homepage.ReadFile("home/" + name)
		}
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(out, name), data, 0644); err != nil {
			return err
		}
	}
	const repo = "https://github.com/rx1223/sparemill"
	for _, lang := range []string{"en", "zh"} {
		dir, base, other, docs := out, "./", "./zh/", repo+"#readme"
		if lang == "zh" {
			dir, base, other, docs = filepath.Join(out, "zh"), "../", "../", repo+"/blob/main/README.zh-CN.md"
			if err := os.Mkdir(dir, 0755); err != nil {
				return err
			}
		}
		choose := func(en, zh string) string {
			if lang == "zh" {
				return zh
			}
			return en
		}
		tpl, err := template.New("index.html").Funcs(template.FuncMap{"t": choose}).ParseFS(homepage, "home/index.html")
		if err != nil {
			return err
		}
		var page bytes.Buffer
		if err := tpl.Execute(&page, map[string]any{
			"Hosts": []string{choose("Mac A", "电脑 A") + " · ARM64", choose("PC B", "电脑 B") + " · x64"},
			"Base":  base, "Other": other, "Tag": tag, "Lang": lang, "Repo": repo, "Docs": docs,
			"File": repo + "/releases/download/" + tag + "/", "Notes": repo + "/releases/tag/" + tag,
			"Player": base + "watch/" + lang + "/", "Media": base + "watch/SpareMill-Quickstart-" + choose("En", "Zh"),
			"Guide": choose(repo+"/blob/main/README.md", docs),
		}); err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(dir, "index.html"), page.Bytes(), 0644); err != nil {
			return err
		}
	}
	return nil
}
