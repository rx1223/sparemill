package coordinator

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

type WorkflowJobPreview struct {
	Key, Name, Before, Problem, SourceArch, PinnedArch string
	Line                                               int
	// The original line is split only around its literal runs-on value.
	Prefix, Suffix string
	// HostedFallback is set when some triggers should stay on the original runner.
	HostedFallback  string
	trustedBranches bool
	useHosted       bool
}

// Event fields can narrow the jobs requesting a pool. The Coordinator still
// checks the run, actor permissions and branch/PR identity before adding capacity.
// A private repository's webhook can classify a writer as CONTRIBUTOR.
// author_association is not a substitute for the collaborator permission API.
const defaultRoute = "(github.event_name == 'push' || github.event_name == 'workflow_dispatch') && github.ref == format('refs/heads/{0}', github.event.repository.default_branch)"
const trustedRoute = "github.event.sender.type == 'User' && (" +
	"((github.event_name == 'push' || github.event_name == 'workflow_dispatch') && github.ref_type == 'branch' && !github.event.deleted) || " +
	"(github.event_name == 'pull_request' && github.event.pull_request.head.repo.full_name == github.repository && " +
	"github.base_ref == github.event.repository.default_branch && github.event.pull_request.user.type == 'User'))"

// Routing reports the behavior of the suggested runs-on line. A route job
// must be wired separately, even when Smart Fallback is enabled on the repo.
func (j WorkflowJobPreview) Routing(label string) string {
	switch {
	case j.Problem != "" || j.Prefix == "" || label == "":
		return "manual"
	case j.useHosted && label == "sparemill" && j.PinnedArch == "":
		return "variable"
	case j.HostedFallback != "" && j.HostedFallback != "sparemill":
		return "conditional"
	default:
		return "local"
	}
}

func (j WorkflowJobPreview) Replacement(label string) string {
	if j.Problem != "" || j.Prefix == "" {
		return ""
	}
	value := label
	selected := "'" + label + "'"
	if j.Routing(label) == "variable" {
		value = "${{ " + hostedChoice + " }}"
		selected = "(" + hostedChoice + ")"
	}
	if j.HostedFallback != "" {
		route := defaultRoute
		if j.trustedBranches {
			route = trustedRoute
		}
		value = "${{ " + route + " && " + selected + " || '" + j.HostedFallback + "' }}"
	}
	if strings.HasSuffix(j.Prefix, "'") {
		value = strings.ReplaceAll(value, "'", "''")
	}
	return j.Prefix + value + j.Suffix
}

func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func yamlValue(n *yaml.Node, key string) string {
	v := field(n, key)
	if v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

var (
	runnerLiteral = regexp.MustCompile(`^([ ]*runs-on:[ \t]*)(['"]?)([a-zA-Z0-9_.-]+)(['"]?)([ \t]*(?:#.*)?)$`)
	ubuntuHost    = regexp.MustCompile(`^ubuntu-(latest|[0-9]{2}\.[0-9]{2})(-arm)?$`)
	specialTool   = regexp.MustCompile(`(?i)(?:^|[;&|(\s])(?:/usr/bin/)?(sudo|docker(?:-compose)?|xcodebuild|xcrun)(?:\s|$)`)
	nativeCheck   = regexp.MustCompile(`^(?:test|\[|\[\[)[ \t]+"?\$\(uname[ \t]+-m\)"?[ \t]+={1,2}[ \t]+["']?(x86_64|aarch64|arm64)["']?(?:[ \t]+\]{1,2})?(?:[ \t]+#.*)?$`)
)

func previewWorkflow(data []byte, branch string, trustedBranches bool) ([]WorkflowJobPreview, string, error) {
	return previewWithOptions(data, branch, Settings{TrustedBranches: trustedBranches})
}

func previewWithOptions(data []byte, branch string, policy Settings) ([]WorkflowJobPreview, string, error) {
	trustedBranches := policy.TrustedBranches
	if len(data) == 0 || len(data) > MaxWorkflowBytes {
		return nil, "", errors.New("工作流应在 1 字节到 256 KiB 之间")
	}
	var doc, extra yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(&extra) != io.EOF {
		return nil, "", errors.New("请检查 YAML 语法，每次选择一份工作流文件")
	}
	root := doc.Content[0]
	if duplicateKeys(root) {
		return nil, "", errors.New("工作流包含重复的 YAML 配置项，请先在 GitHub 修正")
	}
	jobs := field(root, "jobs")
	if jobs == nil || jobs.Kind != yaml.MappingNode || len(jobs.Content) == 0 {
		return nil, "", errors.New("未找到 jobs 配置，请检查工作流内容")
	}
	lines := strings.Split(string(data), "\n")
	seen := map[string]bool{}
	var result []WorkflowJobPreview
	for i := 0; i < len(jobs.Content); i += 2 {
		key, job := jobs.Content[i], jobs.Content[i+1]
		if key.Kind != yaml.ScalarNode || seen[key.Value] {
			return nil, "", errors.New("工作流包含重复或无效的 job 名称")
		}
		seen[key.Value] = true
		p := WorkflowJobPreview{Key: key.Value, Name: yamlValue(job, "name"), trustedBranches: trustedBranches, useHosted: policy.HostedFallback}
		p.Problem = jobCompatibility(job, policy.Docker)
		r := field(job, "runs-on")
		if p.Problem == "" {
			if r == nil || r.Kind != yaml.ScalarNode || r.Line < 1 || r.Line > len(lines) {
				p.Problem = "此任务使用多标签、复用或动态配置，请在 GitHub 核对。"
			} else {
				line := strings.TrimSuffix(lines[r.Line-1], "\r")
				m := runnerLiteral.FindStringSubmatch(line)
				_, usesPool := parsePoolLabel(r.Value)
				switch {
				case len(m) == 0 || m[2] != m[4] || m[3] != r.Value:
					p.Problem = "运行环境由表达式、引用或多行配置决定，请在 GitHub 核对。"
				case r.Value == "sparemill" && p.useHosted:
					p.PinnedArch, p.Problem = previewPinnedArch(job, "")
					if p.PinnedArch == "" && p.Problem == "" {
						p.Before, p.Line, p.Prefix, p.Suffix = line, r.Line, m[1]+m[2], m[4]+m[5]
						p.HostedFallback = r.Value
					} else {
						p.Problem = "此任务已使用余力的仓库默认架构。"
					}
				case r.Value == "sparemill":
					p.Problem = "此任务已使用余力的仓库默认架构。"
				case usesPool:
					p.Problem = "此任务已使用余力设备池：" + r.Value
				case !ubuntuHost.MatchString(r.Value):
					p.Problem = "该任务使用 " + r.Value + "，需要人工核对系统与工具要求。余力提供 Ubuntu 24.04。"
				default:
					p.Before, p.Line, p.Prefix, p.Suffix = line, r.Line, m[1]+m[2], m[4]+m[5]
					p.HostedFallback = r.Value
					p.SourceArch = "x64"
					if strings.HasSuffix(r.Value, "-arm") {
						p.SourceArch, p.PinnedArch = "arm64", "arm64"
					}
					p.PinnedArch, p.Problem = previewPinnedArch(job, p.PinnedArch)
				}
			}
		}
		result = append(result, p)
	}
	on := field(root, "on")
	supported, reusable := false, false
	check := func(e string) {
		switch e {
		case "workflow_dispatch":
			supported = true
		case "push":
			push := field(on, "push")
			if on.Kind != yaml.MappingNode || allowsDefaultBranch(push, branch) || trustedBranches && allowsBranchPush(push) {
				supported = true
			}
		case "pull_request":
			if trustedBranches && (on.Kind != yaml.MappingNode || allowsDefaultBranch(field(on, e), branch)) {
				supported = true
			}
		case "workflow_call":
			reusable = true
		}
	}
	if on != nil {
		switch on.Kind {
		case yaml.ScalarNode:
			check(on.Value)
		case yaml.MappingNode:
			for i := 0; i < len(on.Content); i += 2 {
				check(on.Content[i].Value)
			}
		case yaml.SequenceNode:
			for _, e := range on.Content {
				check(e.Value)
			}
		}
	}
	if reusable || !supported {
		for i := range result {
			if result[i].Problem == "" {
				result[i].Problem = "请先调整工作流的触发配置，再预览标签修改。"
				result[i].Prefix, result[i].Suffix = "", ""
			}
		}
		if reusable {
			return result, "这是可复用工作流，请先核对调用方的触发事件、来源和分支。", nil
		}
		if trustedBranches {
			return result, "未找到可用的分支推送、手动运行或以默认分支为目标的 PR。请检查触发配置。", nil
		}
		return result, "在当前触发配置下，无法确认同仓默认分支可通过 push 或 workflow_dispatch 运行。请检查分支、标签和触发事件。", nil
	}
	push := field(on, "push")
	branches := field(push, "branches")
	defaultOnly := on.Kind == yaml.MappingNode && len(on.Content) == 2 && push != nil &&
		field(push, "tags") == nil && field(push, "tags-ignore") == nil && branches != nil &&
		branches.Kind == yaml.SequenceNode && len(branches.Content) == 1 && branches.Content[0].Value == branch
	if !defaultOnly {
		if trustedBranches {
			return result, "建议行允许分支推送、手动运行和同仓成员向默认分支提交的 PR。Fork、标签和其他事件保留原环境。Coordinator 还会核验写权限，非默认分支推送和手动运行需有 Contents 读取权限。", nil
		}
		return result, "建议行会将默认分支的 push 和手动运行交给余力，其他分支、标签和 PR 继续使用原运行环境。", nil
	}
	for i := range result {
		result[i].HostedFallback = ""
	}
	return result, "", nil
}

// Preserve explicit native-machine assertions encountered in common Linux jobs.
// Build targets, filenames and environment variables can describe cross compilation.
func previewPinnedArch(job *yaml.Node, arch string) (string, string) {
	steps := field(job, "steps")
	if steps != nil {
		for _, step := range steps.Content {
			for _, line := range strings.Split(yamlValue(step, "run"), "\n") {
				m := nativeCheck.FindStringSubmatch(strings.TrimSpace(line))
				if m == nil {
					continue
				}
				native := "arm64"
				if m[1] == "x86_64" {
					native = "x64"
				}
				if arch != "" && native != arch {
					return "", "这个 job 包含不同的架构要求，请核对运行环境和步骤。"
				}
				arch = native
			}
		}
	}
	return arch, ""
}

// A push with only tag filters never runs on branches.
func allowsBranchPush(push *yaml.Node) bool {
	return push != nil && !hasReference(push) && field(push, "<<") == nil &&
		(field(push, "branches") != nil || field(push, "branches-ignore") != nil ||
			field(push, "tags") == nil && field(push, "tags-ignore") == nil)
}

// Exact branch rules can be checked locally. Patterns other than the common
// catch-all need human review before suggesting a new target.
func allowsDefaultBranch(push *yaml.Node, branch string) bool {
	if push == nil || hasReference(push) || field(push, "<<") != nil {
		return false
	}
	allow, deny := field(push, "branches"), field(push, "branches-ignore")
	if allow == nil && deny == nil {
		return field(push, "tags") == nil && field(push, "tags-ignore") == nil
	}
	rules := allow
	matches := false
	if rules == nil {
		rules = deny
		matches = true
	}
	nodes := rules.Content
	if rules.Kind == yaml.ScalarNode {
		nodes = []*yaml.Node{rules}
	}
	for _, n := range nodes {
		pattern := strings.TrimPrefix(n.Value, "!")
		if pattern == "**" || pattern == branch {
			matches = allow != nil && pattern == n.Value
		} else if strings.ContainsAny(pattern, "*?[]+\\") {
			return false
		}
	}
	return matches
}

func duplicateKeys(n *yaml.Node) bool {
	if n.Kind == yaml.MappingNode {
		keys := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i].Value
			if keys[key] {
				return true
			}
			keys[key] = true
		}
	}
	for _, child := range n.Content {
		if duplicateKeys(child) {
			return true
		}
	}
	return false
}

func hasReference(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, child := range n.Content {
		if hasReference(child) {
			return true
		}
	}
	return false
}

func jobCompatibility(job *yaml.Node, docker bool) string {
	if field(job, "uses") != nil {
		return "此 job 调用可复用工作流，请在被调用工作流中检查 runs-on。"
	}
	if field(job, "container") != nil || field(job, "services") != nil {
		return "请人工核对容器和服务容器。余力仅提供可选的无根 Docker 构建环境。"
	}
	if job.Kind != yaml.MappingNode || field(job, "<<") != nil || hasReference(job) {
		return "这个 job 通过 YAML 引用继承配置，请在 GitHub 核对。"
	}
	steps := field(job, "steps")
	if steps != nil {
		for _, s := range steps.Content {
			uses := strings.ToLower(yamlValue(s, "uses"))
			if strings.HasPrefix(uses, "docker://") || !docker && strings.HasPrefix(uses, "docker/") {
				return "请先启用无根 Docker 并核对步骤所需的权限。"
			}
			for _, line := range strings.Split(yamlValue(s, "run"), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "#") {
					continue
				}
				for _, m := range specialTool.FindAllStringSubmatch(line, -1) {
					if docker && strings.EqualFold(m[1], "docker") {
						continue
					}
					return "步骤中出现 " + m[1] + "，请核对依赖后再迁移。余力来宾使用无 sudo 权限的 Linux 账号。"
				}
			}
		}
	}
	return ""
}
