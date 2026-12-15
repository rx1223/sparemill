// Package deviceapi connects outbound-only devices to the coordinator.
package deviceapi

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rx1223/sparemill/internal/protocol"
	"github.com/rx1223/sparemill/internal/store"
)

type Device struct {
	ID   string
	Name string
	Hash string
}
type Registry struct {
	checks       sync.Map // Short-lived, independent self-checks for this device API.
	mu           sync.Mutex
	path         string
	devices      []Device
	invitations  []invitationRecord
	panelCodes   map[string]string // Only re-display codes issued by this running local panel.
	latestBatch  string
	now          func() time.Time
	observations map[string]DeviceSnapshot
	history      []LeaseEvidence
	evidencePath string
}

func Open(dir string) (*Registry, error) {
	r := &Registry{now: time.Now, panelCodes: make(map[string]string), path: filepath.Join(dir, "devices.json"), observations: make(map[string]DeviceSnapshot), evidencePath: filepath.Join(dir, "lease-evidence.json")}
	if err := store.Load(r.evidencePath, &r.history); err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if err := store.Load(r.path, &raw); err != nil {
		return nil, err
	}
	if len(raw) > 0 && !bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
			// Earlier versions stored only the device list.
			if err := json.Unmarshal(raw, &r.devices); err != nil {
				return nil, err
			}
		} else {
			var state registryFile
			if err := json.Unmarshal(raw, &state); err != nil {
				return nil, err
			}
			if state.Version != 1 {
				return nil, errors.New("无法识别设备注册文件版本")
			}
			r.devices, r.invitations = state.Devices, state.Invitations
		}
	}
	return r, nil
}
func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// save commits invitation consumption and the new credential in one replacement.
func (r *Registry) save(devices []Device, invitations []invitationRecord) error {
	if err := store.Save(r.path, registryFile{1, devices, invitations}); err != nil {
		return err
	}
	r.devices, r.invitations = devices, invitations
	return nil
}

func (r *Registry) pair(req protocol.PairRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	hash := digest(req.Code)
	for i, entry := range r.invitations {
		if entry.status(now) != "pending" || subtle.ConstantTimeCompare([]byte(entry.CodeHash), []byte(hash)) != 1 {
			continue
		}
		name := strings.TrimSpace(req.Name)
		if name == "" || len(name) > 100 {
			return "", errors.New("invalid device name")
		}
		token := store.Secret(32)
		d := Device{ID: store.Secret(12), Name: name, Hash: digest(token)}
		devices := append(slices.Clone(r.devices), d)
		entries := slices.Clone(r.invitations)
		entries[i].Status, entries[i].CodeHash, entries[i].DeviceName = "used", "", name
		if err := r.save(devices, entries); err != nil {
			return "", err
		}
		delete(r.panelCodes, entry.ID)
		return token, nil
	}
	return "", errors.New("invalid invitation")
}
func (r *Registry) device(token string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	hash := digest(token)
	for _, d := range r.devices {
		if subtle.ConstantTimeCompare([]byte(d.Hash), []byte(hash)) == 1 {
			return d.ID
		}
	}
	return ""
}

// HasDevice reports whether a device is still paired.
func (r *Registry) HasDevice(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.ContainsFunc(r.devices, func(d Device) bool { return d.ID == id })
}
func (r *Registry) List() []Device {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := slices.Clone(r.devices)
	for i := range out {
		out[i].Hash = ""
	}
	return out
}
func (r *Registry) Revoke(id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	updated := slices.DeleteFunc(slices.Clone(r.devices), func(d Device) bool { return d.ID == id })
	if len(updated) == len(r.devices) {
		return false, nil
	}
	if err := r.save(updated, r.invitations); err != nil {
		return false, err
	}
	delete(r.observations, id)
	return true, nil
}
