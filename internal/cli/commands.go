// Package cli provides the command line used by local operators and agents.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rx1223/sparemill/.github/workflows"
	"github.com/rx1223/sparemill/internal/guides"
)

// ErrReported indicates that the machine-readable error is already on stdout.
var ErrReported = errors.New("command failed")

func Help(role string, english bool) string {
	common := "  status\n  connection pause|resume|switch|disconnect --id ID\n  skills show | prompts | install --dir DIR\n  service stop\n"
	commands := "  diagnostics\n  pair --url URL --name NAME --code-stdin [--add]\n  reserve --cpu N --memory 8GiB [--only-on-ac=true|false] [--idle-only=true|false] [--smart-sharing=true|false] [--max-runners 1-4] [--warm-pool 0-4] [--schedule off|daily@HH:MM-HH:MM|weekdays@HH:MM-HH:MM]\n  start | pause [--for 1h | --until tomorrow|RFC3339]\n"
	if role == "coordinator" {
		commands = `  github connect (--personal | --org ORGANIZATION) [--workflow-read] [--variables-write] [--smart-fallback-permissions]
  github connect --repo OWNER/REPO [--workflow-read]
  github cancel
  github inspect --identifier APP_OR_CLIENT_ID --pem-stdin
  github import --identifier APP_OR_CLIENT_ID [--installation-id INSTALLATION_ID] --pem-stdin
  github replace-key --id GITHUB_ID --pem-stdin
  github secure-key --id GITHUB_ID
  github pause|resume|verify|reauthorize|disconnect --id GITHUB_ID
  connection available --id GITHUB_ID
  connection add --from GITHUB_ID --repo OWNER/NEW [--repo OWNER/OTHER ...] [--pool POOL_ID|all|none]
  connection add --repo OWNER/NEW --token-stdin [--pool POOL_ID|all|none]
  pool create --name NAME [--device DEVICE_ID ...]
  pool update --id POOL_ID --name NAME (--device DEVICE_ID ... | --empty)
  pool assign --repo OWNER/REPO --pool POOL_ID|all|none
  pool delete --id POOL_ID
  configure --smart-scheduling=true|false
  configure --repo OWNER/REPO --cpu N --memory 3GiB [--auth app|pat] [--token-stdin] [--default-arch auto|arm64|x64] [--auto-retry-runner-loss=true|false] [--trusted-branches=true|false] [--docker=true|false] [--hosted-fallback=true|false] [--smart-fallback=true|false] [--smart-scheduling=true|false] [--scheduling-min-cpus N]
  queue | devices | revoke --id DEVICE_ID
  invite [--count N | --recipient NAME ...] | invites
  invite-reissue --id INVITE_ID | invite-revoke --id INVITE_ID
  jobs [--csv]
  smoke run [--arch auto|arm64|x64] [--wait] [--timeout 15m]
  smoke status [--check-id ID] [--wait] [--timeout 15m]
  smoke template
  cache
`
	}
	intro := "不带命令打开本机面板。--no-browser 可在前台运行服务，--version 显示版本。使用 status 查看连接 ID。"
	if english {
		intro = "Run without a command to open the local panel. Use --no-browser to run in the foreground or --version to show the version. Use status to see connection IDs."
	}
	if role == "coordinator" {
		if english {
			intro += "\nUse --pem-stdin with a pipe or file redirection (UTF-8, 32 KiB max). The private key grants access to all installations of its App."
			intro += "\nUse --trusted-branches=true only if you trust everyone with write access. Same-repository PRs into the default branch can run before review. Pushes and manual runs on other branches also need Contents read access."
			intro += "\nUse --smart-fallback-permissions for a new GitHub App. Smart Fallback needs Commit statuses read/write and Contents read. After --smart-fallback=true, merge smart_fallback_yaml from status --json into the workflow. Routing and hosted tests can consume paid minutes."
			intro += "\nEnable --smart-scheduling for automatic device selection and sizing of new VMs. The default minimum is --cpu. Lower it only for compatible jobs with --scheduling-min-cpus N (0 resets it). Explicit sizes stay fixed. Before connecting a repository, use configure --smart-scheduling=true alone to enable it for the first repository only."
		} else {
			intro += "\n使用 --pem-stdin 从管道或文件重定向读取 UTF-8 私钥（最大 32 KiB）。私钥可用于此 App 的全部安装。"
			intro += "\n仅在信任所有有写权限的人时开启 --trusted-branches=true。同仓且目标为默认分支的 PR 在审核前即可运行。其他分支的推送和手动运行还需 Contents 只读权限。"
			intro += "\n新建 GitHub App 时可加 --smart-fallback-permissions。智能兜底需要 Commit statuses 读写和 Contents 只读权限。使用 --smart-fallback=true 后，将 status --json 中的 smart_fallback_yaml 合并到工作流。路由和托管测试都可能消耗付费分钟。"
			intro += "\n用 --smart-scheduling 为新任务选择设备和 VM 规格。最低 vCPU 默认跟随 --cpu。仅当任务可用更少的 CPU 运行时，才用 --scheduling-min-cpus N 调低下限（0 表示恢复默认）。明确指定的规格保持不变。尚未连接仓库时，可单独运行 configure --smart-scheduling=true，仅为第一个仓库预设智能调度。"
		}
	}
	if role == "runner" {
		if english {
			intro += "\n--warm-pool defaults to 0 (off). All teams can still clone a stopped template on demand. The template uses only disk space.\nEach prewarmed VM reserves one slot, 2 vCPUs and 3 GiB plus 512 MiB of overhead within your sharing limits."
		} else {
			intro += "\n--warm-pool 默认为 0（关闭）。各团队仍可按需克隆关机模板，模板只占磁盘。\n每台预热虚拟机占用 1 个并发名额、2 vCPU 和 3 GiB 内存，另有 512 MiB 开销，均计入共享上限。"
		}
	}
	return "sparemill-" + role + " [--data-dir DIR] [COMMAND] [--json]\n\n" + intro + "\n" + common + commands
}

type operation struct {
	path    string
	body    object
	wait    time.Duration
	offline string
	dir     string
}

func memoryMiB(value string) (int, error) {
	unit := 1.0
	switch {
	case strings.HasSuffix(value, "GiB"):
		unit, value = 1024, strings.TrimSuffix(value, "GiB")
	case strings.HasSuffix(value, "MiB"):
		value = strings.TrimSuffix(value, "MiB")
	default:
		return 0, errors.New("内存需带 MiB 或 GiB 单位，例如 512MiB 或 1.5GiB")
	}
	n, err := strconv.ParseFloat(value, 64)
	m := n * unit
	if err != nil || math.IsNaN(m) || m < 0 || m > math.MaxInt32 || m != math.Trunc(m) {
		return 0, errors.New("内存必须能换算为非负整数 MiB")
	}
	return int(m), nil
}

func readCredential(in io.Reader, limit int) (string, error) {
	if file, ok := in.(*os.File); ok {
		if info, err := file.Stat(); err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return "", errors.New("请从本机凭据工具通过管道提供凭据，或在面板中输入")
		}
	}
	b, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
	if err != nil || len(b) > limit || !utf8.Valid(b) {
		return "", errors.New("无法读取标准输入中的凭据或凭据过长")
	}
	return string(b), nil
}

func secret(in io.Reader) (string, error) {
	value, err := readCredential(in, 8192)
	if err != nil {
		return "", err
	}
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("请通过标准输入提供一行非空凭据")
	}
	return value, nil
}

var appIdentifier = regexp.MustCompile(`^([1-9][0-9]{0,18}|[A-Za-z][A-Za-z0-9._-]{1,99})$`)

// The wire format joins repositories with newlines and device IDs with commas.
// Keep each flag scoped to exactly one item.
func singleItem(value string) bool {
	return strings.TrimSpace(value) == value && len(strings.Fields(value)) == 1 && !strings.Contains(value, ",")
}

func parse(role string, args []string, in io.Reader) (operation, error) {
	var op operation
	if len(args) == 0 {
		return op, errors.New("缺少命令")
	}
	name, args := args[0], args[1:]
	switch name {
	case "skills", "smoke", "service", "connection", "pool", "github":
		if len(args) == 0 {
			return op, errors.New("缺少子命令，请查看 --help")
		}
		name, args = name+" "+args[0], args[1:]
	}
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	// Flag's default errors repeat the supplied value. Treat all arguments as private.
	f.SetOutput(io.Discard)
	read := func() error {
		if err := f.Parse(args); err != nil || f.NArg() != 0 {
			return errors.New("命令参数无效，请查看 --help")
		}
		return nil
	}
	requiredRole := role
	switch name {
	case "pair", "reserve", "start", "pause", "diagnostics":
		requiredRole = "runner"
	case "github connect", "github cancel", "github pause", "github resume", "github verify", "github reauthorize", "github disconnect",
		"github inspect", "github import", "github replace-key", "github secure-key",
		"pool create", "pool update", "pool assign", "pool delete",
		"connection available", "connection add", "queue", "jobs", "cache", "devices", "invite", "invites", "invite-revoke", "invite-reissue", "revoke", "configure", "smoke status", "smoke run", "smoke template":
		requiredRole = "coordinator"
	}
	if role != requiredRole {
		return op, errors.New("此角色不支持该命令，请查看 --help")
	}
	op.path = name
	switch name {
	case "status", "devices", "invites", "queue", "diagnostics", "cache":
	case "jobs":
		csv := f.Bool("csv", false, "")
		if err := read(); err != nil {
			return op, err
		}
		if *csv {
			op.path = "jobs?format=csv"
		}
		return op, nil
	case "invite":
		count := f.Int("count", 1, "")
		var recipients []string
		f.Func("recipient", "", func(value string) error {
			value = strings.TrimSpace(value)
			if value == "" {
				return errors.New("empty recipient")
			}
			recipients = append(recipients, value)
			return nil
		})
		if err := read(); err != nil {
			return op, err
		}
		op.body = object{}
		if *count < 1 || *count > 50 || len(recipients) > 50 || len(recipients) > 0 && f.NFlag() > 1 {
			return op, errors.New("请用 --count 选择 1–50 份邀请，或逐一填写 --recipient")
		}
		if len(recipients) > 0 {
			op.body["recipients"] = recipients
		} else if *count > 1 {
			op.body["count"] = *count
		}
		return op, nil
	case "start":
		op.body = object{}
	case "pause":
		duration, until := f.String("for", "", ""), f.String("until", "", "")
		if err := read(); err != nil {
			return op, err
		}
		op.body = object{}
		if f.NFlag() > 1 {
			return op, errors.New("请选择 --for 或 --until 其中一项")
		}
		if f.NFlag() == 1 {
			switch {
			case *duration != "":
				if d, err := time.ParseDuration(*duration); err != nil || d <= 0 {
					return op, errors.New("--for 需为正时长，例如 1h")
				}
				op.body["for"] = *duration
			case *until != "":
				if _, err := time.Parse(time.RFC3339, *until); *until != "tomorrow" && err != nil {
					return op, errors.New("--until 需为 tomorrow 或带时区的 RFC3339 时间")
				}
				op.body["until"] = *until
			default:
				return op, errors.New("请填写暂停时长或恢复时间")
			}
		}
		return op, nil
	case "service stop":
		op.path, op.body = "quit", object{}
	case "github connect":
		personal := f.Bool("personal", false, "")
		org := f.String("org", "", "")
		repo := f.String("repo", "", "")
		preview := f.Bool("workflow-read", false, "")
		variables := f.Bool("variables-write", false, "")
		smartPermissions := f.Bool("smart-fallback-permissions", false, "")
		if err := read(); err != nil {
			return op, err
		}
		op.path, op.body = "github-connect", object{"workflow_read": *preview}
		switch {
		case *personal && *org == "" && *repo == "":
			op.body["account_type"] = "personal"
		case !*personal && singleItem(*org) && !strings.Contains(*org, "/") && *repo == "":
			op.body["account_type"], op.body["organization"] = "organization", *org
		case !*variables && !*smartPermissions && !*personal && *org == "" && singleItem(*repo):
			op.body["repository"] = *repo
		default:
			return op, errors.New("命令参数无效，请查看 --help")
		}
		if *smartPermissions {
			op.body["smart_fallback_permissions"] = true
		}
		if *variables {
			op.body["variables_write"] = true
		}
		return op, nil
	case "github cancel":
		op.path, op.body = "github-cancel", object{}
	case "github inspect", "github import", "github replace-key", "github secure-key":
		field := "id"
		if name == "github inspect" || name == "github import" {
			field = "identifier"
		}
		id := f.String(field, "", "")
		var installation string
		if name == "github import" {
			f.Func("installation-id", "", func(value string) error {
				n, err := strconv.ParseInt(value, 10, 64)
				if err != nil || n < 1 || strconv.FormatInt(n, 10) != value {
					return errors.New("invalid installation")
				}
				installation = value
				return nil
			})
		}
		var stdin bool
		if name != "github secure-key" {
			f.BoolVar(&stdin, "pem-stdin", false, "")
		}
		if err := read(); err != nil {
			return op, err
		}
		if !singleItem(*id) || (field == "identifier" && !appIdentifier.MatchString(*id)) {
			return op, errors.New("命令参数无效，请查看 --help")
		}
		op.path, op.body = strings.Replace(name, " ", "-", 1), object{field: *id}
		if installation != "" {
			op.body["installation_id"] = installation
		}
		if name == "github secure-key" {
			return op, nil
		}
		if !stdin {
			return op, errors.New("命令参数无效，请查看 --help")
		}
		pem, err := readCredential(in, 32<<10)
		if err != nil {
			return op, err
		}
		if strings.TrimSpace(pem) == "" || strings.ContainsRune(pem, 0) {
			return op, errors.New("无法读取标准输入中的凭据或凭据过长")
		}
		op.body["pem"] = pem
		return op, nil
	case "pool create", "pool update":
		var id string
		var empty bool
		if name == "pool update" {
			f.StringVar(&id, "id", "", "")
			f.BoolVar(&empty, "empty", false, "")
		}
		poolName := f.String("name", "", "")
		var devices []string
		f.Func("device", "", func(value string) error {
			if !singleItem(value) {
				return errors.New("invalid device")
			}
			devices = append(devices, value)
			return nil
		})
		if err := read(); err != nil {
			return op, err
		}
		// Updating a pool replaces its full membership. Require an explicit
		// --empty to avoid accidentally removing every device on rename.
		if strings.TrimSpace(*poolName) == "" || name == "pool update" && (!singleItem(id) || empty != (len(devices) == 0)) {
			return op, errors.New("命令参数无效，请查看 --help")
		}
		op.path, op.body = "pool-save", object{"name": *poolName, "devices": strings.Join(devices, ",")}
		if name == "pool update" {
			op.body["id"] = id
		}
		return op, nil
	case "pool assign":
		repo, pool := f.String("repo", "", ""), f.String("pool", "", "")
		if err := read(); err != nil {
			return op, err
		}
		if !singleItem(*repo) || !singleItem(*pool) {
			return op, errors.New("命令参数无效，请查看 --help")
		}
		op.path, op.body = "pool-assign", object{"id": *repo, "pool_id": *pool}
		return op, nil
	case "connection add":
		var repos []string
		f.Func("repo", "", func(value string) error {
			if !singleItem(value) {
				return errors.New("invalid repository")
			}
			repos = append(repos, value)
			return nil
		})
		from := f.String("from", "", "")
		pool := f.String("pool", "", "")
		stdin := f.Bool("token-stdin", false, "")
		if err := read(); err != nil {
			return op, err
		}
		if len(repos) == 0 || (*stdin && (len(repos) != 1 || *from != "")) || (!*stdin && !singleItem(*from)) || (*pool != "" && !singleItem(*pool)) {
			return op, errors.New("命令参数无效，请查看 --help")
		}
		op.path = "connection-add"
		if *stdin {
			token, err := secret(in)
			if err != nil {
				return op, err
			}
			op.body = object{"auth_mode": "pat", "repository": repos[0], "token": token}
		} else {
			op.body = object{"auth_mode": "app", "id": *from, "repositories": strings.Join(repos, "\n")}
		}
		if *pool != "" {
			op.body["pool_id"] = *pool
		}
		return op, nil
	case "connection pause", "connection resume", "connection switch", "connection disconnect", "connection available",
		"github pause", "github resume", "github verify", "github reauthorize", "github disconnect",
		"pool delete", "revoke", "invite-revoke", "invite-reissue":
		id := f.String("id", "", "")
		if err := read(); err != nil {
			return op, err
		}
		if strings.TrimSpace(*id) == "" {
			return op, errors.New("需指定 --id")
		}
		op.body = object{"id": *id}
		if name == "pool delete" {
			op.path = "pool-delete"
		}
		if action, ok := strings.CutPrefix(name, "github "); ok {
			op.path, op.body["action"] = "github-connection", action
		}
		if action, ok := strings.CutPrefix(name, "connection "); ok {
			if action == "available" {
				op.path = "app-repositories"
			} else {
				op.path = "connection"
				op.body["action"] = action
			}
		}
		return op, nil
	case "configure", "reserve":
		cpu := f.Int("cpu", -1, "")
		memory := f.String("memory", "", "")
		var repo, defaultArch, authMode string
		var fromStdin bool
		var onlyOnAC, idleOnly, smartSharing, autoRetry, trustedBranches, docker, hosted, smart bool
		var smartScheduling bool
		var maxRunners, warmPool, schedulingMinCPUs int
		var schedule string
		if name == "configure" {
			f.StringVar(&repo, "repo", "", "")
			f.StringVar(&authMode, "auth", "", "")
			f.StringVar(&defaultArch, "default-arch", "", "")
			f.BoolVar(&fromStdin, "token-stdin", false, "")
			f.BoolVar(&autoRetry, "auto-retry-runner-loss", false, "")
			f.BoolVar(&trustedBranches, "trusted-branches", false, "")
			f.BoolVar(&docker, "docker", false, "")
			f.BoolVar(&hosted, "hosted-fallback", false, "")
			f.BoolVar(&smart, "smart-fallback", false, "")
			f.BoolVar(&smartScheduling, "smart-scheduling", false, "")
			f.IntVar(&schedulingMinCPUs, "scheduling-min-cpus", 0, "")
		} else {
			f.BoolVar(&onlyOnAC, "only-on-ac", false, "")
			f.BoolVar(&idleOnly, "idle-only", false, "")
			f.BoolVar(&smartSharing, "smart-sharing", false, "")
			f.IntVar(&maxRunners, "max-runners", 1, "")
			f.IntVar(&warmPool, "warm-pool", 0, "")
			f.StringVar(&schedule, "schedule", "", "")
		}
		if err := read(); err != nil {
			return op, err
		}
		if name == "configure" && f.NFlag() == 1 {
			var only string
			f.Visit(func(option *flag.Flag) { only = option.Name })
			if only == "smart-scheduling" {
				op.body = object{"smart_scheduling": smartScheduling}
				return op, nil
			}
		}
		if name == "reserve" && (maxRunners < 1 || maxRunners > 4) {
			return op, errors.New("并发任务数须为 1 到 4 之间的整数")
		}
		mem, err := memoryMiB(*memory)
		if err != nil {
			return op, err
		}
		if *cpu < 0 {
			return op, errors.New("需指定非负的 --cpu")
		}
		op.body = object{"cpu": *cpu, "memory_mib": mem}
		if name == "configure" {
			if defaultArch != "" && defaultArch != "auto" && defaultArch != "x64" && defaultArch != "arm64" {
				return op, errors.New("--default-arch 仅支持 auto、arm64 或 x64")
			}
			if repo == "" || *cpu < 1 || mem < 1024 {
				return op, errors.New("请指定 --repo、至少 1 个 CPU 和 1024MiB 内存")
			}
			if schedulingMinCPUs < 0 || schedulingMinCPUs > *cpu {
				return op, errors.New("智能调度的最低 vCPU 必须介于 0 和仓库默认 vCPU 之间")
			}
			op.body = object{"repository": repo, "cpus": *cpu, "memory_mib": mem}
			if defaultArch != "" {
				op.body["default_arch"] = defaultArch
			}
			if authMode != "" {
				if authMode != "app" && authMode != "pat" || authMode == "app" && fromStdin {
					return op, errors.New("Use --auth app or --auth pat. Only --auth pat accepts --token-stdin.")
				}
				op.body["auth_mode"] = authMode
			}
			if fromStdin {
				token, err := secret(in)
				if err != nil {
					return op, err
				}
				op.body["token"] = token
			}
		}
		f.Visit(func(option *flag.Flag) {
			switch option.Name {
			case "only-on-ac":
				op.body["only_on_ac"] = onlyOnAC
			case "max-runners":
				op.body["max_runners"] = maxRunners
			case "warm-pool":
				op.body["warm_pool"] = warmPool
			case "docker":
				op.body["docker"] = docker
			case "smart-fallback":
				op.body["smart_fallback"] = smart
			case "smart-scheduling":
				op.body["smart_scheduling"] = smartScheduling
			case "scheduling-min-cpus":
				op.body["scheduling_min_cpus"] = schedulingMinCPUs
			case "hosted-fallback":
				op.body["hosted_fallback"] = hosted
			case "smart-sharing":
				op.body["smart_sharing"] = smartSharing
			case "idle-only":
				op.body["idle_only"] = idleOnly
			case "schedule":
				op.body["schedule"] = schedule
			case "auto-retry-runner-loss":
				op.body["auto_retry_runner_loss"] = autoRetry
			case "trusted-branches":
				op.body["trusted_branches"] = trustedBranches
			}
		})
		if _, set := op.body["max_runners"]; warmPool < 0 || warmPool > 4 || (set && warmPool > maxRunners) {
			return op, errors.New("预热虚拟机数量须为 0 到并发上限之间的整数")
		}
		return op, nil
	case "pair":
		address, deviceName := f.String("url", "", ""), f.String("name", "", "")
		fromStdin := f.Bool("code-stdin", false, "")
		add := f.Bool("add", false, "")
		if err := read(); err != nil {
			return op, err
		}
		if *address == "" || *deviceName == "" || !*fromStdin {
			return op, errors.New("配对需要 --url、--name 和 --code-stdin")
		}
		code, err := secret(in)
		if err != nil {
			return op, err
		}
		op.body = object{"url": *address, "name": *deviceName, "code": code}
		if *add {
			op.body["add"] = true
		}
		return op, nil
	case "smoke run", "smoke status":
		wait := f.Bool("wait", false, "")
		timeout := f.Duration("timeout", 15*time.Minute, "")
		var arch, id string
		if name == "smoke run" {
			f.StringVar(&arch, "arch", "auto", "")
		} else {
			f.StringVar(&id, "check-id", "", "")
		}
		if err := read(); err != nil {
			return op, err
		}
		if *timeout <= 0 {
			return op, errors.New("--timeout 必须为正值")
		}
		op.path = "smoke"
		if name == "smoke run" {
			if arch != "auto" && arch != "arm64" && arch != "x64" {
				return op, errors.New("--arch 支持 auto、arm64 或 x64")
			}
			op.body = object{"arch": arch}
		} else if id != "" {
			op.path += "?check_id=" + url.QueryEscape(id)
		}
		if *wait {
			op.wait = *timeout
		}
		return op, nil
	case "smoke template", "skills show", "skills prompts":
		op.offline = name
	case "skills install":
		f.StringVar(&op.dir, "dir", "", "")
		op.offline = name
	default:
		return op, errors.New("未知命令，请查看 --help")
	}
	return op, read()
}

func execute(ctx context.Context, role, dir string, op operation, english bool) (object, error) {
	switch op.offline {
	case "skills show", "skills prompts":
		var b []byte
		var err error
		if op.offline == "skills show" {
			b, err = guides.Show(role, english)
		} else {
			b, err = guides.Prompts(english)
		}
		return object{"content": string(b)}, err
	case "skills install":
		path, err := guides.Install(role, op.dir, english)
		return object{"path": path}, err
	case "smoke template":
		return object{"content": workflows.Smoke}, nil
	}
	if op.wait > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, op.wait)
		defer cancel()
	}
	client, err := connect(ctx, role, dir, op.path != "quit")
	if err != nil {
		return nil, err
	}
	if client == nil {
		return object{"stopping": false}, nil
	}
	defer client.CloseIdleConnections()
	reply, err := call(ctx, client, op.path, op.body)
	if err != nil || op.wait == 0 {
		if op.body != nil && op.path == "smoke" && ctx.Err() != nil {
			err = errors.Join(err, errors.New("派发是否完成尚未知，请用 smoke status 查询已有验收"))
		}
		return reply, err
	}
	return waitSmoke(ctx, client, reply, 2*time.Second)
}

// Run executes a parsed launcher subcommand. JSON mode always emits one object.
func Run(ctx context.Context, role, dir string, args []string, jsonMode bool, in io.Reader, out io.Writer, english func(string) string) error {
	var result object
	var err error
	rest := make([]string, 0, len(args))
	help := false
	for _, arg := range args {
		switch arg {
		case "--json":
			jsonMode = true
		case "--help", "-h", "-help":
			help = true
		default:
			rest = append(rest, arg)
		}
	}
	if help {
		result = object{"content": Help(role, english != nil)}
	} else {
		var op operation
		if op, err = parse(role, rest, in); err == nil {
			result, err = execute(ctx, role, dir, op, english != nil)
		}
	}
	if english != nil {
		localizeDisplay(result, english)
		if err != nil {
			if msg := english(err.Error()); msg != err.Error() {
				err = &displayError{err, msg}
			}
		}
	}
	return WriteResult(out, result, jsonMode, err)
}

type displayError struct {
	cause   error
	message string
}

func (e *displayError) Error() string { return e.message }
func (e *displayError) Unwrap() error { return e.cause }

// Translate app-authored display fields. IDs, user-entered names, workflow
// contents, links and protocol values are identical in both languages.
func localizeDisplay(row object, translate func(string) string) {
	for _, key := range []string{"reason", "action_label", "label", "summary", "message", "warning", "policy_warning", "retry_detail"} {
		if value, ok := row[key].(string); ok {
			row[key] = translate(value)
		}
	}
	if connections, ok := row["connections"].([]any); ok {
		for _, item := range connections {
			if fields, ok := item.(object); ok {
				if hint, ok := fields["connection_hint"].(string); ok {
					fields["connection_hint"] = translate(hint)
				}
			}
		}
	}
	if jobs, ok := row["jobs"].([]any); ok {
		for _, job := range jobs {
			if fields, ok := job.(object); ok {
				localizeDisplay(fields, translate)
			}
		}
	}
	if stages, ok := row["stages"].([]any); ok {
		for _, stage := range stages {
			if fields, ok := stage.(object); ok {
				name, _ := fields["name"].(string)
				fields["name"] = translate(name)
				// A confirmed device acceptance contains the user's device name.
				if detail, ok := fields["detail"].(string); ok && !(name == "设备接单" && fields["seen"] == true) {
					if stamp, value, stamped := strings.Cut(detail, " · "); stamped {
						fields["detail"] = stamp + " · " + translate(value)
					} else {
						fields["detail"] = translate(detail)
					}
				}
			}
		}
	}
}

// WriteResult renders all commands, including launcher flags, using one output contract.
func WriteResult(out io.Writer, result map[string]any, jsonMode bool, err error) error {
	if err != nil {
		if !jsonMode {
			if result != nil && result["check_id"] != nil {
				_ = printObject(out, result, false)
			}
			return err
		}
		if result == nil {
			result = object{}
		}
		result["error"] = err.Error()
		if e := printObject(out, result, true); e != nil {
			return e
		}
		return ErrReported
	}
	return printObject(out, result, jsonMode)
}

func printObject(out io.Writer, v object, jsonMode bool) error {
	if !jsonMode {
		if s, ok := v["content"].(string); ok {
			_, e := io.WriteString(out, s)
			return e
		}
	}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	if !jsonMode {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}
