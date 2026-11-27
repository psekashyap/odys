// Package slotbudget implements the Day 9 E5 wall-clock and disk bounds for
// the production factory: a finite per-slot worst-case bound, a finite
// per-slot Gate-A bound, a finite inter-slot bound and a finite epoch cap.
//
// It is a pure verdict package (contract §1): no clock, no file system, no
// productionrun import. Every function takes its time inputs as arguments so
// the caller (A1, productionrun) injects the clock and tests are
// deterministic. It returns typed verdicts carrying a RuleID from the
// reserved Day 9 table:
//
//	B01 SLOT_WALLCLOCK_EXCEEDED  (PAUSE) a per-slot / Gate-A / inter-slot bound is exceeded
//	B02 EPOCH_WALLCLOCK_EXCEEDED (PAUSE) the epoch cap is exceeded, or a slot's (or the
//	                                     schedule's) worst case does not fit inside it
//
// Missing or invalid inputs (zero times, a slot that starts in the future,
// an invalid budget) are refusals, never a pass.
//
// Precedent (Day 8 c5 overnight, c4_overnight.sh / c5_overnight.sh):
// GATE_MAX=4200 s per Gate-A stage, EP_MAX=6000 s per episode stage, and "a
// stage starts only if its worst-case bound fits before the deadline". The
// Day 8 forensics §F pilot proposal caps the epoch at 8 h.
package slotbudget

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Reserved rule IDs (DAY9-INTERFACE-CONTRACT §2). productionrun owns the
// rule table; these strings must match it.
const (
	RuleNone           = ""
	RuleSlotWallclock  = "B01"
	RuleEpochWallclock = "B02"
)

// Existing productionrun disk rules this package may name for A1's mapping
// (they are not new rules; A1 owns them).
const (
	DiskRulePauseAtBoundary = "D01"
	DiskRuleHardStop        = "D02"
)

// Precedent values. They are documentation of the c5 precedent and the
// pilot proposal; the sealed Day 9 authority (A3) decides the values used.
const (
	C5GateAMax    = 4200 * time.Second
	C5EpisodeMax  = 6000 * time.Second
	PilotEpochCap = 8 * time.Hour
)

// MaxAnyBound is the largest bound accepted for any single duration. A value
// at or above it is treated as "unbounded" and refused: a 7-day slot or
// epoch is not a finite operational bound for this factory.
const MaxAnyBound = 7 * 24 * time.Hour

// Phase is the part of the slot the controller is in when it checks.
type Phase string

// Phases. The meaning of the slotStart argument of Check depends on the
// phase; see Check.
const (
	// PhaseInterSlot: between slots (after the previous slot closed or the
	// epoch started, before the next slot is selected). slotStart is the time
	// the boundary began. Bound: InterSlotMax.
	PhaseInterSlot Phase = "INTER_SLOT"
	// PhaseGateA: the slot's Gate-A sub-phase (fault slots only). slotStart
	// is the slot's start (SLOT_SELECTED). Bound: GateAMax, which therefore
	// also covers the plan/preflight time before Gate-A begins (conservative).
	PhaseGateA Phase = "GATE_A"
	// PhaseEpisode: an ungated slot's episode portion through close
	// (preflight, episode, cleanup, archive, DQ, seal, upload). slotStart is
	// the slot's start. Bound: SlotMax.
	PhaseEpisode Phase = "EPISODE"
	// PhaseEpisodeAfterGateA: a gated slot after its Gate-A sub-phase.
	// slotStart is the slot's start (not the episode's). Bound:
	// GateAMax + SlotMax (the slot's whole worst case).
	PhaseEpisodeAfterGateA Phase = "EPISODE_AFTER_GATE_A"
)

// DiskFloors are the disk inputs, in bytes of space available to the
// unprivileged writer. 0 < HardStop < PauseAtBoundary is required.
type DiskFloors struct {
	// HardStopBytes: below it the controller stops even mid-episode (D02).
	HardStopBytes int64 `json:"hard_stop_bytes"`
	// PauseAtBoundaryBytes: below it the controller pauses before the next
	// slot (D01).
	PauseAtBoundaryBytes int64 `json:"pause_at_boundary_bytes"`
	// PerSlotWorstBytes: the worst-case disk growth of one runnable slot
	// (evidence, archive, telemetry export). Used to project an epoch.
	PerSlotWorstBytes int64 `json:"per_slot_worst_bytes"`
}

// Budget is the finite bound set. Every field is required and must be
// strictly positive and below MaxAnyBound.
type Budget struct {
	GateAMax     time.Duration `json:"gate_a_max"`
	SlotMax      time.Duration `json:"slot_max"`
	InterSlotMax time.Duration `json:"inter_slot_max"`
	EpochMax     time.Duration `json:"epoch_max"`
	Disk         DiskFloors    `json:"disk"`
}

// ErrInvalidBudget is returned (wrapped) by Validate.
var ErrInvalidBudget = errors.New("slotbudget: invalid budget")

func addChecked(a, b time.Duration) (time.Duration, bool) {
	if a < 0 || b < 0 || a > time.Duration(math.MaxInt64)-b {
		return 0, false
	}

	return a + b, true
}

// Validate refuses a zero, negative or unbounded budget, and a budget whose
// single slot worst case cannot fit in the epoch.
func (b Budget) Validate() error {
	for _, f := range []struct {
		name string
		v    time.Duration
	}{{"gate_a_max", b.GateAMax}, {"slot_max", b.SlotMax}, {"inter_slot_max", b.InterSlotMax}, {"epoch_max", b.EpochMax}} {
		if f.v <= 0 {
			return fmt.Errorf("%w: %s must be > 0 (got %s)", ErrInvalidBudget, f.name, f.v)
		}
		if f.v >= MaxAnyBound {
			return fmt.Errorf("%w: %s %s is unbounded (>= %s)", ErrInvalidBudget, f.name, f.v, MaxAnyBound)
		}
	}
	worst, ok := addChecked(b.GateAMax, b.SlotMax)
	if ok {
		worst, ok = addChecked(worst, b.InterSlotMax)
	}
	if !ok || worst > b.EpochMax {
		return fmt.Errorf("%w: one gated slot (gate_a %s + slot %s + inter_slot %s) exceeds epoch_max %s", ErrInvalidBudget, b.GateAMax, b.SlotMax, b.InterSlotMax, b.EpochMax)
	}
	d := b.Disk
	if d.HardStopBytes <= 0 || d.PauseAtBoundaryBytes <= d.HardStopBytes || d.PerSlotWorstBytes <= 0 {
		return fmt.Errorf("%w: disk floors must satisfy 0 < hard_stop (%d) < pause_at_boundary (%d) and per_slot_worst (%d) > 0",
			ErrInvalidBudget, d.HardStopBytes, d.PauseAtBoundaryBytes, d.PerSlotWorstBytes)
	}

	return nil
}

// Verdict is one bound check.
type Verdict struct {
	// RuleID is "" (within bounds), B01 or B02.
	RuleID string `json:"rule_id"`
	// Remaining is the time left before the tighter of the active bounds
	// (0 when a rule fired or the inputs were refused).
	Remaining time.Duration `json:"remaining"`
	// Reasons explains every bound evaluated that failed, or the refusal.
	Reasons []string `json:"reasons,omitempty"`
}

// OK reports a pass.
func (v Verdict) OK() bool { return v.RuleID == RuleNone }

func refuse(rule string, format string, args ...any) Verdict {
	return Verdict{RuleID: rule, Reasons: []string{fmt.Sprintf(format, args...)}}
}

// slotBound is the bound of the given in-slot phase.
func (b Budget) slotBound(p Phase) (time.Duration, bool) {
	switch p {
	case PhaseInterSlot:
		return b.InterSlotMax, true
	case PhaseGateA:
		return b.GateAMax, true
	case PhaseEpisode:
		return b.SlotMax, true
	case PhaseEpisodeAfterGateA:
		return addChecked(b.GateAMax, b.SlotMax)
	}

	return 0, false
}

// Check evaluates the active slot bound and the epoch cap at now.
//
// slotStart is the phase's reference time (see the Phase constants);
// epochStart is the epoch's start as recorded in the ledger (so time spent
// crashed or paused counts against the cap). B02 takes precedence over B01
// when both fire; both reasons are reported. All three times must be
// non-zero, slotStart and epochStart must not be after now, and slotStart
// must not be before epochStart. Otherwise the check is refused (B01 for a
// slot input, B02 for an epoch input or an invalid budget): a clock that
// runs backwards is never read as "time remaining".
//
// The caller should pass times carrying Go's monotonic reading where it has
// them (time.Now()); times restored from the ledger after a restart are wall
// clock, which is the conservative choice for the epoch cap.
func (b Budget) Check(now, slotStart, epochStart time.Time, phase Phase) Verdict {
	if err := b.Validate(); err != nil {
		return refuse(RuleEpochWallclock, "%v", err)
	}
	bound, ok := b.slotBound(phase)
	if !ok {
		return refuse(RuleSlotWallclock, "unknown phase %q", phase)
	}
	if now.IsZero() || epochStart.IsZero() {
		return refuse(RuleEpochWallclock, "missing clock input: now=%v epoch_start=%v", now, epochStart)
	}
	if epochStart.After(now) {
		return refuse(RuleEpochWallclock, "epoch start %s is after now %s (clock skew or forged start)", epochStart.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
	if slotStart.IsZero() {
		return refuse(RuleSlotWallclock, "missing slot start for phase %s", phase)
	}
	if slotStart.After(now) {
		return refuse(RuleSlotWallclock, "slot start %s is after now %s", slotStart.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	}
	if slotStart.Before(epochStart) {
		return refuse(RuleSlotWallclock, "slot start %s is before epoch start %s", slotStart.Format(time.RFC3339Nano), epochStart.Format(time.RFC3339Nano))
	}
	epochElapsed := now.Sub(epochStart)
	slotElapsed := now.Sub(slotStart)
	var v Verdict
	epochOver := epochElapsed > b.EpochMax
	slotOver := slotElapsed > bound
	if epochOver {
		v.Reasons = append(v.Reasons, fmt.Sprintf("epoch elapsed %s > epoch_max %s", epochElapsed, b.EpochMax))
	}
	if slotOver {
		v.Reasons = append(v.Reasons, fmt.Sprintf("%s elapsed %s > bound %s", phase, slotElapsed, bound))
	}
	switch {
	case epochOver:
		v.RuleID = RuleEpochWallclock
	case slotOver:
		v.RuleID = RuleSlotWallclock
	default:
		v.Remaining = min(b.EpochMax-epochElapsed, bound-slotElapsed)
	}

	return v
}

// SlotWorstCase is one slot's worst-case wall clock including its inter-slot
// overhead: InterSlotMax, plus SlotMax when runnable, plus GateAMax when the
// slot is gated. A gated slot that is not runnable is refused by
// AuthorizeEpoch before this is used.
func (b Budget) SlotWorstCase(runnable, gated bool) (time.Duration, bool) {
	w := b.InterSlotMax
	ok := true
	if runnable {
		w, ok = addChecked(w, b.SlotMax)
		if ok && gated {
			w, ok = addChecked(w, b.GateAMax)
		}
	}

	return w, ok
}

// AdmitSlot is the boundary check before a slot is selected: the slot starts
// only if its whole worst case fits before the epoch deadline (the c5 rule).
// A refusal is B02; the slot is then not started (A1 decides whether it is
// recorded as a consumed budget refusal; it is never substituted).
func (b Budget) AdmitSlot(now, epochStart time.Time, runnable, gated bool) Verdict {
	if err := b.Validate(); err != nil {
		return refuse(RuleEpochWallclock, "%v", err)
	}
	if now.IsZero() || epochStart.IsZero() || epochStart.After(now) {
		return refuse(RuleEpochWallclock, "invalid clock input: now=%v epoch_start=%v", now, epochStart)
	}
	if gated && !runnable {
		return refuse(RuleEpochWallclock, "a gated slot must be runnable")
	}
	w, ok := b.SlotWorstCase(runnable, gated)
	if !ok {
		return refuse(RuleEpochWallclock, "slot worst case overflows")
	}
	elapsed := now.Sub(epochStart)
	left := b.EpochMax - elapsed
	if elapsed > b.EpochMax || w > left {
		return refuse(RuleEpochWallclock, "slot worst case %s (runnable=%t gated=%t) does not fit: epoch elapsed %s of %s", w, runnable, gated, elapsed, b.EpochMax)
	}

	return Verdict{Remaining: left - w}
}

// SlotSpec is one scheduled slot as the worst-case bound sees it.
type SlotSpec struct {
	ID       string `json:"id"`
	Runnable bool   `json:"runnable"`
	// GateA marks a fault slot that needs its own world-bound Gate-A.
	GateA bool `json:"gate_a"`
}

// EpochPlan is the authorization input: the sealed schedule's slots and the
// disk free space at authorization time.
type EpochPlan struct {
	Slots     []SlotSpec `json:"slots"`
	FreeBytes int64      `json:"free_bytes"`
}

// EpochVerdict is the authorization-time worst-case verdict.
type EpochVerdict struct {
	// RuleID is "" or B02 (worst case exceeds the cap, or invalid input).
	RuleID    string        `json:"rule_id"`
	WorstCase time.Duration `json:"worst_case"`
	EpochMax  time.Duration `json:"epoch_max"`
	Runnable  int           `json:"runnable"`
	Gated     int           `json:"gated"`
	// DiskRuleID is "" or D01: the projected free space after every
	// runnable slot's worst-case growth would fall below the pause floor.
	// It is an existing productionrun rule that A1 maps; it is not a new
	// rule.
	DiskRuleID         string   `json:"disk_rule_id"`
	ProjectedFreeBytes int64    `json:"projected_free_bytes"`
	Reasons            []string `json:"reasons,omitempty"`
}

// OK reports that the authorization may proceed on bounds.
func (v EpochVerdict) OK() bool { return v.RuleID == RuleNone && v.DiskRuleID == "" }

// AuthorizeEpoch computes the schedule's worst-case wall clock (the sum of
// SlotWorstCase over every slot) and refuses (B02) an authorization whose
// worst case exceeds EpochMax. It also projects disk: free minus
// runnable × PerSlotWorstBytes must stay at or above the pause floor, or
// DiskRuleID is D01. An empty schedule, duplicate or empty slot IDs, a gated
// non-runnable slot or a non-positive free-space reading are refused.
func (b Budget) AuthorizeEpoch(p EpochPlan) EpochVerdict {
	v := EpochVerdict{EpochMax: b.EpochMax}
	fail := func(format string, args ...any) EpochVerdict {
		v.RuleID = RuleEpochWallclock
		v.Reasons = append(v.Reasons, fmt.Sprintf(format, args...))

		return v
	}
	if err := b.Validate(); err != nil {
		return fail("%v", err)
	}
	if len(p.Slots) == 0 {
		return fail("empty schedule: nothing to authorize")
	}
	seen := map[string]bool{}
	var total time.Duration
	for _, s := range p.Slots {
		if s.ID == "" || seen[s.ID] {
			return fail("slot id %q is empty or duplicated", s.ID)
		}
		seen[s.ID] = true
		if s.GateA && !s.Runnable {
			return fail("slot %s is gated but not runnable", s.ID)
		}
		w, ok := b.SlotWorstCase(s.Runnable, s.GateA)
		if ok {
			total, ok = addChecked(total, w)
		}
		if !ok {
			return fail("worst case overflows at slot %s", s.ID)
		}
		if s.Runnable {
			v.Runnable++
		}
		if s.GateA {
			v.Gated++
		}
	}
	v.WorstCase = total
	if total > b.EpochMax {
		v.RuleID = RuleEpochWallclock
		v.Reasons = append(v.Reasons, fmt.Sprintf("schedule worst case %s (%d slots, %d runnable, %d gated) exceeds epoch_max %s",
			total, len(p.Slots), v.Runnable, v.Gated, b.EpochMax))
	}
	if p.FreeBytes <= 0 {
		v.DiskRuleID = DiskRulePauseAtBoundary
		v.Reasons = append(v.Reasons, fmt.Sprintf("free space reading %d is missing or non-positive", p.FreeBytes))

		return v
	}
	growth := int64(v.Runnable) * b.Disk.PerSlotWorstBytes
	if v.Runnable > 0 && growth/int64(v.Runnable) != b.Disk.PerSlotWorstBytes {
		v.DiskRuleID = DiskRulePauseAtBoundary
		v.Reasons = append(v.Reasons, "disk projection overflows")

		return v
	}
	v.ProjectedFreeBytes = p.FreeBytes - growth
	if v.ProjectedFreeBytes < b.Disk.PauseAtBoundaryBytes {
		v.DiskRuleID = DiskRulePauseAtBoundary
		v.Reasons = append(v.Reasons, fmt.Sprintf("projected free %d bytes after %d runnable slots x %d bytes is below the pause floor %d",
			v.ProjectedFreeBytes, v.Runnable, b.Disk.PerSlotWorstBytes, b.Disk.PauseAtBoundaryBytes))
	}

	return v
}

// DiskVerdict is one disk-floor check.
type DiskVerdict struct {
	// RuleID is "", D01 (pause at boundary) or D02 (hard stop); existing
	// productionrun rules.
	RuleID  string   `json:"rule_id"`
	Reasons []string `json:"reasons,omitempty"`
}

// CheckDisk applies the floors to one free-space reading. A probe error or a
// negative reading is a hard stop (fail closed). Below the pause floor is D01
// only at a boundary; mid-episode only the hard floor stops.
func (b Budget) CheckDisk(freeBytes int64, probeErr error, atBoundary bool) DiskVerdict {
	if err := b.Validate(); err != nil {
		return DiskVerdict{RuleID: DiskRuleHardStop, Reasons: []string{err.Error()}}
	}
	if probeErr != nil || freeBytes < 0 {
		return DiskVerdict{RuleID: DiskRuleHardStop, Reasons: []string{fmt.Sprintf("disk probe failed (free=%d): %v", freeBytes, probeErr)}}
	}
	switch {
	case freeBytes < b.Disk.HardStopBytes:
		return DiskVerdict{RuleID: DiskRuleHardStop, Reasons: []string{fmt.Sprintf("free %d < hard stop %d", freeBytes, b.Disk.HardStopBytes)}}
	case atBoundary && freeBytes < b.Disk.PauseAtBoundaryBytes:
		return DiskVerdict{RuleID: DiskRulePauseAtBoundary, Reasons: []string{fmt.Sprintf("free %d < pause floor %d at boundary", freeBytes, b.Disk.PauseAtBoundaryBytes)}}
	}

	return DiskVerdict{}
}
