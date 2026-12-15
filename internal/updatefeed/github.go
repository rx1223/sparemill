// Package updatefeed reads published, signed Mac updates from SpareMill's
// GitHub Releases. Each app fetches its own release without a Coordinator.
package updatefeed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	releaseRepo  = "rx1223/sparemill"
	repositoryID = 1497099499
	apiBase      = "https://api.github.com/repos/" + releaseRepo
	maxFeed      = 128 << 10
	maxArchive   = 96 << 20
	sparkleNS    = "http://www.andymatuschak.org/xml-namespaces/sparkle"
)

var (
	tagPattern     = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	errUpstream    = errors.New("无法读取 SpareMill 的 GitHub 发布，请检查网络或稍后重试。")
	errUnavailable = errors.New("暂时无法公开访问 rx1223/sparemill，请稍后重试。")
	errRateLimit   = errors.New("GitHub 暂时限制了更新检查，请稍后再试。")
	errNoRelease   = errors.New("SpareMill 发布页暂时没有此应用的签名更新。")
	errMetadata    = errors.New("更新清单与该版本的安装文件不匹配")
)

type asset struct {
	ID                  int64
	Name, State, Digest string
	Size                int64
}
type release struct {
	Tag    string `json:"tag_name"`
	Draft  bool
	Assets []asset
}

type edition struct {
	archive asset
	feed    []byte
	version string
	// Sparkle may issue multiple byte-range requests for one download.
	mu      sync.Mutex
	payload []byte
}

type repository struct {
	client *http.Client
}

func newRepository(transport http.RoundTripper) *repository {
	return &repository{client: &http.Client{Transport: transport, Timeout: 75 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Public reads only. Never use a Runner, GitHub App, CLI or CI credential.
func (g *repository) get(ctx context.Context, suffix string, isAsset bool, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiBase+suffix, nil)
	if err != nil {
		return nil, errUpstream
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if isAsset {
		req.Header.Set("Accept", "application/octet-stream")
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, errUpstream
	}
	if isAsset && res.StatusCode == http.StatusFound {
		target, e := res.Location()
		res.Body.Close()
		if e != nil || !downloadLocation(target) {
			return nil, errUpstream
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, errUpstream
		}
		res, err = g.client.Do(req)
		if err != nil {
			return nil, errUpstream
		}
	}
	defer res.Body.Close()
	if suffix == "" && res.StatusCode == http.StatusNotFound {
		return nil, errUnavailable
	}
	if res.StatusCode == http.StatusTooManyRequests || (res.StatusCode == http.StatusForbidden && res.Header.Get("X-RateLimit-Remaining") == "0") {
		return nil, errRateLimit
	}
	if res.StatusCode != http.StatusOK {
		return nil, errUpstream
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errUpstream
	}
	return b, nil
}

func downloadLocation(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch u.Hostname() {
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
		return true
	}
	return false
}

func (g *repository) fetchAsset(ctx context.Context, a asset) ([]byte, error) {
	b, err := g.get(ctx, fmt.Sprintf("/releases/assets/%d", a.ID), true, a.Size)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	if int64(len(b)) != a.Size || a.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
		return nil, errMetadata
	}
	return b, nil
}

func findAsset(assets []asset, name string, limit int64) (asset, bool) {
	for _, a := range assets {
		if a.Name == name && a.ID > 0 && a.State == "uploaded" && a.Size > 0 && a.Size <= limit && strings.HasPrefix(a.Digest, "sha256:") && len(a.Digest) == 71 {
			return a, true
		}
	}
	return asset{}, false
}

func newer(a, b string) bool {
	if b == "" {
		return true
	}
	av, bv := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := range av {
		x, _ := strconv.Atoi(av[i])
		y, _ := strconv.Atoi(bv[i])
		if x != y {
			return x > y
		}
	}
	return false
}

func (g *repository) scan(ctx context.Context, role string) (*edition, error) {
	if role != "runner" && role != "coordinator" {
		return nil, errNoRelease
	}
	data, err := g.get(ctx, "", false, 128<<10)
	if err != nil {
		return nil, err
	}
	var meta struct {
		ID       int64
		FullName string `json:"full_name"`
	}
	if json.Unmarshal(data, &meta) != nil || meta.ID != repositoryID || !strings.EqualFold(meta.FullName, releaseRepo) {
		return nil, errUpstream
	}
	data, err = g.get(ctx, "/releases?per_page=50", false, 8<<20)
	if err != nil {
		return nil, err
	}
	var releases []release
	if json.Unmarshal(data, &releases) != nil {
		return nil, errUpstream
	}
	// Pilot builds are marked prerelease on GitHub. Look for the highest
	// published numeric tag with both assets for this role, excluding drafts.
	var tag string
	var manifest, archive asset
	for _, r := range releases {
		if r.Draft || !tagPattern.MatchString(r.Tag) || !newer(r.Tag, tag) {
			continue
		}
		mf, okMF := findAsset(r.Assets, "appcast-"+role+".xml", maxFeed)
		ar, okAR := findAsset(r.Assets, "sparemill-"+role+"-macos-universal.zip", maxArchive)
		if okMF && okAR {
			tag, manifest, archive = r.Tag, mf, ar
		}
	}
	if tag == "" {
		return nil, errNoRelease
	}
	feed, err := g.fetchAsset(ctx, manifest)
	if err != nil {
		return nil, err
	}
	version := strings.TrimPrefix(tag, "v")
	if !validFeed(feed, version, archive) {
		return nil, errMetadata
	}
	return &edition{feed: feed, archive: archive, version: version}, nil
}

// Pass the original signed bytes through. Constrain the appcast to this
// release's single archive, with no remote notes or secondary resources.
func validFeed(data []byte, version string, archive asset) bool {
	var f struct {
		XMLName xml.Name `xml:"rss"`
		Items   []struct {
			Version    string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version"`
			Enclosures []struct {
				URL       string `xml:"url,attr"`
				Size      int64  `xml:"length,attr"`
				Signature string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle edSignature,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if xml.Unmarshal(data, &f) != nil || len(f.Items) != 1 || f.Items[0].Version != version || len(f.Items[0].Enclosures) != 1 {
		return false
	}
	e := f.Items[0].Enclosures[0]
	sig, err := base64.StdEncoding.DecodeString(e.Signature)
	if err != nil || len(sig) != 64 || e.URL != archive.Name || e.Size != archive.Size {
		return false
	}
	// Only the publisher's single-item schema is accepted. This also prevents
	// xml:base, XInclude or extension attributes from changing the enclosure origin.
	paths := map[string]string{
		"/rss": "", "/rss/channel": "", "/rss/channel/title": "", "/rss/channel/item": "",
		"/rss/channel/item/title": "", "/rss/channel/item/enclosure": "",
		"/rss/channel/item/version": sparkleNS, "/rss/channel/item/shortVersionString": sparkleNS,
		"/rss/channel/item/minimumSystemVersion": sparkleNS,
	}
	seen := map[string]bool{}
	d := xml.NewDecoder(bytes.NewReader(data))
	current := ""
	for {
		t, err := d.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		switch n := t.(type) {
		case xml.Directive:
			return false
		case xml.ProcInst:
			if n.Target != "xml" || len(seen) != 0 {
				return false
			}
		case xml.EndElement:
			current = current[:strings.LastIndexByte(current, '/')]
		case xml.StartElement:
			current += "/" + n.Name.Local
			ns, ok := paths[current]
			if !ok || n.Name.Space != ns || seen[current] || !validAttrs(n) {
				return false
			}
			seen[current] = true
		}
	}
}

func validAttrs(n xml.StartElement) bool {
	var allowed map[xml.Name]string
	switch n.Name.Local {
	case "rss":
		allowed = map[xml.Name]string{{Local: "version"}: "2.0", {Space: "xmlns", Local: "sparkle"}: sparkleNS}
	case "enclosure":
		allowed = map[xml.Name]string{{Local: "url"}: "", {Local: "length"}: "", {Local: "type"}: "application/octet-stream", {Space: sparkleNS, Local: "edSignature"}: ""}
	default:
		return len(n.Attr) == 0
	}
	for _, a := range n.Attr {
		value, ok := allowed[a.Name]
		if !ok || value != "" && a.Value != value {
			return false
		}
		delete(allowed, a.Name)
	}
	return len(allowed) == 0
}

func (e *edition) zip(ctx context.Context, g *repository) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.payload != nil {
		return e.payload, nil
	}
	b, err := g.fetchAsset(ctx, e.archive)
	if err != nil {
		return nil, err
	}
	e.payload = b
	return b, nil
}
