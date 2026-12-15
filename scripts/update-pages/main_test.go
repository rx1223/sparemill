package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"
)

func TestMirrorOnlyVerifiedPairs(t *testing.T) {
	key, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(data []byte) string { return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, data)) }
	zip := []byte("zip")
	for _, role := range []string{"runner", "coordinator"} {
		xml := []byte(fmt.Sprintf(`<rss xmlns:sparkle="http://www.andymatuschak.org/xml-namespaces/sparkle"><channel><item><sparkle:version>1.2.3</sparkle:version><enclosure url="sparemill-%s-macos-universal.zip" length="3" sparkle:edSignature="%s"/></item></channel></rss>`, role, sign(zip)))
		feed := append(xml, fmt.Sprintf("<!-- sparkle-signatures:\nedSignature: %s\nlength: %d\n-->\n", sign(xml), len(xml))...)
		data, err := build(key, role, "1.2.3", feed, zip)
		if err != nil {
			t.Fatal(err)
		}
		var got manifest
		if err := json.Unmarshal(data, &got); err != nil || !bytes.Equal(got.Feed, feed) || got.Role != role || len(got.Digest) != 64 {
			t.Fatal("changed signed bytes or metadata")
		}
		for _, bad := range [][]byte{xml, bytes.Replace(feed, []byte("rss"), []byte("rss "), 1), append(bytes.Clone(feed), '!')} {
			if _, err := build(key, role, "1.2.3", bad, zip); err == nil {
				t.Fatal("accepted invalid appcast")
			}
		}
		if _, err := build(key, role, "1.2.3", feed, []byte("bad")); err == nil {
			t.Fatal("accepted modified zip")
		}
		if _, err := build(key, role, "2.3.4", feed, zip); err == nil {
			t.Fatal("accepted wrong version")
		}
		other := map[string]string{"runner": "coordinator", "coordinator": "runner"}[role]
		if _, err := build(key, other, "1.2.3", feed, zip); err == nil {
			t.Fatal("accepted wrong app")
		}
	}
}
