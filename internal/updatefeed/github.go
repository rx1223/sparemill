// Package updatefeed serves signed SpareMill appcasts from GitHub Pages to
// Sparkle. Only the selected archive is downloaded from GitHub Releases.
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
	pagesBase    = "https://rx1223.github.io/sparemill/updates/"
	downloadBase = "https://github.com/rx1223/sparemill/releases/download/"
	repositoryID = 1497099499
	maxIndex     = 192 << 10
	maxFeed      = 128 << 10
	maxArchive   = 96 << 20
	sparkleNS    = "http://www.andymatuschak.org/xml-namespaces/sparkle"
)

var (
	versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	digestPattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	errUpstream    = errors.New("无法读取 SpareMill 的 GitHub 发布，请检查网络或稍后重试。")
	errUnavailable = errors.New("暂时无法公开访问 rx1223/sparemill，请稍后重试。")
	errNoRelease   = errors.New("SpareMill 发布页暂时没有此应用的签名更新。")
	errMetadata    = errors.New("更新清单与该版本的安装文件不匹配")
)

// RateLimitError supplies the earliest retry time requested by the server.
// A zero RetryAt asks the scheduling layer to use its normal backoff.
type RateLimitError struct {
	RetryAt time.Time
}

func (*RateLimitError) Error() string {
	return "GitHub 暂时限制了更新检查，请稍后再试。"
}

func retryTime(h http.Header, now time.Time) time.Time {
	var retry time.Time
	raw := strings.TrimSpace(h.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil && seconds > 0 {
		retry = now.Add(time.Duration(seconds) * time.Second)
	} else if date, err := http.ParseTime(raw); err == nil && date.After(now) {
		retry = date
	}
	if epoch, err := strconv.ParseInt(strings.TrimSpace(h.Get("X-RateLimit-Reset")), 10, 64); err == nil {
		reset := time.Unix(epoch, 0).UTC()
		if reset.After(now) && reset.After(retry) && reset.Year() <= 9999 {
			retry = reset
		}
	}
	return retry
}

// One static document per role keeps each check atomic across Pages deployments.
// The original signed XML is base64 so no re-serialization can change its bytes.
type index struct {
	Schema        int    `json:"schema"`
	RepositoryID  int64  `json:"repository_id"`
	Role          string `json:"role"`
	Version       string `json:"version"`
	ArchiveSize   int64  `json:"archive_size"`
	ArchiveSHA256 string `json:"archive_sha256"`
	AppcastSHA256 string `json:"appcast_sha256"`
	AppcastBase64 string `json:"appcast_base64"`
}

type asset struct {
	Name, Digest string
	Size         int64
}

type edition struct {
	archive asset
	feed    []byte
	version string
	// Sparkle may issue multiple byte-range requests for one download.
	mu      sync.Mutex
	payload []byte
	limited *RateLimitError
}

type repository struct {
	client *http.Client
}

func newRepository(transport http.RoundTripper) *repository {
	return &repository{client: &http.Client{Transport: transport, Timeout: 75 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// Public reads only. Never use a Runner, GitHub App, CLI or CI credential.
func (g *repository) get(ctx context.Context, address string, archive bool, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errUpstream
	}
	if archive {
		req.Header.Set("Accept", "application/octet-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	res, err := g.client.Do(req)
	if err != nil {
		return nil, errUpstream
	}
	if archive && res.StatusCode == http.StatusFound {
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
	if !archive && res.StatusCode == http.StatusNotFound {
		return nil, errUnavailable
	}
	if res.StatusCode == http.StatusTooManyRequests || (res.StatusCode == http.StatusForbidden &&
		(res.Header.Get("X-RateLimit-Remaining") == "0" || res.Header.Get("Retry-After") != "")) {
		return nil, &RateLimitError{RetryAt: retryTime(res.Header, time.Now())}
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

func digestMatches(data []byte, want string) bool {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == want
}

func (g *repository) scan(ctx context.Context, role string) (*edition, error) {
	if role != "runner" && role != "coordinator" {
		return nil, errNoRelease
	}
	data, err := g.get(ctx, pagesBase+role+".json", false, maxIndex)
	if err != nil {
		return nil, err
	}
	var m index
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&m) != nil || dec.Decode(new(any)) != io.EOF ||
		m.Schema != 1 || m.RepositoryID != repositoryID || m.Role != role || !versionPattern.MatchString(m.Version) ||
		m.ArchiveSize <= 0 || m.ArchiveSize > maxArchive || !digestPattern.MatchString(m.ArchiveSHA256) {
		return nil, errMetadata
	}
	archive := asset{Name: "sparemill-" + role + "-macos-universal.zip", Size: m.ArchiveSize, Digest: m.ArchiveSHA256}
	feed, err := base64.StdEncoding.Strict().DecodeString(m.AppcastBase64)
	if err != nil || len(feed) > maxFeed || !digestMatches(feed, m.AppcastSHA256) || !validFeed(feed, m.Version, archive) {
		return nil, errMetadata
	}
	return &edition{feed: feed, archive: archive, version: m.Version}, nil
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
	if e.limited != nil {
		return nil, e.limited
	}
	// Neither the JSON nor the XML can supply an arbitrary download URL.
	b, err := g.get(ctx, downloadBase+"v"+e.version+"/"+e.archive.Name, true, e.archive.Size)
	if err != nil {
		errors.As(err, &e.limited)
		return nil, err
	}
	if int64(len(b)) != e.archive.Size || !digestMatches(b, e.archive.Digest) {
		return nil, errMetadata
	}
	e.payload = b
	return b, nil
}
