package updatefeed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func injectAsset(id int64, name string, b []byte) asset {
	return asset{ID: id, Name: name, State: "uploaded", Size: int64(len(b)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(b))}
}

func xmlFeed(tag, file, sig string, size int) string {
	return fmt.Sprintf(`<?xml version="1.0"?><rss version="2.0" xmlns:sparkle="%s"><channel><title>SpareMill</title><item><sparkle:version>%s</sparkle:version><sparkle:shortVersionString>%s</sparkle:shortVersionString><sparkle:minimumSystemVersion>12.0</sparkle:minimumSystemVersion><enclosure url="%s" length="%d" type="application/octet-stream" sparkle:edSignature="%s"/></item></channel></rss>
<!-- preserve publisher signature bytes -->`, sparkleNS, tag, tag, file, size, sig)
}

type releaseFixture struct {
	feed         string
	zip          []byte
	rel          []release
	downloads    atomic.Int32
	repositoryID int
	target       string
}

func fixture(t *testing.T) (*releaseFixture, *repository) {
	t.Helper()
	zip := []byte("signed release archive fixture")
	version := "0.10.0"
	name := "sparemill-runner-macos-universal.zip"
	f := &releaseFixture{zip: zip, repositoryID: repositoryID, target: "https://release-assets.githubusercontent.com/storage/100"}
	f.feed = xmlFeed(version, name, base64.StdEncoding.EncodeToString(make([]byte, 64)), len(zip))
	assets := []asset{injectAsset(10, "appcast-runner.xml", []byte(f.feed)), injectAsset(11, name, zip)}
	f.rel = []release{{"v0.9.9", false, assets}, {"v1.0.0", true, assets}, {"v1.2.0", false, nil}, {"v" + version, false, assets}}
	tr := roundTrip(func(req *http.Request) (*http.Response, error) {
		var b []byte
		code := http.StatusOK
		h := http.Header{}
		if req.URL.Host == "api.github.com" {
			if req.URL.Scheme != "https" || req.Header.Get("Authorization") != "" || req.Method != http.MethodGet {
				t.Error("unexpected GitHub permissions or method")
			}
			switch req.URL.Path {
			case "/repos/" + releaseRepo:
				b, _ = json.Marshal(map[string]any{"id": f.repositoryID, "full_name": releaseRepo})
			case "/repos/" + releaseRepo + "/releases":
				b, _ = json.Marshal(f.rel)
			case "/repos/" + releaseRepo + "/releases/assets/10":
				b = []byte(f.feed)
			case "/repos/" + releaseRepo + "/releases/assets/11":
				code = http.StatusFound
				h.Set("Location", f.target)
			default:
				t.Fatalf("unexpected route %q", req.URL.Path)
			}
		} else if req.URL.Host == "release-assets.githubusercontent.com" {
			if req.Header.Get("Authorization") != "" {
				t.Error("repository authorization forwarded to download host")
			}
			f.downloads.Add(1)
			b = f.zip
		} else {
			t.Fatalf("unexpected external host %q", req.URL.Host)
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
	f, g := fixture(t)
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
	for _, mode := range []string{"repo", "invalid-feed", "wrong-role", "version", "length", "feed-hash", "zip-hash", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			f, r := fixture(t)
			switch mode {
			case "repo":
				f.repositoryID = 3
			case "invalid-feed":
				f.feed = strings.Replace(f.feed, "</item>", "<link>https://example.org</link></item>", 1)
			case "wrong-role":
				f.feed = strings.Replace(f.feed, "sparemill-runner", "sparemill-coordinator", 1)
			case "version":
				f.feed = strings.ReplaceAll(f.feed, "0.10.0", "0.10.1")
			case "length":
				f.feed = strings.Replace(f.feed, fmt.Sprintf("length=\"%d\"", len(f.zip)), "length=\"9\"", 1)
			case "feed-hash":
				f.feed = strings.ReplaceAll(f.feed, "SpareMill", "SpareHill")
			case "zip-hash":
				f.zip[0] ^= 1
			case "redirect":
				f.target = "https://example.org/file"
			}
			if mode == "invalid-feed" || mode == "wrong-role" || mode == "version" || mode == "length" {
				f.rel[3].Assets[0] = injectAsset(10, "appcast-runner.xml", []byte(f.feed))
			}
			feed, err := r.open(context.Background(), "runner")
			if feed != nil {
				defer feed.Close()
			}
			if mode != "zip-hash" && mode != "redirect" {
				if err == nil {
					t.Fatal("untrusted release accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if code, _ := download(strings.TrimSuffix(feed.URL, "appcast-runner.xml")+"sparemill-runner-macos-universal.zip", ""); code != 502 {
				t.Fatal(code)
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

func TestPublicReleaseFailuresNeverAttemptLogin(t *testing.T) {
	t.Setenv("GH_TOKEN", "unused")
	t.Setenv("GITHUB_TOKEN", "unused")
	for status, want := range map[int]error{404: errUnavailable, 403: errRateLimit, 429: errRateLimit, 500: errUpstream} {
		calls := 0
		g := newRepository(roundTrip(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.URL.String() != apiBase {
				t.Fatal("unexpected request")
			}
			h := http.Header{}
			h.Set("X-RateLimit-Remaining", "0")
			return &http.Response{StatusCode: status, Header: h, Body: http.NoBody}, nil
		}))
		if _, err := g.open(context.Background(), "coordinator"); err != want || calls != 1 {
			t.Fatal(status, err, calls)
		}
	}
}

func TestSeparateAppsOnlyFetchTheirOwnRelease(t *testing.T) {
	for _, role := range []string{"coordinator", "runner"} {
		f, g := fixture(t)
		f.feed = strings.ReplaceAll(f.feed, "sparemill-runner", "sparemill-"+role)
		f.rel[3].Assets = []asset{injectAsset(10, "appcast-"+role+".xml", []byte(f.feed)), injectAsset(11, "sparemill-"+role+"-macos-universal.zip", f.zip)}
		other := "coordinator"
		if role == "coordinator" {
			other = "runner"
		}
		// The other app has an unusable manifest. Its assets must never be requested.
		f.rel[3].Assets = append(f.rel[3].Assets, injectAsset(12, "appcast-"+other+".xml", []byte("bad")), injectAsset(13, "sparemill-"+other+"-macos-universal.zip", f.zip))
		picked, err := g.scan(context.Background(), role)
		if err != nil || picked.version != "0.10.0" || !bytes.Equal(picked.feed, []byte(f.feed)) {
			t.Fatal(role, err)
		}
	}
}

func TestFeedRejectsExternalXMLReferences(t *testing.T) {
	f, _ := fixture(t)
	a := f.rel[3].Assets[1]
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
