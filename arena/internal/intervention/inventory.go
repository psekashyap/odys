package intervention

import "time"

// Inventory is evaluator-private and loopback-only. It enumerates every
// intervention, including unknown keys, so absence is not inferred from a
// successful request or inspection of just one expected key.
type InventoryEntry struct {
	Spec   Spec   `json:"spec"`
	Status Status `json:"status"`
}

func (r *Registry) Inventory() []InventoryEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]InventoryEntry, 0, len(r.order))
	for _, key := range r.order {
		rec := r.recs[key]
		spec := rec.spec
		spec.Params = map[string]int64{}
		for name, value := range rec.spec.Params {
			spec.Params[name] = value
		}
		out = append(out, InventoryEntry{Spec: spec, Status: r.statusLocked(rec, time.Time{}, time.Time{})})
	}
	return out
}
