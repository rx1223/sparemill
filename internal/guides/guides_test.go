package guides

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallRoleSkills(t *testing.T) {
	base := t.TempDir()
	for role, skill := range map[string]string{"coordinator": "sparemill-admin", "runner": "sparemill-runner"} {
		t.Run(role, func(t *testing.T) {
			target := filepath.Join(base, skill, "SKILL.md")
			installed, err := Install(role, base, true)
			if err != nil || installed != target {
				t.Fatalf("install = %q, %v; want %q", installed, err, target)
			}
			got, err := os.ReadFile(target)
			if err != nil {
				t.Fatal(err)
			}
			want, err := Show(role, true)
			if err != nil || !bytes.Equal(got, want) || !bytes.Contains(got, []byte("\nname: "+skill+"\n")) {
				t.Fatalf("installed file does not match embedded %s skill: %v", role, err)
			}
			before, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = Install(role, base, true); err != nil {
				t.Fatal(err)
			}
			after, err := os.Stat(target)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("repeat installation replaced the original file: %v", err)
			}
			if err := os.WriteFile(target, []byte("local edits"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := Install(role, base, true); err == nil {
				t.Fatal("expected a conflict with local edits")
			}
			got, err = os.ReadFile(target)
			if err != nil || string(got) != "local edits" {
				t.Fatalf("conflicting installation changed local edits: %v", err)
			}
		})
	}
}

func TestInstallRefusesSymlinks(t *testing.T) {
	for _, entry := range []string{"directory", "file"} {
		t.Run(entry, func(t *testing.T) {
			base := t.TempDir()
			outside := t.TempDir()
			skillDir := filepath.Join(base, "sparemill-runner")
			link, destination := skillDir, outside
			if entry == "file" {
				if err := os.Mkdir(skillDir, 0700); err != nil {
					t.Fatal(err)
				}
				link = filepath.Join(skillDir, "SKILL.md")
				destination = filepath.Join(outside, "untouched")
				// Even if a linked file already matches the bundled skill, accepting
				// it could activate someone else's edits on a later agent session.
				body, err := Show("runner", true)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(destination, body, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(destination, link); err != nil {
				t.Fatal(err)
			}
			if _, err := Install("runner", base, true); err == nil {
				t.Fatalf("expected installation through %s symlink to fail", entry)
			}
			preserved, err := os.Readlink(link)
			if err != nil || preserved != destination {
				t.Fatalf("existing symlink changed: %q, %v", preserved, err)
			}
			if _, err := os.Stat(filepath.Join(outside, "SKILL.md")); !os.IsNotExist(err) {
				t.Fatalf("unexpected file in the symlink destination: %v", err)
			}
		})
	}
}

func TestBothGuideLanguagesAreAvailableOffline(t *testing.T) {
	for _, lang := range []struct {
		english bool
		heading string
	}{{true, "SpareMill"}, {false, "余力"}} {
		for _, role := range []string{"runner", "coordinator"} {
			body, err := Show(role, lang.english)
			if err != nil || !bytes.Contains(body, []byte(lang.heading)) {
				t.Fatalf("%s guide (english=%v): %v", role, lang.english, err)
			}
			path, err := Install(role, t.TempDir(), lang.english)
			if err != nil {
				t.Fatal(err)
			}
			installed, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(body, installed) {
				t.Fatal("installed guide does not use the selected language")
			}
		}
		payload, err := Prompts(lang.english)
		if err != nil || len(payload) == 0 {
			t.Fatal("missing prompts in selected language", err)
		}
	}
}
