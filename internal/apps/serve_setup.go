package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Only control the local Tailscale installation. Never pass the invitation
// address, a shell command, or a client-supplied proxy/port to its executable.
type tailscaleCLI func(context.Context, ...string) ([]byte, error)

func installedTailscale() tailscaleCLI {
	candidates := []string{"tailscale"}
	if runtime.GOOS == "darwin" {
		// The Mac app's own CLI works even without a terminal integration
		// or Homebrew on Finder's PATH.
		candidates = []string{"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
			"/opt/homebrew/bin/tailscale", "/usr/local/bin/tailscale", "tailscale"}
	}
	return findTailscale(candidates)
}

func findTailscale(candidates []string) tailscaleCLI {
	for _, candidate := range candidates {
		path, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		return func(ctx context.Context, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, path, args...)
			cmd.Env = append(os.Environ(), "TAILSCALE_BE_CLI=1")
			cmd.WaitDelay = 500 * time.Millisecond
			return cmd.Output()
		}
	}
	return nil
}

var (
	// All repositories on this host share the same Tailscale configuration.
	serveSetupMu     sync.Mutex
	errServeConfirm  = errors.New("请先确认允许在这台电脑上开启 Tailscale Serve")
	errServeBusy     = errors.New("正在配置 Tailscale Serve，请稍后再试")
	errServeMissing  = errors.New("未找到 Tailscale。请在管理端电脑上安装并打开 Tailscale，再重试")
	errServeOffline  = errors.New("请在管理端电脑上登录 Tailscale，连接到团队网络后重试")
	errServeDNS      = errors.New("无法核实本机 Tailscale 域名。请检查当前网络和 MagicDNS 设置")
	errServeRead     = errors.New("无法读取 Tailscale Serve 配置。请检查本机权限和 Tailscale 版本")
	errServeConflict = errors.New("现有 Tailscale 转发不适合自动配置。请管理员检查临时转发、公开访问和端口占用，或填写公司 HTTPS 地址")
	errServeWrite    = errors.New("未能确认 Tailscale Serve 已开启。请检查本机账户的 Serve 权限和 HTTPS 设置，再重新检测地址")
)

func (c *control) setupServe(parent context.Context, confirmed bool) (map[string]string, error) {
	if !confirmed {
		return nil, errServeConfirm
	}
	c.mu.RLock()
	configured := c.engine != nil && !c.retired
	c.mu.RUnlock()
	if !configured {
		return nil, errors.New("请先保存 GitHub 仓库配置")
	}
	if !serveSetupMu.TryLock() {
		return nil, errServeBusy
	}
	defer serveSetupMu.Unlock()
	cli := installedTailscale()
	if cli == nil {
		return nil, errServeMissing
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return inspectServe(ctx, cli, true)
}

// A tailnet administrator may have to enable MagicDNS or HTTPS before
// issuing the machine's certificate. Never echo a login URL or diagnostics
// from the CLI. Only offer this known admin page for an explicit user click.
const serveDNSAdmin = "https://login.tailscale.com/admin/dns"

func serveNode(ctx context.Context, cli tailscaleCLI) (string, error) {
	var status struct {
		BackendState string
		Self         struct {
			Online  bool
			DNSName string
		}
		CurrentTailnet struct {
			MagicDNSEnabled bool
			MagicDNSSuffix  string
		}
		CertDomains []string
	}
	raw, err := cli(ctx, "status", "--json", "--peers=false")
	if err != nil || json.Unmarshal(raw, &status) != nil || status.BackendState != "Running" || !status.Self.Online {
		return "", errServeOffline
	}
	if !status.CurrentTailnet.MagicDNSEnabled || len(status.CertDomains) == 0 {
		return "", nil
	}
	name := strings.ToLower(strings.TrimSuffix(status.Self.DNSName, "."))
	_, suffix, ok := strings.Cut(name, ".")
	if !ok || !tailnetName.MatchString(name) || !strings.EqualFold(suffix, strings.TrimSuffix(status.CurrentTailnet.MagicDNSSuffix, ".")) {
		return "", errServeDNS
	}
	for _, cert := range status.CertDomains {
		if strings.EqualFold(name, strings.TrimSuffix(cert, ".")) {
			return name, nil
		}
	}
	return "", errServeDNS
}

func readServe(ctx context.Context, cli tailscaleCLI) (serveMapping, error) {
	var conf serveMapping
	data, err := cli(ctx, "serve", "status", "--json")
	// A new node can report a null ServeConfig. Do not mistake another
	// JSON schema or a CLI warning for an empty configuration.
	var fields map[string]json.RawMessage
	if err != nil || json.Unmarshal(data, &fields) != nil || json.Unmarshal(data, &conf) != nil {
		return serveMapping{}, errServeRead
	}
	for key := range fields {
		switch key {
		case "Web", "TCP", "Foreground", "AllowFunnel", "Services":
		default:
			return serveMapping{}, errServeRead
		}
	}
	return conf, nil
}

// Never replace a web handler, TCP service, or a port reserved for public
// ingress. Only the fixed localhost device API is eligible for this route.
func (conf serveMapping) availablePort() string {
	if len(conf.Foreground) != 0 || conf.deviceRoutes() != 0 {
		return ""
	}
	used := map[string]bool{}
	for port := range conf.TCP {
		used[port] = true
	}
	for endpoint := range conf.Web {
		_, port, err := net.SplitHostPort(endpoint)
		if err != nil {
			return ""
		}
		used[port] = true
	}
	for endpoint := range conf.AllowFunnel {
		_, port, err := net.SplitHostPort(endpoint)
		if err != nil {
			return ""
		}
		used[port] = true
	}
	for _, port := range []string{"8443", "10000"} {
		if !used[port] {
			return port
		}
	}
	return ""
}

func inspectServe(ctx context.Context, cli tailscaleCLI, setup bool) (map[string]string, error) {
	host, err := serveNode(ctx, cli)
	if err != nil {
		return nil, err
	}
	if host == "" {
		return map[string]string{"state": "approval", "approval_url": serveDNSAdmin}, nil
	}
	conf, err := readServe(ctx, cli)
	if err != nil {
		return nil, err
	}
	if address := conf.deviceAddress(); address != "" {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() != host {
			return nil, errServeConflict
		}
		return map[string]string{"address": address, "state": "existing"}, nil
	}
	if !setup {
		return nil, nil
	}
	port := conf.availablePort()
	if port == "" {
		return nil, errServeConflict
	}
	if _, err := cli(ctx, "serve", "--bg", "--https="+port, "http://"+deviceAddr); err != nil {
		return nil, errServeWrite
	}
	// Read back the actual HTTPS handler. A successful exit alone doesn't
	// guarantee the route was applied or point to the correct tailnet.
	after, err := readServe(ctx, cli)
	address := "https://" + net.JoinHostPort(host, port)
	if err != nil || after.deviceAddress() != address {
		return nil, errServeWrite
	}
	return map[string]string{"address": address, "state": "created"}, nil
}
