package deviceapi_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"unicode"

	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/localui"
)

type failedProbe int

func (failedProbe) Error() string     { return "private proxy response" }
func (s failedProbe) StatusCode() int { return int(s) }

func TestNetworkDiagnosticsAreTranslatedAndRedacted(t *testing.T) {
	const endpoint = "https://private.example:8443"
	wrap := func(err error) error {
		return &url.Error{Op: "POST", URL: endpoint + "/private", Err: err}
	}
	for _, tc := range []struct {
		err           error
		code, english string
	}{
		{wrap(&net.DNSError{Name: "private.example"}), "dns", "MagicDNS"},
		{wrap(&tls.CertificateVerificationError{Err: x509.HostnameError{Host: "private.example"}}), "tls_name", "hostname"},
		{wrap(x509.UnknownAuthorityError{}), "tls_untrusted", "issuer"},
		{wrap(x509.CertificateInvalidError{Reason: x509.Expired}), "tls_validity", "expiry"},
		{wrap(&tls.CertificateVerificationError{Err: errors.New("private issuer")}), "tls_certificate", "certificate"},
		{wrap(http.ErrSchemeMismatch), "tls_protocol", "HTTPS"},
		{wrap(&net.OpError{Err: syscall.ECONNREFUSED}), "connection_refused", "refused"},
		{wrap(syscall.ENETUNREACH), "no_route", "route"},
		{wrap(syscall.EACCES), "network_permission", "permissions"},
		{wrap(context.DeadlineExceeded), "timeout", "timed out"},
		{wrap(syscall.ECONNRESET), "connection_reset", "reset"},
		{wrap(&net.OpError{Op: "remote error", Err: errors.New("tls: private alert")}), "tls_alert", "TLS alert"},
		{wrap(errors.New("private error")), "transport", "VPN"},
		{errors.New("private body"), "invalid_response", "device API"},
		{failedProbe(307), "http_307", "307"},
		{failedProbe(403), "http_403", "403"},
		{failedProbe(404), "http_404", "404"},
		{failedProbe(429), "http_429", "429"},
		{failedProbe(502), "http_502", "502"},
		{failedProbe(418), "http_418", "418"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p := deviceapi.DiagnoseConnection(endpoint, tc.err)
			en := localui.EnglishMessage(p.Hint)
			if p.Code != tc.code || !strings.Contains(en, tc.english) || strings.Contains(p.Hint+en, "private") ||
				strings.Contains(en, "%") || strings.ContainsFunc(en, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				t.Fatalf("unexpected diagnostic %+v, translated as %q", p, en)
			}
		})
	}
}

func TestTailnetIPAdviceIsConditionalAndSuccessfulRequestsClearIssues(t *testing.T) {
	for address, want := range map[string]bool{
		"https://100.64.0.0:8443":     true,
		"100.72.13.4:8787":            true,
		"https://100.127.255.255":     true,
		"https://[fd7a:115c:a1e0::7]": true,
		"https://100.63.255.255":      false,
		"https://100.128.0.1":         false,
		"https://private.ts.net":      false,
		"https://100.75.12.1.example": false,
		"invalid":                     false,
	} {
		if deviceapi.IsTailscaleIP(address) != want || (deviceapi.ConnectionHint(address, nil) != "") != want {
			t.Errorf("wrong tailnet address detection for %s", address)
		}
		if p := deviceapi.DiagnoseConnection(address, nil); p != (deviceapi.NetworkProblem{}) {
			t.Errorf("successful request retained a problem for %s", address)
		}
		en := localui.EnglishMessage(deviceapi.ConnectionHint(address, syscall.ECONNREFUSED))
		if strings.Contains(en, ".ts.net") != want || !strings.Contains(en, "refused") || strings.Contains(en, address) {
			t.Errorf("unexpected translated failure for %s: %q", address, en)
		}
	}
}
