package coordinator

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
)

func TestClaimOfferSameDeviceSlotsAndDocker(t *testing.T) {
	ctx := context.Background()
	f, c := newFixture(t)
	jobs := []githubWorkflowJob{
		{ID: 41, Status: "queued", Labels: []string{"sparemill-arm64"}},
		{ID: 42, Status: "queued", Labels: []string{"sparemill-arm64"}},
		{ID: 43, Status: "queued", Labels: []string{"sparemill-arm64"}},
	}
	prepare := func(c *Coordinator) {
		c.settings.Docker = true
		c.api.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.Path, "/runs/5/jobs") {
				return queueReply(200, map[string]any{"jobs": jobs}), nil
			}
			return f.reply(r)
		})
	}
	prepare(c)
	offer := protocol.Offer{Arch: "arm64", CPUs: 4, MemoryMiB: 6144, MaxRunners: 2}
	denied := func(o protocol.Offer) {
		t.Helper()
		before := f.registrations
		if l, err := c.ClaimOffer(ctx, "mac", o); err != nil || l != nil || f.registrations != before {
			t.Fatalf("ineligible offer %+v registered a runner, err=%v", o, err)
		}
	}
	claim := func(o protocol.Offer) *protocol.Lease {
		t.Helper()
		l, err := c.ClaimOffer(ctx, "mac", o)
		if err != nil || l == nil || !l.Docker || l.CPUs != 2 || l.MemoryMiB != 3072 {
			t.Fatalf("missing correctly sized Docker lease, err=%v", err)
		}
		return l
	}
	check := func(want LeaseState) {
		t.Helper()
		q, err := c.Queue(ctx)
		if err != nil || len(q.Jobs) == 0 || !q.Jobs[0].Docker || q.Devices["mac"] != want {
			t.Fatalf("queue diagnostics %+v, want %+v, err=%v", q, want, err)
		}
	}
	denied(offer) // Even a large machine must advertise Docker.
	offer.Docker = true
	first := claim(offer)
	denied(protocol.Offer{Arch: "arm64", CPUs: 2, MemoryMiB: 3072, Docker: true}) // Legacy single slot.
	offer.CPUs, offer.MemoryMiB = 2, 3071
	denied(offer) // A spare slot cannot make up for too little free RAM.
	offer.MemoryMiB++
	second := claim(offer)
	if first.ID == second.ID || first.RunnerID == second.RunnerID {
		t.Fatal("slots shared the same JIT registration")
	}
	denied(offer)
	check(LeaseState{Arch: "arm64", Occupied: 2})

	// A restart must preserve both slots. A mixed preparing/running device
	// reports the running job independent of reservation map iteration order.
	c = f.open()
	prepare(c)
	denied(offer)
	f.now = f.now.Add(scanInterval + time.Second)
	jobs[0].Status, jobs[0].RunnerID = "in_progress", first.RunnerID
	check(LeaseState{Arch: "arm64", Occupied: 2, Busy: true})
	if err := c.Finish(ctx, "mac", first.ID); err != nil {
		t.Fatal(err)
	}
	denied(offer)
	check(LeaseState{Arch: "arm64", Occupied: 2, Retiring: true})
	if err := c.reap(ctx); err != nil {
		t.Fatal(err)
	}
	check(LeaseState{Arch: "arm64", Occupied: 1})
	claim(offer)
	if f.registrations != 3 || c.Active() != 2 {
		t.Fatalf("registrations=%d active=%d", f.registrations, c.Active())
	}
}
