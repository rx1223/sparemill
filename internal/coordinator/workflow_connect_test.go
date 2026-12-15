package coordinator

import (
	"context"
	"encoding/base64"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestWorkflowReviewReadsOnlySelectedPrivateFile(t *testing.T) {
	_, c := newFixture(t)
	const file = ".github/workflows/build ci.yaml"
	const source = "on: [push, pull_request]\njobs:\n  build:\n    runs-on: 'ubuntu-24.04' # deps\n    steps:\n      - run: go test ./...\n"
	var requests []string
	var denyContents bool
	c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		const prefix = "/repos/owner/repo"
		p := strings.TrimPrefix(r.URL.Path, prefix)
		if r.Method != "GET" {
			t.Fatalf("unexpected repository write: %s", r.Method)
		}
		requests = append(requests, p)
		entry := WorkflowFile{ID: 8, Path: file, Name: "Build", State: "active"}
		switch p {
		case "":
			return queueReply(200, map[string]any{"private": true, "visibility": "private", "full_name": "owner/repo", "default_branch": "stable/v1"}), nil
		case "/actions/workflows":
			return queueReply(200, map[string]any{"total_count": 51, "workflows": []WorkflowFile{entry, {ID: 9, Path: "../secret.yml"}}}), nil
		case "/actions/workflows/8":
			return queueReply(200, entry), nil
		case "/contents/" + file:
			if r.URL.Query().Get("ref") != "stable/v1" {
				t.Fatal("missing branch pin")
			}
			if denyContents {
				return queueReply(403, map[string]string{"message": "no contents access"}), nil
			}
			return queueReply(200, map[string]any{"type": "file", "path": file, "encoding": "base64", "size": len(source), "content": base64.StdEncoding.EncodeToString([]byte(source))}), nil
		default:
			t.Fatalf("unexpected path %s", p)
			return nil, nil
		}
	})
	ctx := context.Background()
	list, err := c.WorkflowCatalog(ctx, 1)
	if err != nil || len(list.Files) != 1 || !list.More {
		t.Fatal(list, err)
	}
	view, err := c.WorkflowReview(ctx, 8, "")
	if err != nil || len(view.Jobs) != 1 || !strings.Contains(view.Notice, "PR") || !strings.Contains(view.EditURL, "stable%2Fv1/.github/workflows/build%20ci.yaml") {
		t.Fatal(view, err)
	}
	j := view.Jobs[0]
	if j.Key != "build" || j.Line != 4 || j.SourceArch != "x64" || j.Problem != "" || j.HostedFallback != "ubuntu-24.04" || !strings.HasSuffix(j.Replacement("sparemill-arm64"), "' # deps") {
		t.Fatal(j)
	}
	denyContents = true
	v, err := c.WorkflowReview(ctx, 8, "")
	if err == nil || v.ViewURL == "" || !strings.Contains(err.Error(), "Contents") {
		t.Fatal(v, err)
	}
	requests = nil
	v, err = c.WorkflowReview(ctx, 8, source)
	if err != nil || len(v.Jobs) != 1 || slices.Contains(requests, "/contents/"+file) {
		t.Fatalf("local paste requested remote contents: %v %v", requests, err)
	}
	c.settings.TrustedBranches = true
	v, err = c.WorkflowReview(ctx, 8, strings.Replace(source, "[push, pull_request]", "pull_request", 1))
	if err != nil || len(v.Jobs) != 1 || !strings.Contains(v.Jobs[0].Replacement("sparemill"), "head.repo.full_name") {
		t.Fatalf("trusted PR preview: %v %v", v, err)
	}
}

func TestWorkflowReviewLeavesComplexOrIncompatibleJobsForReview(t *testing.T) {
	for name, body := range map[string]string{
		"matrix":      "runs-on: ${{ matrix.os }}",
		"xcode":       "runs-on: macos-latest",
		"container":   "runs-on: ubuntu-latest\n    container: ubuntu",
		"sudo":        "runs-on: ubuntu-latest\n    steps:\n      - run: sudo apt-get update",
		"service":     "runs-on: ubuntu-latest\n    services:\n      db: {image: postgres}",
		"local":       "runs-on: local-ci-arm64",
		"default":     "runs-on: sparemill",
		"alias":       "runs-on: ubuntu-latest\n    steps: *hidden",
		"custom":      "runs-on: [self-hosted, gpu]",
		"custom-pool": "runs-on: sparemill-gpu",
		"reuse":       "uses: org/repo/.github/workflows/base.yml@v1",
	} {
		t.Run(name, func(t *testing.T) {
			jobs, _, err := previewWorkflow([]byte("on: push\nmeta: &hidden [{run: docker}]\njobs:\n  test:\n    "+body+"\n"), "main", false)
			if err != nil || len(jobs) != 1 || jobs[0].Problem == "" || jobs[0].Prefix != "" {
				t.Fatal(jobs, err)
			}
		})
	}
	for _, bad := range []string{"jobs: [", "jobs: {a: {}, a: {}}", "jobs: {}\n---\njobs: {}", "jobs:\n  a:\n    runs-on: ubuntu-latest\n    runs-on: windows-latest", "jobs: {}"} {
		if _, _, err := previewWorkflow([]byte(bad), "main", false); err == nil {
			t.Fatal("accepted invalid or ambiguous workflow")
		}
	}
}

func TestWorkflowReviewPreservesExplicitNativeArchitecture(t *testing.T) {
	for _, tc := range []struct {
		label, check, pin string
	}{
		{"ubuntu-latest", "echo GOARCH=amd64", ""},
		{"ubuntu-latest", "uname -m", ""},
		{"ubuntu-24.04-arm", "uname -m", "arm64"},
		{"ubuntu-24.04", `test "$(uname -m)" = x86_64`, "x64"},
		{"ubuntu-24.04", `[ "$(uname -m)" = "aarch64" ]`, "arm64"},
	} {
		source := "on: push\njobs:\n  test:\n    runs-on: " + tc.label + "\n    steps:\n      - run: |\n          " + tc.check
		jobs, _, err := previewWorkflow([]byte(source), "main", false)
		if err != nil || len(jobs) != 1 || jobs[0].Problem != "" || jobs[0].PinnedArch != tc.pin {
			t.Errorf("%s/%s: jobs=%+v err=%v", tc.label, tc.check, jobs, err)
		}
	}
}

func TestWorkflowReviewRequiresAnEligibleDefaultBranchTrigger(t *testing.T) {
	for event, want := range map[string]bool{
		"on: [push, workflow_call]":                         false,
		"on: pull_request":                                  false,
		"on: {push: {tags: ['v*']}}":                        false,
		"on: {push: {branches: [release]}}":                 false,
		"on: {push: {branches-ignore: [main]}}":             false,
		"filter: &f {branches: [other]}\non: {push: *f}":    false,
		"on: {push: {branches: ['**', '!main']}}":           false,
		"on: {push: {branches: [main]}}":                    true,
		"on: {push: {branches-ignore: [release]}}":          true,
		"on: {push: {tags: ['v*']}, workflow_dispatch: {}}": true,
	} {
		jobs, _, err := previewWorkflow([]byte(event+"\njobs:\n  test:\n    runs-on: ubuntu-latest\n"), "main", false)
		if err != nil || len(jobs) != 1 || (jobs[0].Prefix != "") != want {
			t.Errorf("trigger %q: jobs=%v, err=%v", event, jobs, err)
		}
	}
}

func TestTrustedWorkflowPreviewTriggers(t *testing.T) {
	for event, want := range map[string]bool{
		"on: pull_request":                               true,
		"on: [pull_request, pull_request_target]":        true,
		"on: {pull_request: {branches: [main]}}":         true,
		"on: {pull_request: {branches: [release]}}":      false,
		"on: {pull_request: {branches-ignore: [main]}}":  false,
		"on: pull_request_target":                        false,
		"on: [pull_request, workflow_call]":              false,
		"on: {push: {branches: ['feature/**']}}":         true,
		"on: {push: {tags: ['v*']}}":                     false,
		"on: {push: {tags: ['v*']}, pull_request: {}}":   true,
		"on: workflow_dispatch":                          true,
		"filter: &f {branches: [other]}\non: {push: *f}": false,
	} {
		jobs, notice, err := previewWorkflow([]byte(event+"\njobs:\n  test:\n    runs-on: ubuntu-latest\n"), "main", true)
		if err != nil || len(jobs) != 1 || (jobs[0].Replacement("sparemill") != "") != want || notice == "" {
			t.Errorf("trigger %q: jobs=%v, notice=%q, err=%v", event, jobs, notice, err)
		}
	}
}

func TestTrustedWorkflowPreviewGuardsHostedFallback(t *testing.T) {
	for _, quote := range []string{"", "'", "\""} {
		line := "    runs-on: " + quote + "ubuntu-24.04" + quote + " # keep"
		source := "on: [push, workflow_dispatch, pull_request, pull_request_target]\njobs:\n  test:\n" + line + "\n"
		jobs, _, err := previewWorkflow([]byte(source), "main", true)
		if err != nil || len(jobs) != 1 {
			t.Fatal(jobs, err)
		}
		replacement := jobs[0].Replacement("sparemill-arm64")
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(strings.Replace(source, line, replacement, 1)), &doc); err != nil {
			t.Fatal(err)
		}
		value := yamlValue(field(field(doc.Content[0], "jobs"), "test"), "runs-on")
		if !strings.HasSuffix(replacement, quote+" # keep") || strings.Contains(value, "pull_request_target") || strings.Contains(value, "author_association") {
			t.Fatal(replacement)
		}
		for _, guard := range []string{
			"github.event.sender.type == 'User'", "github.ref_type == 'branch'", "!github.event.deleted",
			"github.event_name == 'pull_request'", "github.event.pull_request.head.repo.full_name == github.repository",
			"github.base_ref == github.event.repository.default_branch", "github.event.pull_request.user.type == 'User'",
			"&& 'sparemill-arm64' || 'ubuntu-24.04' }}",
		} {
			if !strings.Contains(value, guard) {
				t.Errorf("missing %q in %q", guard, value)
			}
		}
	}
}

func TestCopyableRoutingPreservesHostedJobsAndYAMLQuotes(t *testing.T) {
	for _, quote := range []string{"", "'", "\""} {
		line := "    runs-on: " + quote + "ubuntu-latest" + quote + " # keep"
		for _, trigger := range []string{"on: [push, pull_request, pull_request_target]", "on: workflow_dispatch", "on: {push: {branches: [main]}}"} {
			source := trigger + "\njobs:\n  test:\n" + line + "\n"
			jobs, _, err := previewWorkflow([]byte(source), "main", false)
			if err != nil || len(jobs) != 1 {
				t.Fatal(jobs, err)
			}
			replacement := jobs[0].Replacement("sparemill")
			expected := "${{ (github.event_name == 'push' || github.event_name == 'workflow_dispatch') && github.ref == format('refs/heads/{0}', github.event.repository.default_branch) && 'sparemill' || 'ubuntu-latest' }}"
			if strings.Contains(trigger, "branches: [main]") {
				expected = "sparemill"
			}
			var doc yaml.Node
			err = yaml.Unmarshal([]byte(strings.Replace(source, line, replacement, 1)), &doc)
			if err != nil || !strings.HasSuffix(replacement, quote+" # keep") || yamlValue(field(field(doc.Content[0], "jobs"), "test"), "runs-on") != expected {
				t.Fatal(trigger, replacement, err)
			}
		}
	}
}
