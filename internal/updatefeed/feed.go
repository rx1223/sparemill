package updatefeed

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/rx1223/sparemill/internal/store"
)

// Feed lasts only for one Sparkle check. SpareMill's signed appcasts refer to
// an adjacent ZIP. Serve those exact bytes together on loopback so Sparkle
// never needs GitHub credentials or a long-lived download endpoint.
type Feed struct {
	URL, Version string
	server       *http.Server
	edition      *edition
}

// RateLimit reports an upstream limit hit during Sparkle's archive download.
// Its local HTTP error alone cannot distinguish throttling from verification failures.
func (f *Feed) RateLimit() *RateLimitError {
	if f.edition == nil {
		return nil
	}
	e := f.edition
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.limited == nil {
		return nil
	}
	return &RateLimitError{RetryAt: e.limited.RetryAt}
}

func (f *Feed) Close() {
	if f.server != nil {
		_ = f.server.Close()
	}
}

func Open(ctx context.Context, role string) (*Feed, error) {
	return newRepository(nil).open(ctx, role)
}

func (g *repository) open(ctx context.Context, role string) (*Feed, error) {
	e, err := g.scan(ctx, role)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, errUpstream
	}
	host := listener.Addr().String()
	path := "/" + store.Secret(24) + "/"
	manifest := "appcast-" + role + ".xml"
	server := &http.Server{
		ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 100 * time.Second, IdleTimeout: 20 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if r.Method != "GET" && r.Method != "HEAD" {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			file, ok := strings.CutPrefix(r.URL.Path, path)
			if !ok || r.Host != host || r.URL.RawQuery != "" {
				http.NotFound(w, r)
				return
			}
			var data []byte
			switch file {
			case manifest:
				data = e.feed
				w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			case e.archive.Name:
				payload, err := e.zip(r.Context(), g)
				if err != nil {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				data = payload
				w.Header().Set("Content-Type", "application/zip")
			default:
				http.NotFound(w, r)
				return
			}
			http.ServeContent(w, r, file, time.Time{}, bytes.NewReader(data))
		}),
	}
	go func() { _ = server.Serve(listener) }()
	return &Feed{URL: "http://" + host + path + manifest, Version: e.version, server: server, edition: e}, nil
}
