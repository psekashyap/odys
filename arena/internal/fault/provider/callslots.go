package provider

import (
	"context"
	"time"
)

// CallSlotRef is one (caller service, synchronous call slot cN) of an
// episode world (C14-COMPOUND DC-1 edge reads).
type CallSlotRef struct {
	Service string `json:"service"`
	Slot    string `json:"slot"`
}

// CallSlotCount is what the caller's own in-pod call counters report for
// one call slot over a half-open window: every call that left on the slot
// and those that failed, summed over the caller's Ready pods.
type CallSlotCount struct {
	Service   string `json:"service"`
	Slot      string `json:"slot"`
	Exercised int64  `json:"exercised"`
	Failed    int64  `json:"failed"`
}

// CallSlotCounter is implemented by an episode-bound resolver that can read
// call-slot counters of arbitrary in-world callers (read-only; nothing is
// applied or changed). via names an episode-scoped Kubernetes target of the
// same world whose container the callers share. A resolver that cannot read
// them simply does not implement it; the caller records the read as
// unavailable (never as zero).
type CallSlotCounter interface {
	ObserveCallSlots(ctx context.Context, via Ref, slots []CallSlotRef, from, to time.Time) ([]CallSlotCount, error)
}
