package deviceapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
)

var (
	sharedIPv4    = netip.MustParsePrefix("100.64.0.0/10")
	tailscaleIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
)

// IsTailscaleIP recognizes address ranges, not proof of tailnet membership.
// Other networks may use shared IPv4, so only give conditional advice.
func IsTailscaleIP(address string) bool {
	address = strings.TrimSpace(address)
	if !strings.Contains(address, "://") {
		// Also help when the invitation is missing the HTTPS scheme.
		address = "//" + address
	}
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return false
	}
	ip = ip.Unmap()
	return sharedIPv4.Contains(ip) || tailscaleIPv6.Contains(ip)
}

// NetworkProblem is safe to display and translate. Only Code belongs in
// copied diagnostics. Never retain request URLs, DNS names or proxy output.
type NetworkProblem struct {
	Code string
	Hint string
}

// ConnectionHint returns guidance for a probe failure. With no error it
// gives a hint only for a numeric tailnet address in an invitation draft.
func ConnectionHint(address string, err error) string {
	if err == nil {
		if IsTailscaleIP(address) {
			return tailnetHint
		}
		return ""
	}
	return DiagnoseConnection(address, err).Hint
}

const tailnetHint = "使用 Tailscale Serve 时，请在管理端检测 Tailscale 地址，用 .ts.net 域名和对应端口重新生成邀请。"

// DiagnoseConnection classifies a failed device request. A successful
// request must clear earlier problems, including on a custom IP endpoint.
func DiagnoseConnection(address string, err error) NetworkProblem {
	if err == nil {
		return NetworkProblem{}
	}
	p := classifyFailure(err)
	if IsTailscaleIP(address) {
		p.Hint += " " + tailnetHint
	}
	return p
}

func classifyFailure(err error) NetworkProblem {
	var status interface{ StatusCode() int }
	var dns *net.DNSError
	var name x509.HostnameError
	var trust x509.UnknownAuthorityError
	var cert x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var op *net.OpError
	var timeout net.Error
	var transport *url.Error
	switch {
	case errors.As(err, &status):
		code := status.StatusCode()
		if code >= 100 && code <= 599 {
			return NetworkProblem{fmt.Sprintf("http_%d", code), HTTPHint(code)}
		}
	case errors.As(err, &dns):
		return NetworkProblem{"dns", "无法解析管理端域名。请确认已连接公司 VPN 或 Tailscale，检查域名拼写与 MagicDNS。"}
	case errors.As(err, &name):
		return NetworkProblem{"tls_name", "HTTPS 证书与管理端地址不匹配。请使用证书上的完整域名，向管理员索取新邀请。"}
	case errors.As(err, &trust):
		return NetworkProblem{"tls_untrusted", "无法验证管理端 HTTPS 证书的签发机构。请让管理员核对证书链和公司证书配置。"}
	case errors.As(err, &cert) && cert.Reason == x509.Expired:
		return NetworkProblem{"tls_validity", "管理端 HTTPS 证书不在有效期内。请检查本机时间，并让管理员确认是否需要续期。"}
	case errors.As(err, &verify) || errors.As(err, &cert):
		return NetworkProblem{"tls_certificate", "管理端 HTTPS 证书验证失败。请让管理员检查域名和证书配置。"}
	case errors.Is(err, http.ErrSchemeMismatch) || errors.As(err, &record):
		return NetworkProblem{"tls_protocol", "该端口没有返回有效的 HTTPS 响应。请确认邀请使用设备 API 的 HTTPS 端口。"}
	case errors.Is(err, syscall.ECONNREFUSED):
		return NetworkProblem{"connection_refused", "管理端端口拒绝连接。请确认 Coordinator 已启动，并核对 Tailscale Serve 或公司代理的端口映射。"}
	case errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH):
		return NetworkProblem{"no_route", "没有到管理端的可用网络路径。请检查 Tailscale 或 VPN 连接，确认设备在线且允许访问。"}
	case errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		return NetworkProblem{"network_permission", "系统拒绝了网络连接。请检查本机的本地网络权限和公司网络访问策略。"}
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
		return NetworkProblem{"timeout", "连接管理端超时。请检查 Tailscale 或 VPN，确认管理端在线且设备 API 允许访问。"}
	case errors.Is(err, syscall.ECONNRESET):
		return NetworkProblem{"connection_reset", "连接被中途重置。请检查管理端服务和 HTTPS 代理后重试。"}
	case errors.As(err, &op) && op.Op == "remote error" && op.Err != nil && strings.HasPrefix(op.Err.Error(), "tls:"):
		// crypto/tls wraps peer alerts in a net.OpError. The underlying
		// alert type for TCP is private, so report only the protocol.
		return NetworkProblem{"tls_alert", "服务器返回 TLS 警报。请核对域名、HTTPS 端口和代理的证书配置。"}
	case errors.As(err, &transport):
		return NetworkProblem{"transport", "无法连接 Coordinator。请检查 Tailscale 或 VPN，并核对管理端的 HTTPS 地址和端口。"}
	}
	return NetworkProblem{"invalid_response", "管理端的响应格式不正确。请确认邀请指向设备 API，避免使用管理面板地址。"}
}

// HTTPHint never includes the response body or a redirection target.
func HTTPHint(status int) string {
	switch {
	case status < 100 || status > 599:
		return "管理端未返回有效的 HTTP 状态码。请检查设备 API 的地址和代理设置。"
	case status >= 300 && status < 400:
		return fmt.Sprintf("设备 API 返回 HTTP %d 重定向。请使用直接访问设备 API 的 HTTPS 地址。", status)
	case status == 401 || status == 403:
		return fmt.Sprintf("设备 API 返回 HTTP %d，访问被拒绝。请检查代理和设备访问权限。", status)
	case status == 404 || status == 405:
		return fmt.Sprintf("设备 API 返回 HTTP %d。请核对 HTTPS 端口和代理路径，确认指向设备 API 而非管理面板。", status)
	case status == 429:
		return "设备 API 返回 HTTP 429，请稍后重试。"
	case status >= 500:
		return fmt.Sprintf("设备 API 返回 HTTP %d。请确认 Coordinator 已运行，代理可访问本机 8787 端口。", status)
	default:
		return fmt.Sprintf("设备 API 返回意外的 HTTP %d。请确认管理端地址和服务状态。", status)
	}
}
