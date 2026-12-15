package deviceapi

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

func TestIndependentInvitationsSurviveRestartAndSingleUse(t *testing.T) {
	dir := t.TempDir()
	if err := store.Save(filepath.Join(dir, "devices.json"), []Device{{ID: "existing", Name: "Original", Hash: digest("legacy-token")}}); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const address = "https://pool.example"
	batch, issued, err := r.IssueInvitations([]string{"Amy", "Ben", "Cao", "Dan"}, address, "x64", true)
	if err != nil || len(r.PanelBatch(batch)) != 4 {
		t.Fatalf("batch issue: %v", err)
	}
	otherBatch, _, err := r.IssueInvitations([]string{"Eva"}, address, "", true)
	if err != nil || otherBatch == batch || len(r.PanelBatch(batch)) != 4 {
		t.Fatal("second batch replaced previous invitations", err)
	}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range issued {
		if v.Text() != address+" "+v.Code || strings.Contains(string(raw), v.Code) {
			t.Fatal("leaked or malformed invitation")
		}
	}
	// Reopening never needs a saved plaintext pairing code. Old device
	// credentials still authenticate after the file format migrates.
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r.device("legacy-token") != "existing" || len(r.PanelBatch(batch)) != 0 || len(r.Invitations()) != 5 {
		t.Fatal("bad restart state")
	}
	first := issued[0]
	var successes atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := r.pair(protocol.PairRequest{Name: "Amy's Mac", Code: first.Code}); e == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || len(r.List()) != 2 {
		t.Fatal("concurrent invitation reuse")
	}
	if _, _, err := r.Reissue(first.ID, true); err == nil {
		t.Fatal("reissued already paired invitation")
	}
	_, next, err := r.Reissue(issued[1].ID, true)
	if err != nil || next.ID == issued[1].ID || next.Recipient != "Ben" || next.Arch != "x64" || next.Address != address {
		t.Fatalf("replacement invalid: %v", err)
	}
	if err := r.RevokeInvite(issued[1].ID); err == nil {
		t.Fatal("stale revoke accepted")
	}
	if _, err := r.pair(protocol.PairRequest{Name: "Stale", Code: issued[1].Code}); err == nil {
		t.Fatal("reused superseded code")
	}
	if err := r.RevokeInvite(issued[2].ID); err != nil {
		t.Fatal(err)
	}
	r, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		code string
		ok   bool
	}{{first.Code, false}, {next.Code, true}, {issued[2].Code, false}, {issued[3].Code, true}} {
		_, err := r.pair(protocol.PairRequest{Name: "Device", Code: test.code})
		if (err == nil) != test.ok {
			t.Fatalf("incorrect pairing outcome: %v", err)
		}
	}
	for _, i := range r.Invitations() {
		if i.ID == first.ID && (i.Status != "used" || i.DeviceName != "Amy's Mac") || i.ID == issued[2].ID && i.Status != "revoked" {
			t.Fatal("incorrect status", i)
		}
	}
}

func TestInvitationExpirationBoundaryAndAtomicWriteFailure(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r.now = func() time.Time { return now }
	batch, issued, err := r.IssueInvitations([]string{"One", "Two"}, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	path := r.path
	r.path = filepath.Join(dir, "absent", "devices.json")
	req := protocol.PairRequest{Name: "First", Code: issued[0].Code}
	if _, err := r.pair(req); err == nil || len(r.devices) != 0 || len(r.PanelBatch(batch)) != 2 {
		t.Fatal("failed transaction consumed code or added device")
	}
	if _, _, err := r.Reissue(issued[0].ID, true); err == nil || len(r.PanelBatch(batch)) != 2 {
		t.Fatal("failed reissue invalidated original")
	}
	r.path = path
	if _, err := r.pair(req); err != nil {
		t.Fatal(err)
	}
	now = issued[1].ExpiresAt
	if len(r.PanelBatch(batch)) != 0 {
		t.Fatal("expired code displayed")
	}
	if _, err := r.pair(protocol.PairRequest{Name: "Late", Code: issued[1].Code}); err == nil {
		t.Fatal("accepted expired code")
	}
	_, replacement, err := r.Reissue(issued[1].ID, false)
	if err != nil || !replacement.ExpiresAt.Equal(now.Add(10*time.Minute)) {
		t.Fatal("expired invitation reissue failed", err)
	}
	if len(r.PanelBatch("")) != 0 {
		t.Fatal("CLI code became visible on panel")
	}
}
