// Command update-pages builds a static mirror of the two signed Sparkle feeds.
// Only its output directory is uploaded. ZIPs stay on GitHub Releases.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const publicKey = "R/KrQQ7nF2y9hMMrt+hZHcfBfKP/Frpa24tOGLVvtg8="

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var footerRE = regexp.MustCompile(`^<!-- sparkle-signatures:\nedSignature: ([A-Za-z0-9+/=]+)\nlength: ([0-9]+)\n-->\s*$`)

type manifest struct {
	Schema     int    `json:"schema"`
	RepoID     int    `json:"repository_id"`
	Role       string `json:"role"`
	Version    string `json:"version"`
	Size       int    `json:"archive_size"`
	Digest     string `json:"archive_sha256"`
	FeedDigest string `json:"appcast_sha256"`
	Feed       []byte `json:"appcast_base64"`
}

func verify(key ed25519.PublicKey, data []byte, encoded string) bool {
	sig, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && ed25519.Verify(key, data, sig)
}

func build(key ed25519.PublicKey, role, version string, feed, zip []byte) ([]byte, error) {
	if !versionRE.MatchString(version) || (role != "runner" && role != "coordinator") || len(zip) == 0 || len(zip) > 96<<20 || len(feed) > 128<<10 {
		return nil, errors.New("invalid release inputs")
	}
	// Sparkle signs the exact bytes preceding its signature comment.
	start := bytes.LastIndex(feed, []byte("<!-- sparkle-signatures:"))
	if start < 0 {
		return nil, errors.New("missing Sparkle signature")
	}
	m := footerRE.FindSubmatch(feed[start:])
	if m == nil || string(m[2]) != strconv.Itoa(start) || !verify(key, feed[:start], string(m[1])) {
		return nil, errors.New("invalid appcast signature")
	}
	var doc struct {
		Items []struct {
			Version string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle version"`
			Files   []struct {
				Name string `xml:"url,attr"`
				Size int    `xml:"length,attr"`
				Sig  string `xml:"http://www.andymatuschak.org/xml-namespaces/sparkle edSignature,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	if xml.Unmarshal(feed, &doc) != nil || len(doc.Items) != 1 || doc.Items[0].Version != version || len(doc.Items[0].Files) != 1 {
		return nil, errors.New("appcast does not match release")
	}
	file := doc.Items[0].Files[0]
	if file.Name != "sparemill-"+role+"-macos-universal.zip" || file.Size != len(zip) || !verify(key, zip, file.Sig) {
		return nil, errors.New("invalid app archive or signature")
	}
	return json.Marshal(manifest{Schema: 1, RepoID: 1497099499, Role: role, Version: version, Size: len(zip),
		Digest: fmt.Sprintf("%x", sha256.Sum256(zip)), FeedDigest: fmt.Sprintf("%x", sha256.Sum256(feed)), Feed: feed})
}

func publish(tag, source, out string) error {
	version, ok := strings.CutPrefix(tag, "v")
	if !ok || !versionRE.MatchString(version) {
		return errors.New("expected vX.Y.Z release tag")
	}
	key, err := base64.StdEncoding.DecodeString(publicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("invalid publishing key")
	}
	docs := make(map[string][]byte)
	for _, role := range []string{"runner", "coordinator"} {
		b, err := os.ReadFile(filepath.Join(source, "appcast-"+role+".xml"))
		if err != nil {
			return err
		}
		z, err := os.ReadFile(filepath.Join(source, "sparemill-"+role+"-macos-universal.zip"))
		if err != nil {
			return err
		}
		doc, err := build(key, role, version, b, z)
		if err != nil {
			return fmt.Errorf("%s: %w", role, err)
		}
		docs[role] = doc
	}
	if err := os.Mkdir(out, 0755); err != nil {
		return err
	}
	dir := filepath.Join(out, "updates")
	if err := os.Mkdir(dir, 0755); err != nil {
		return err
	}
	for role, data := range docs {
		if err := os.WriteFile(filepath.Join(dir, role+".json"), data, 0644); err != nil {
			return err
		}
	}
	index := `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>SpareMill updates</title><main><h1>SpareMill ` + tag + `</h1><a href="https://github.com/rx1223/sparemill/releases/tag/` + tag + `">Release notes and downloads · 发布说明与下载</a></main></html>`
	return os.WriteFile(filepath.Join(out, "index.html"), []byte(index), 0644)
}

func main() {
	if len(os.Args) != 4 && len(os.Args) != 5 {
		log.Fatal("usage: update-pages vX.Y.Z release-dir new-site-dir [docs-dir]")
	}
	if err := publish(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) == 5 {
		if err := publishWatch(os.Args[4], os.Args[3]); err != nil {
			log.Fatal(err)
		}
		icons := filepath.Join(filepath.Dir(os.Args[4]), "scripts", "macos", "icons")
		if err := publishHome(os.Args[1], os.Args[3], icons); err != nil {
			log.Fatal(err)
		}
	}
}
