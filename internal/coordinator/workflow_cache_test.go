package coordinator

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestCacheRecipes(t *testing.T) {
	pinned := regexp.MustCompile(`^[^@]+@[a-f0-9]{40}$`)
	files := map[string]string{"npm": "package-lock.json", "pnpm": "pnpm-lock.yaml", "pip": "requirements.txt", "go": "go.mod", "docker": "Dockerfile"}
	for _, recipe := range CacheRecipes() {
		file, ok := files[recipe.ID]
		if !ok || recipe.Title == "" {
			t.Fatal("unknown or duplicate cache recipe", recipe.ID)
		}
		delete(files, recipe.ID)
		t.Run(recipe.ID, func(t *testing.T) {
			workflow := `name: Check cache
on: [push, pull_request, workflow_dispatch]
permissions:
  contents: read
jobs:
  test:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
` + recipe.YAML
			var doc struct {
				Jobs map[string]struct {
					Steps []struct {
						Uses, Run, If string
						With          map[string]string
					}
				}
			}
			if err := yaml.Unmarshal([]byte(workflow), &doc); err != nil {
				t.Fatal(err)
			}
			steps := doc.Jobs["test"].Steps
			if len(steps) < 3 {
				t.Fatal("invalid workflow")
			}
			for _, s := range steps {
				if s.Uses != "" && !pinned.MatchString(s.Uses) {
					t.Fatal("unpinned action", s.Uses)
				}
				if s.With["cache"] == "true" || s.With["push"] == "true" {
					t.Fatal("implicit save or publication")
				}
			}
			if strings.Contains(recipe.YAML, "secrets.") || !strings.Contains(recipe.YAML, cacheScope) ||
				!strings.Contains(recipe.YAML, "github.event_name == 'push'") ||
				!strings.Contains(recipe.YAML, "github.ref == format('refs/heads/{0}', github.event.repository.default_branch)") {
				t.Fatal("cache lacks isolation or write guard")
			}
			last := steps[len(steps)-1]
			if recipe.ID == "docker" {
				if !strings.Contains(last.With["cache-from"], "type=gha,version=2") ||
					!strings.Contains(last.With["cache-to"], cacheWrite) || !strings.Contains(last.With["cache-to"], "|| ''") ||
					last.With["load"] != "true" || last.With["push"] != "false" || last.With["tags"] != "sparemill-ci:local" ||
					steps[1].With["cache-binary"] != "false" {
					t.Fatal("unexpected Docker cache policy")
				}
			} else {
				restore := steps[len(steps)-3]
				if !strings.HasPrefix(restore.Uses, "actions/cache/restore@") || !strings.Contains(restore.With["key"], file) ||
					restore.With["path"] == "" || restore.With["path"] != last.With["path"] ||
					!strings.HasPrefix(last.Uses, "actions/cache/save@") || !strings.Contains(last.If, cacheWrite) ||
					!strings.Contains(last.If, "cache-hit != 'true'") || !strings.Contains(last.With["key"], "outputs.cache-primary-key") ||
					steps[len(steps)-2].Run == "" {
					t.Fatal("unexpected dependency cache policy")
				}
			}
			if tool, err := exec.LookPath("actionlint"); err == nil {
				cmd := exec.Command(tool, "-shellcheck=", "-pyflakes=", "-")
				cmd.Stdin = strings.NewReader(workflow)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("actionlint %v: %s", err, output)
				}
			}
		})
	}
	if len(files) != 0 {
		t.Fatal("missing recipes", files)
	}
}
