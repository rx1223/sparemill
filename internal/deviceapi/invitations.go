package deviceapi

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rx1223/sparemill/internal/store"
)

const MaxInviteBatch = 50
const inviteTTL = 10 * time.Minute

type registryFile struct {
	Version     int
	Devices     []Device
	Invitations []invitationRecord
}

// Invitation is safe for the local status page and CLI listings.
type Invitation struct {
	CanCopy    bool      `json:"-"`
	ID         string    `json:"id"`
	Recipient  string    `json:"recipient,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
	Status     string    `json:"status"`
	DeviceName string    `json:"device_name,omitempty"`
	Arch       string    `json:"arch,omitempty"`
}

func (i Invitation) DisplayName() string {
	if i.Recipient != "" {
		return i.Recipient
	}
	return "邀请 " + i.ID[:min(6, len(i.ID))]
}
func (i Invitation) StateText() string {
	switch i.Status {
	case "used":
		return "已加入"
	case "revoked":
		return "已撤销"
	case "expired":
		return "已过期"
	default:
		return "待加入"
	}
}

type invitationRecord struct {
	Invitation
	CodeHash string `json:"code_hash,omitempty"`
	Address  string `json:"address,omitempty"`
	Batch    string `json:"batch"`
}

func (i invitationRecord) status(now time.Time) string {
	if i.Status == "pending" && !now.Before(i.ExpiresAt) {
		return "expired"
	}
	return i.Status
}

type IssuedInvite struct {
	Invitation
	Code    string `json:"code"`
	Address string `json:"address,omitempty"`
}

func (i IssuedInvite) Text() string {
	if i.Address == "" {
		return i.Code
	}
	return i.Address + " " + i.Code
}

func newInvitation(now time.Time, recipient, address, arch, batch string) (invitationRecord, IssuedInvite) {
	info := Invitation{ID: store.Secret(12), Recipient: recipient, ExpiresAt: now.Add(inviteTTL), Status: "pending", Arch: arch}
	code := store.Secret(18)
	return invitationRecord{info, digest(code), address, batch}, IssuedInvite{info, code, address}
}

// IssueInvitations returns a separate single-use credential per recipient.
// Plaintext is never saved. Only the local panel keeps its own pending results
// in memory for a page reload; a restart does not invalidate the codes.
func (r *Registry) IssueInvitations(recipients []string, address, arch string, panel bool) (string, []IssuedInvite, error) {
	if len(recipients) < 1 || len(recipients) > MaxInviteBatch {
		return "", nil, errors.New("每次最多生成 50 份邀请，至少需要一份")
	}
	if arch != "" && arch != "x64" && arch != "arm64" {
		return "", nil, errors.New("未知的邀请架构")
	}
	for _, name := range recipients {
		if utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return "", nil, errors.New("邀请备注最多可填写 80 个字符，请每行填写一位同事")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	batch := store.Secret(12)
	entries := slices.DeleteFunc(slices.Clone(r.invitations), func(i invitationRecord) bool { return i.ExpiresAt.Before(now.Add(-30 * 24 * time.Hour)) })
	result := make([]IssuedInvite, 0, len(recipients))
	for _, name := range recipients {
		entry, issued := newInvitation(now, strings.TrimSpace(name), address, arch, batch)
		entries = append(entries, entry)
		result = append(result, issued)
	}
	if err := r.save(r.devices, entries); err != nil {
		return "", nil, err
	}
	r.cachePanelCodes(batch, result, panel)
	return batch, result, nil
}
func (r *Registry) cachePanelCodes(batch string, issued []IssuedInvite, panel bool) {
	now := r.now()
	codes := map[string]string{}
	for _, i := range r.invitations {
		if code := r.panelCodes[i.ID]; code != "" && i.status(now) == "pending" {
			codes[i.ID] = code
		}
	}
	if panel {
		r.latestBatch = batch
		for _, item := range issued {
			codes[item.ID] = item.Code
		}
	}
	r.panelCodes = codes
}
func (r *Registry) Invitations() []Invitation {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	out := make([]Invitation, 0, len(r.invitations))
	for _, i := range slices.Backward(r.invitations) {
		v := i.Invitation
		v.Status = i.status(now)
		if v.Status != "pending" {
			delete(r.panelCodes, v.ID)
		}
		v.CanCopy = r.panelCodes[v.ID] != ""
		out = append(out, v)
	}
	return out
}
func (r *Registry) PanelBatch(batch string) []IssuedInvite {
	r.mu.Lock()
	defer r.mu.Unlock()
	if batch == "" {
		batch = r.latestBatch
	}
	var result []IssuedInvite
	now := r.now()
	for _, i := range r.invitations {
		if (i.Batch == batch || i.ID == batch) && r.panelCodes[i.ID] != "" && i.status(now) == "pending" {
			result = append(result, IssuedInvite{i.Invitation, r.panelCodes[i.ID], i.Address})
		}
	}
	return result
}

// InvitationAddress is used locally to verify the same route before reissue.
// Reissue never reuses an ID, so another panel cannot swap the route mid-check.
func (r *Registry) InvitationAddress(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.invitations {
		if v.ID == id && v.Status != "used" {
			return v.Address
		}
	}
	return ""
}

// Reissue always allocates a new ID. A stale revoke or double submit addressed
// to the original ID therefore cannot invalidate its replacement.
func (r *Registry) Reissue(id string, panel bool) (string, IssuedInvite, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, v := range r.invitations {
		if v.ID != id {
			continue
		}
		if v.Status == "used" {
			return "", IssuedInvite{}, errors.New("这份邀请已用于配对。如要加入另一台设备，请生成新邀请")
		}
		batch := store.Secret(12)
		entry, result := newInvitation(r.now().UTC(), v.Recipient, v.Address, v.Arch, batch)
		entries := slices.Clone(r.invitations)
		entries[i] = entry
		if err := r.save(r.devices, entries); err != nil {
			return "", IssuedInvite{}, err
		}
		r.cachePanelCodes(batch, []IssuedInvite{result}, panel)
		return batch, result, nil
	}
	return "", IssuedInvite{}, errors.New("邀请已替换或不存在，请刷新列表")
}

func (r *Registry) RevokeInvite(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, v := range r.invitations {
		if v.ID != id {
			continue
		}
		if v.Status == "revoked" {
			return nil
		}
		if v.status(r.now()) != "pending" {
			return errors.New("只能撤销仍待加入的邀请")
		}
		entries := slices.Clone(r.invitations)
		entries[i].Status, entries[i].CodeHash = "revoked", ""
		if err := r.save(r.devices, entries); err != nil {
			return err
		}
		delete(r.panelCodes, id)
		return nil
	}
	return errors.New("邀请已替换或不存在，请刷新列表")
}
