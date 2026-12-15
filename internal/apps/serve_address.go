package apps

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func isLocalInviteAddress(address string) bool {
	u, err := url.Parse(strings.TrimSpace(address))
	return err == nil && (strings.EqualFold(u.Hostname(), "localhost") || net.ParseIP(u.Hostname()).IsLoopback())
}

type serveMapping struct {
	TCP map[string]struct {
		HTTPS, HTTP              bool
		TCPForward, TerminateTLS string
	}
	Web map[string]struct {
		Handlers map[string]struct{ Proxy, Path, Text string }
	}
	AllowFunnel map[string]bool
	Foreground  map[string]json.RawMessage
	Services    map[string]json.RawMessage
}

var tailnetName = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*\.)+ts\.net$`)

// Suggest only a single persistent tailnet HTTPS listener whose whole root
// forwards to the device API. Never guess from a node name alone.
func suggestedServeAddress(data []byte) string {
	var config serveMapping
	if json.Unmarshal(data, &config) != nil {
		return ""
	}
	return config.deviceAddress()
}

func deviceProxy(target string) bool {
	proxy := strings.TrimSuffix(target, "/")
	return proxy == "http://"+deviceAddr || proxy == "http://localhost:8787"
}

func (config serveMapping) deviceRoutes() int {
	count := 0
	for _, web := range config.Web {
		for _, handler := range web.Handlers {
			if deviceProxy(handler.Proxy) {
				count++
			}
		}
	}
	return count
}

func (config serveMapping) deviceAddress() string {
	// Do not endorse a private route while a second route (possibly public)
	// also forwards the device API.
	if len(config.Foreground) != 0 || config.deviceRoutes() != 1 {
		return ""
	}
	for endpoint, web := range config.Web {
		host, port, err := net.SplitHostPort(endpoint)
		number, parseErr := strconv.ParseUint(port, 10, 16)
		tcp := config.TCP[port]
		if err != nil || parseErr != nil || number == 0 || !tailnetName.MatchString(host) ||
			!tcp.HTTPS || tcp.HTTP || tcp.TCPForward != "" || tcp.TerminateTLS != "" || config.AllowFunnel[endpoint] {
			continue
		}
		root := web.Handlers["/"]
		if len(web.Handlers) != 1 || root.Path != "" || root.Text != "" || !deviceProxy(root.Proxy) {
			continue
		}
		if number == 443 {
			return "https://" + host
		}
		return "https://" + endpoint
	}
	return ""
}

func (c *control) serveSuggestedAddress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"address": c.suggestInviteAddress(r.Context())})
}

func (c *control) suggestInviteAddress(parent context.Context) string {
	c.mu.RLock()
	configured := c.engine != nil && !c.retired
	c.mu.RUnlock()
	if !configured {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	cli := installedTailscale()
	if cli == nil {
		return ""
	}
	result, _ := inspectServe(ctx, cli, false)
	return result["address"]
}
