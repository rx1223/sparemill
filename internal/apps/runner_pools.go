package apps

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rx1223/sparemill/internal/coordinator"
	"github.com/rx1223/sparemill/internal/deviceapi"
	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

// Members are pairing IDs. A replacement Mac with the same display name must
// be explicitly added to each pool after pairing.
type runnerPool struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Devices []string `json:"devices"`
}

const (
	allDevices = "all"
	noDevices  = "none"
)

var (
	errPoolChanged = errors.New("Runner 池 已更改，请刷新后重试")
	errPoolEmpty   = errors.New("此仓库没有获准接单的设备，请检查 Runner 池。")
)

func normalizePoolID(id string) string {
	if id == "" { // Legacy repositories allowed every paired device.
		return allDevices
	}
	return id
}

func (s repositorySet) poolIndex(id string) int {
	return slices.IndexFunc(s.Pools, func(p runnerPool) bool { return p.ID == id })
}

func (s repositorySet) validPool(id string) bool {
	return id == allDevices || id == noDevices || id != "" && s.poolIndex(id) >= 0
}

func (s repositorySet) validatePools() error {
	ids, names := map[string]bool{}, map[string]bool{}
	for _, p := range s.Pools {
		name := strings.ToLower(p.Name)
		if !slotPattern.MatchString(p.ID) || ids[p.ID] || names[name] || !validPoolName(name) {
			return errors.New("Invalid runner pool")
		}
		ids[p.ID], names[name] = true, true
	}
	for _, r := range s.Repositories {
		if !s.validPool(normalizePoolID(r.PoolID)) {
			return errors.New("Unknown repository runner pool")
		}
	}
	return nil
}

// A missing panel, absent pool or empty membership all deny new leases.
func (s repositorySet) poolFor(c *control) runnerPool {
	for _, r := range s.Repositories {
		if r.panel != c {
			continue
		}
		id := normalizePoolID(r.PoolID)
		if id == allDevices || id == noDevices {
			return runnerPool{ID: id}
		}
		if index := s.poolIndex(id); index >= 0 {
			return s.Pools[index]
		}
		break
	}
	return runnerPool{ID: noDevices}
}

func (c *control) assignedPool() runnerPool {
	if c.hub == nil {
		return runnerPool{ID: allDevices}
	}
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	return c.hub.state.poolFor(c)
}

func (p runnerPool) Contains(id string) bool {
	return p.ID == allDevices || p.ID != noDevices && slices.Contains(p.Devices, id)
}

func (p runnerPool) eligible(hosts []deviceapi.DeviceSnapshot) []deviceapi.DeviceSnapshot {
	if p.ID == allDevices {
		return hosts
	}
	out := make([]deviceapi.DeviceSnapshot, 0, len(p.Devices))
	for _, d := range hosts {
		if p.Contains(d.ID) {
			out = append(out, d)
		}
	}
	return out
}

// MaintainJobs also calls this while control.mu may be held by stopMaintain.
// Read only the immutable panel identity and the hub's current policy.
func (c *control) eligibleDevices(now time.Time) []deviceapi.DeviceSnapshot {
	return c.assignedPool().eligible(c.reg.Snapshots(now))
}

// Limit planning to this repository's pool. Offers reflect free CPU and
// memory, but MaxRunners is a host-wide ceiling, not a free slot count.
// This repository's reservations are checked again inside the claim lock.
func (c *control) schedulingFleet(device string, offer protocol.Offer) coordinator.Fleet {
	fleet := coordinator.Fleet{Peers: c.eligibleDevices(time.Now())}
	if c.hub == nil {
		return fleet
	}
	state := c.hub.snapshot()
	for _, r := range state.Repositories {
		e := r.panel.routing.Load()
		if r.panel == c || e == nil {
			continue
		}
		fleet.OccupiedElsewhere += e.ReservationsFor(device, c.reg)
		if !r.Paused && !state.blocked(r.GitHubID) && state.poolFor(r.panel).Contains(device) && e.HasDemand(device, offer) {
			fleet.CompetingDemand = true
		}
		for i := range fleet.Peers {
			d := &fleet.Peers[i]
			if d.ID == device || d.State != "available" || !d.CapacityKnown {
				continue
			}
			d.MaxRunners -= e.ReservationsFor(d.ID, c.reg)
			if d.MaxRunners <= 0 {
				d.CapacityKnown = false
			}
		}
	}
	return fleet
}

func (p runnerPool) paired(reg *deviceapi.Registry) runnerPool {
	members := make([]string, 0, len(p.Devices))
	for _, id := range p.Devices {
		if reg.HasDevice(id) {
			members = append(members, id)
		}
	}
	p.Devices = members
	return p
}

func (h *repositoryHub) poolViews() []runnerPool {
	out := []runnerPool{}
	if h != nil {
		for _, p := range h.snapshot().Pools {
			out = append(out, p.paired(h.reg))
		}
	}
	return out
}

func validPoolName(name string) bool {
	switch strings.ToLower(name) {
	case "", allDevices, noDevices, "all devices", "no devices", "所有设备", "无设备":
		return false
	}
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 64 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func poolDevices(input string) []string {
	ids := strings.FieldsFunc(input, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	slices.Sort(ids)
	return ids
}

// Pool changes are serialized with repository edits. Wait for admissions
// already in progress without holding hub.mu. Renew and Finish bypass this
// gate so existing jobs can still report teardown after losing access.
func (h *repositoryHub) poolAction(action string, f map[string]string) error {
	h.edit.Lock()
	defer h.edit.Unlock()
	h.poolGate.Lock()
	defer h.poolGate.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	next := h.copyLocked()
	id := f["id"]
	switch action {
	case "pool-assign":
		r := next.find(id)
		if id == "" || r == nil || r.Draining {
			return errChanged
		}
		if old, ok := f["previous_pool_id"]; ok && old != normalizePoolID(r.PoolID) {
			return errPoolChanged
		}
		if !next.validPool(f["pool_id"]) {
			return errPoolChanged
		}
		r.PoolID = f["pool_id"]
	case "pool-save", "pool-delete":
		index := next.poolIndex(id)
		if id != "" || action == "pool-delete" {
			if index < 0 {
				return errPoolChanged
			}
			p := next.Pools[index].paired(h.reg)
			if name, ok := f["previous_name"]; ok && name != p.Name {
				return errPoolChanged
			}
			if members, ok := f["previous_devices"]; ok && !slices.Equal(poolDevices(members), p.Devices) {
				return errPoolChanged
			}
		}
		if action == "pool-delete" {
			for _, r := range next.Repositories {
				if r.PoolID == id {
					return errors.New("请先为使用此 Runner 池 的仓库选择其他设备范围")
				}
			}
			next.Pools = slices.Delete(next.Pools, index, index+1)
			break
		}
		name := strings.TrimSpace(f["name"])
		if !validPoolName(name) {
			return errors.New("请输入 1–64 个字符的有效 Runner 池 名称，不能使用保留名称")
		}
		for _, p := range next.Pools {
			if p.ID != id && strings.EqualFold(name, p.Name) {
				return errors.New("Runner 池 名称已存在")
			}
		}
		members, ok := f["devices"]
		if !ok {
			return errors.New("请明确指定 Runner 池 的设备列表，可以为空")
		}
		p := runnerPool{ID: id, Name: name, Devices: poolDevices(members)}
		for i, member := range p.Devices {
			if !h.reg.HasDevice(member) || i > 0 && p.Devices[i-1] == member {
				return errors.New("请选择已配对的设备，每台设备只能选择一次")
			}
		}
		if id == "" {
			p.ID = store.Secret(18)
			next.Pools = append(next.Pools, p)
		} else {
			next.Pools[index] = p
		}
	default:
		return errors.New("无效的 Runner 池 操作")
	}
	return h.commitLocked(next)
}
