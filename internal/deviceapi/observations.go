package deviceapi

import (
	"errors"
	"slices"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

const presenceTTL = 45 * time.Second
const maxHistory = 1024

type DeviceSnapshot struct {
	ID, Name, State, Arch string
	CPUs, MemoryMiB       int
	CapacityKnown         bool
	Docker                bool
	MaxRunners            int
	LastSeen              time.Time
	Sharing               *protocol.Sharing
	sharingAt             time.Time // Claim polls and renewals don't refresh host metrics.
}

type LeaseEvidence struct {
	Repository                                                        string `json:",omitempty"`
	LeaseID, DeviceID, DeviceName, Arch                               string
	CPUs, MemoryMiB                                                   int `json:",omitempty"`
	RunnerID                                                          int64
	ClaimedAt, AcceptedAt, VMCreatedAt, RunnerStartingAt, VMDeletedAt time.Time
	RunnerInterruptedAt                                               time.Time
}

// Available reports current capacity for a new guest, never the configured sharing ceiling.
func (d DeviceSnapshot) Available(now time.Time) bool {
	return d.State == "available" && d.CapacityKnown && d.CPUs > 0 && d.MemoryMiB > 0 &&
		!d.LastSeen.IsZero() && now.Sub(d.LastSeen) < presenceTTL
}

func (r *Registry) Snapshots(now time.Time) []DeviceSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	results := make([]DeviceSnapshot, 0, len(r.devices))
	for _, d := range r.devices {
		view := r.observations[d.ID]
		view.ID, view.Name = d.ID, d.Name
		if view.LastSeen.IsZero() || now.Sub(view.LastSeen) >= presenceTTL {
			view.State, view.CapacityKnown = "unknown", false
		}
		if view.Sharing != nil {
			if now.Sub(view.sharingAt) >= presenceTTL || view.CPUs > view.Sharing.MaxCPUs || view.MemoryMiB > view.Sharing.MaxMemoryMiB {
				view.Sharing = nil
			} else {
				sharing := *view.Sharing
				// Claims and renewals may have changed the outstanding offer.
				sharing.CPUs, sharing.MemoryMiB = 0, 0
				if view.State == "available" && view.CapacityKnown {
					sharing.CPUs, sharing.MemoryMiB = view.CPUs, view.MemoryMiB
				}
				view.Sharing = &sharing
			}
		}
		results = append(results, view)
	}
	return results
}

func (r *Registry) Evidence(leaseID string) (LeaseEvidence, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.history) - 1; i >= 0; i-- {
		if r.history[i].LeaseID == leaseID {
			return r.history[i], true
		}
	}
	return LeaseEvidence{}, false
}

func validOffer(o protocol.Offer) bool {
	return o.MaxRunners >= 0 && o.MaxRunners <= protocol.MaxSlots && o.CPUs >= 0 && o.MemoryMiB >= 0 && (o.Arch == "arm64" || o.Arch == "x64")
}

func validHeartbeat(h protocol.Heartbeat) bool {
	if !validOffer(h.Offer) {
		return false
	}
	if s := h.Sharing; s != nil {
		if s.CPUs < 0 || s.CPUs > s.MaxCPUs || s.MemoryMiB < 0 || s.MemoryMiB > s.MaxMemoryMiB {
			return false
		}
		// Never surface arbitrary device text as a host activity diagnostic.
		switch s.Reason {
		case "", "cpu", "memory", "swap", "thermal", "activity", "recovery", "sampling", "unavailable":
		default:
			return false
		}
	}
	switch h.State {
	case "available", "paused", "draining", "busy", "recovering", "error":
		return true
	}
	return protocol.AdmissionBlocked(h.State)
}

func (r *Registry) observe(device string, h protocol.Heartbeat) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now().UTC()
	view := DeviceSnapshot{Docker: h.Docker, MaxRunners: max(1, h.MaxRunners), State: h.State, Arch: h.Arch, CPUs: h.CPUs, MemoryMiB: h.MemoryMiB, CapacityKnown: h.CapacityKnown, LastSeen: now}
	if h.Sharing != nil {
		sharing := *h.Sharing
		view.Sharing, view.sharingAt = &sharing, now
	}
	if h.State == protocol.WaitingForLoad {
		view.CPUs, view.MemoryMiB, view.CapacityKnown = 0, 0, false
	}
	r.observations[device] = view
}

// Claims have no Sharing field. Keep the last heartbeat's explanation until
// it expires, but use only the current offer when matching a job. A late poll
// must not overwrite a load pause that arrived while the request was in flight.
func (r *Registry) observeOffer(device string, o protocol.Offer, busy bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.observations[device]
	now := time.Now().UTC()
	if v.State == protocol.WaitingForLoad && now.Sub(v.LastSeen) < presenceTTL {
		return false
	}
	v.Docker, v.MaxRunners, v.Arch, v.LastSeen = o.Docker, max(1, o.MaxRunners), o.Arch, now
	v.State, v.CPUs, v.MemoryMiB, v.CapacityKnown = "available", o.CPUs, o.MemoryMiB, true
	if busy {
		v.State, v.CPUs, v.MemoryMiB, v.CapacityKnown = "busy", 0, 0, false
	}
	r.observations[device] = v
	return true
}

// A v0.1 worker has no explicit heartbeat. Its successful renewal is still
// evidence it received this credential and is online, holding the single slot.
func (r *Registry) renewed(device, leaseID string) {
	_ = r.progress(device, protocol.Progress{LeaseID: leaseID, Stage: protocol.Accepted})
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.observations[device]
	if current.State == "busy" || current.LastSeen.IsZero() || time.Since(current.LastSeen) >= presenceTTL {
		current.State = "busy"
		current.CapacityKnown = false
		current.LastSeen = time.Now().UTC()
		r.observations[device] = current
	}
}

func (r *Registry) registerClaim(device string, l *protocol.Lease, arch string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.devices {
		if d.ID != device {
			continue
		}
		// Keep the most recent claims on disk, independently of the scheduler's TTL.
		begin := max(0, len(r.history)+1-maxHistory)
		next := append(slices.Clone(r.history[begin:]), LeaseEvidence{
			Repository: l.Repository, LeaseID: l.ID, DeviceID: device, DeviceName: d.Name, RunnerID: l.RunnerID, Arch: arch,
			CPUs: l.CPUs, MemoryMiB: l.MemoryMiB, ClaimedAt: time.Now().UTC(),
		})
		if err := store.Save(r.evidencePath, next); err != nil {
			return err
		}
		r.history = next
		return nil
	}
	return errors.New("device was revoked")
}

var errUnknownLease = errors.New("no matching lease for this device")

func (r *Registry) progress(device string, p protocol.Progress) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.history) - 1; i >= 0; i-- {
		e := r.history[i]
		if e.LeaseID != p.LeaseID || e.DeviceID != device {
			continue
		}
		var stage *time.Time
		switch p.Stage {
		case protocol.Accepted:
			stage = &e.AcceptedAt
		case protocol.VMCreated:
			stage = &e.VMCreatedAt
		case protocol.RunnerStarting:
			stage = &e.RunnerStartingAt
		case protocol.RunnerInterrupted:
			stage = &e.RunnerInterruptedAt
		case protocol.VMDeleted:
			stage = &e.VMDeletedAt
		default:
			return errors.New("invalid stage")
		}
		if !stage.IsZero() {
			return nil
		}
		*stage = time.Now().UTC()
		prev := r.history[i]
		r.history[i] = e
		if err := store.Save(r.evidencePath, r.history); err != nil {
			r.history[i] = prev
			return err
		}
		return nil
	}
	return errUnknownLease
}
