package deviceapi

import "slices"

// LeaseHistory returns a point-in-time copy of the authenticated device receipts.
func (r *Registry) LeaseHistory() []LeaseEvidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.history)
}
