package updatefeed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func xmlFeed(tag, file, sig string, size int) string {
	return fmt.Sprintf(`<?xml version="1.0"?><rss version="2.0" xmlns:sparkle="%s"><channel><title>SpareMill</title><item><sparkle:version>%s</sparkle:version><sparkle:shortVersionString>%s</sparkle:shortVersionString><sparkle:minimumSystemVersion>12.0</sparkle:minimumSystemVersion><enclosure url="%s" length="%d" type="application/octet-stream" sparkle:edSignature="%s"/></item></channel></rss>
<!-- preserve publisher signature bytes -->`, sparkleNS, tag, tag, file, size, sig)
}

type releaseFixture struct {
	feed                        string
	zip                         []byte
	index                       index
	checks, requests, downloads atomic.Int32
	target                      string
	limitAt                     string
}

func (f *releaseFixture) setAppcast() {
	f.index.AppcastBase64 = base64.StdEncoding.EncodeToString([]byte(f.feed))
	f.index.AppcastSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(f.feed)))
}

func fixture(t *testing.T, role string) (*releaseFixture, *repository) {
	t.Helper()
	zip := []byte("signed release archive fixture")
	name := "sparemill-" + role + "-macos-universal.zip"
	f := &releaseFixture{zip: zip, target: "https://release-assets.githubusercontent.com/storage/100"}
	f.feed = xmlFeed("0.10.0", name, base64.StdEncoding.EncodeToString(make([]byte, 64)), len(zip))
	f.index = index{Schema: 1, RepositoryID: repositoryID, Role: role, Version: "0.10.0", ArchiveSize: int64(len(zip)), ArchiveSHA256: fmt.Sprintf("%x", sha256.Sum256(zip))}
	f.setAppcast()
	tr := roundTrip(func(req *http.Request) (*http.Response, error) {
		var b []byte
		code := http.StatusOK
		h := http.Header{}
		if req.Method != http.MethodGet || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Error("unexpected credentials or method")
		}
		switch req.URL.String() {
		case "https://rx1223.github.io/sparemill/updates/" + role + ".json":
			f.checks.Add(1)
			b, _ = json.Marshal(f.index)
		case "https://github.com/rx1223/sparemill/releases/download/v0.10.0/" + name:
			f.requests.Add(1)
			code = http.StatusFound
			h.Set("Location", f.target)
		case "https://release-assets.githubusercontent.com/storage/100":
			f.downloads.Add(1)
			b = f.zip
		default:
			t.Errorf("unexpected URL %q", req.URL)
			code = http.StatusBadRequest
		}
		if f.limitAt == req.URL.Host {
			code = http.StatusTooManyRequests
			h.Set("Retry-After", "300")
		}
		return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(bytes.NewReader(b)), Request: req}, nil
	})
	return f, newRepository(tr)
}

func download(uri, byteRange string) (int, string) {
	req, _ := http.NewRequest(http.MethodGet, uri, nil)
	if byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

func TestOfficialFeedIsTemporaryAndSpecificToOneApp(t *testing.T) {
	f, g := fixture(t, "runner")
	feed, err := g.open(context.Background(), "runner")
	if err != nil {
		t.Fatal(err)
	}
	defer feed.Close()
	if !strings.HasPrefix(feed.URL, "http://127.0.0.1:") || feed.Version != "0.10.0" {
		t.Fatal("wrong feed host or version")
	}
	if code, b := download(feed.URL, ""); code != 200 || b != f.feed {
		t.Fatal("publisher feed changed")
	}
	if f.downloads.Load() != 0 {
		t.Fatal("plain check requested a ZIP")
	}
	prefix := strings.TrimSuffix(feed.URL, "appcast-runner.xml")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if code, b := download(prefix+"sparemill-runner-macos-universal.zip", "bytes=0-5"); code != 206 || b != "signed" {
				t.Error("range download failed")
			}
		}()
	}
	wg.Wait()
	if f.downloads.Load() != 1 {
		t.Fatal("expected one download")
	}
	for _, file := range []string{"appcast-coordinator.xml", "sparemill-coordinator-macos-universal.zip", "extra", "appcast-runner.xml?x=1"} {
		if code, _ := download(prefix+file, ""); code != 404 {
			t.Fatal("invalid download", file, code)
		}
	}
	feed.Close()
	if code, _ := download(feed.URL, ""); code != 0 {
		t.Fatal("closed feed still accessible")
	}
}

func TestOfficialFeedVerifiesReleaseIdentityDigestsAndRedirects(t *testing.T) {
	for _, mode := range []string{"repo", "schema", "role", "invalid-feed", "wrong-role", "version", "path", "length", "size", "feed-hash", "invalid-base64", "invalid-digest", "zip-hash", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			f, r := fixture(t, "runner")
			switch mode {
			case "repo":
				f.index.RepositoryID = 3
			case "schema":
				f.index.Schema = 2
			case "role":
				f.index.Role = "coordinator"
			case "path":
				f.index.Version = "0.10.0/../latest"
			case "invalid-feed":
				f.feed = strings.Replace(f.feed, "</item>", "<link>https://example.org</link></item>", 1)
				f.setAppcast()
			case "wrong-role":
				f.feed = strings.Replace(f.feed, "sparemill-runner", "sparemill-coordinator", 1)
				f.setAppcast()
			case "version":
				f.index.Version = "0.10.1"
			case "length":
				f.index.ArchiveSize++
			case "size":
				f.index.ArchiveSize = maxArchive + 1
			case "feed-hash":
				f.index.AppcastSHA256 = strings.Repeat("1", 64)
			case "invalid-base64":
				f.index.AppcastBase64 = "!"
			case "invalid-digest":
				f.index.ArchiveSHA256 = strings.Repeat("X", 64)
			case "zip-hash":
				f.zip[0] ^= 1
			case "redirect":
				f.target = "https://example.org/file"
			}
			feed, err := r.open(context.Background(), "runner")
			if feed != nil {
				defer feed.Close()
			}
			if mode != "zip-hash" && mode != "redirect" {
				if err != errMetadata {
					t.Fatal("untrusted release", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if code, _ := download(strings.TrimSuffix(feed.URL, "appcast-runner.xml")+"sparemill-runner-macos-universal.zip", ""); code != 502 || feed.RateLimit() != nil {
				t.Fatal(code, feed.RateLimit())
			}
		})
	}
	for _, raw := range []string{"http://release-assets.githubusercontent.com/download", "https://example.com/download", "https://release-assets.githubusercontent.com:444/download", "https://user@objects.githubusercontent.com/download"} {
		u, _ := url.Parse(raw)
		if downloadLocation(u) {
			t.Fatal(raw)
		}
	}
}

func TestPagesFailuresNeverAttemptLoginOrFallback(t *testing.T) {
	t.Setenv("GH_TOKEN", "unused")
	t.Setenv("GITHUB_TOKEN", "unused")
	for _, tt := range []struct {
		status           int
		remaining, retry string
		want             error // nil denotes a rate limit
	}{
		{404, "", "", errUnavailable}, {403, "", "", errUpstream}, {500, "", "", errUpstream}, {302, "", "", errUpstream},
		{403, "0", "", nil}, {403, "", "60", nil}, {429, "", "", nil},
	} {
		calls := 0
		g := newRepository(roundTrip(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.URL.String() != "https://rx1223.github.io/sparemill/updates/coordinator.json" {
				t.Fatal("unexpected request")
			}
			h := http.Header{}
			h.Set("X-RateLimit-Remaining", tt.remaining)
			h.Set("Retry-After", tt.retry)
			h.Set("Location", "https://example.org/other.json")
			return &http.Response{StatusCode: tt.status, Header: h, Body: http.NoBody}, nil
		}))
		_, err := g.open(context.Background(), "coordinator")
		var limited *RateLimitError
		if calls != 1 || (tt.want == nil && !errors.As(err, &limited)) || (tt.want != nil && tt.want != err) {
			t.Fatal(tt.status, err, calls)
		}
	}
}

func TestOnlyKnownAppsCanRequestPages(t *testing.T) {
	g := newRepository(roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid role triggered network access")
		return nil, nil
	}))
	for _, role := range []string{"", "../runner", "runner#", "runner.json", "Coordinator"} {
		if _, err := g.open(context.Background(), role); err != errNoRelease {
			t.Fatal(role, err)
		}
	}
}

func TestEachAppChecksPagesOnceAndOnlyDownloadsItsOwnZIP(t *testing.T) {
	for _, role := range []string{"coordinator", "runner"} {
		f, g := fixture(t, role)
		feed, err := g.open(context.Background(), role)
		if err != nil {
			t.Fatal(role, err)
		}
		defer feed.Close()
		if code, b := download(feed.URL, ""); code != 200 || b != f.feed || f.checks.Load() != 1 || f.requests.Load() != 0 || f.downloads.Load() != 0 {
			t.Fatal(role, code, "wrong feed or extra requests")
		}
		uri := strings.TrimSuffix(feed.URL, "appcast-"+role+".xml") + "sparemill-" + role + "-macos-universal.zip"
		if code, b := download(uri, ""); code != 200 || b != string(f.zip) || f.downloads.Load() != 1 || f.requests.Load() != 1 || f.checks.Load() != 1 {
			t.Fatal(role, code, "wrong archive or extra requests")
		}
	}
}

func TestRateLimitStopsArchiveRetriesWithinOneCheck(t *testing.T) {
	for _, host := range []string{"github.com", "release-assets.githubusercontent.com"} {
		f, g := fixture(t, "runner")
		f.limitAt = host
		feed, err := g.open(context.Background(), "runner")
		if err != nil {
			t.Fatal(err)
		}
		defer feed.Close()
		if feed.RateLimit() != nil {
			t.Fatal("unexpected limit")
		}
		before := time.Now()
		uri := strings.TrimSuffix(feed.URL, "appcast-runner.xml") + "sparemill-runner-macos-universal.zip"
		for range 2 {
			if code, _ := download(uri, ""); code != 502 {
				t.Fatal(code)
			}
		}
		r := feed.RateLimit()
		if r == nil || r.RetryAt.Before(before.Add(5*time.Minute)) || r.RetryAt.After(time.Now().Add(5*time.Minute)) {
			t.Fatal(host, "missing or incorrect retry time", r)
		}
		if f.requests.Load() != 1 || f.downloads.Load() > 1 {
			t.Fatal("multiple upstream requests after rate limit")
		}
	}
}

func TestRetryTimeRespectsBothDirectives(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	later := now.Add(10 * time.Minute)
	for _, tt := range []struct {
		retry, reset string
		want         time.Time
	}{
		{"600", "", later},
		{later.Format(http.TimeFormat), "", later},
		{"", "1700000600", later},
		{"90", "1700000600", later},
		{"600", "1700000001", later},
		{"0", "1699999999", time.Time{}},
		{"18446744073709551615", "9223372036854775807", time.Time{}},
		{"invalid", "invalid", time.Time{}},
	} {
		h := http.Header{}
		h.Set("Retry-After", tt.retry)
		h.Set("X-RateLimit-Reset", tt.reset)
		if got := retryTime(h, now); !got.Equal(tt.want) {
			t.Error(tt.retry, tt.reset, got, tt.want)
		}
	}
}

func TestFeedRejectsExternalXMLReferences(t *testing.T) {
	f, _ := fixture(t, "runner")
	a := asset{Name: "sparemill-runner-macos-universal.zip", Size: f.index.ArchiveSize}
	for _, pair := range [][2]string{
		{"<rss ", `<rss xml:base="https://example.org/" `},
		{"<enclosure ", `<enclosure xml:base="https://example.org/" `},
		{"<enclosure ", `<enclosure sparkle:fullReleaseNotesLink="https://example.org/" `},
		{"<channel>", `<?xml-stylesheet href="https://example.org/style"?><channel>`},
		{"<rss ", `<!DOCTYPE rss SYSTEM "https://example.org/external"><rss `},
		{"</item>", "<title><enclosure/></title></item>"},
	} {
		if validFeed([]byte(strings.Replace(f.feed, pair[0], pair[1], 1)), "0.10.0", a) {
			t.Fatal("accepted external XML reference")
		}
	}
}
