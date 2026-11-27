package slotbudget

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

// clock is an injected test clock; the package never reads time.Now.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                   { return &clock{t: time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)} }

const gib = int64(1) << 30

// c5 is the c5 precedent with an explicit 600 s inter-slot bound and the
// production disk floors (12/25 GiB), 10 GiB worst-case growth per slot.
func c5() Budget {
	return Budget{GateAMax: C5GateAMax, SlotMax: C5EpisodeMax, InterSlotMax: 600 * time.Second, EpochMax: PilotEpochCap,
		Disk: DiskFloors{HardStopBytes: 12 * gib, PauseAtBoundaryBytes: 25 * gib, PerSlotWorstBytes: 10 * gib}}
}

func TestValidateRejectsZeroNegativeAndUnbounded(t *testing.T) {
	if err := c5().Validate(); err != nil {
		t.Fatalf("c5 precedent budget refused: %v", err)
	}
	mut := map[string]func(*Budget){
		"zero gate":         func(b *Budget) { b.GateAMax = 0 },
		"zero slot":         func(b *Budget) { b.SlotMax = 0 },
		"zero inter":        func(b *Budget) { b.InterSlotMax = 0 },
		"zero epoch":        func(b *Budget) { b.EpochMax = 0 },
		"negative gate":     func(b *Budget) { b.GateAMax = -time.Second },
		"negative epoch":    func(b *Budget) { b.EpochMax = -time.Hour },
		"unbounded epoch":   func(b *Budget) { b.EpochMax = time.Duration(math.MaxInt64) },
		"unbounded slot":    func(b *Budget) { b.SlotMax = MaxAnyBound },
		"slot > epoch":      func(b *Budget) { b.EpochMax = 2 * time.Hour },
		"zero hard floor":   func(b *Budget) { b.Disk.HardStopBytes = 0 },
		"pause <= hard":     func(b *Budget) { b.Disk.PauseAtBoundaryBytes = b.Disk.HardStopBytes },
		"zero slot growth":  func(b *Budget) { b.Disk.PerSlotWorstBytes = 0 },
		"zero-value budget": func(b *Budget) { *b = Budget{} },
	}
	for name, m := range mut {
		b := c5()
		m(&b)
		if err := b.Validate(); !errors.Is(err, ErrInvalidBudget) {
			t.Errorf("%s: Validate = %v, want ErrInvalidBudget", name, err)
		}
		// Every entry point fails closed on an invalid budget.
		c := newClock()
		if v := b.Check(c.now(), c.now(), c.now(), PhaseEpisode); v.OK() {
			t.Errorf("%s: Check passed with an invalid budget", name)
		}
		if v := b.AdmitSlot(c.now(), c.now(), true, false); v.OK() {
			t.Errorf("%s: AdmitSlot passed with an invalid budget", name)
		}
		if v := b.AuthorizeEpoch(EpochPlan{Slots: []SlotSpec{{ID: "P1", Runnable: true}}, FreeBytes: 100 * gib}); v.OK() {
			t.Errorf("%s: AuthorizeEpoch passed with an invalid budget", name)
		}
		if v := b.CheckDisk(100*gib, nil, true); v.RuleID != DiskRuleHardStop {
			t.Errorf("%s: CheckDisk = %q, want D02 on an invalid budget", name, v.RuleID)
		}
	}
}

func TestCheckSlotBoundsPerPhase(t *testing.T) {
	b := c5()
	cases := []struct {
		phase Phase
		bound time.Duration
	}{
		{PhaseGateA, C5GateAMax},
		{PhaseEpisode, C5EpisodeMax},
		{PhaseEpisodeAfterGateA, C5GateAMax + C5EpisodeMax},
		{PhaseInterSlot, 600 * time.Second},
	}
	for _, tc := range cases {
		c := newClock()
		epoch := c.now()
		c.advance(time.Minute)
		slot := c.now()
		c.advance(tc.bound)
		v := b.Check(c.now(), slot, epoch, tc.phase)
		if !v.OK() || v.Remaining != 0 {
			t.Errorf("%s at exactly its bound: %+v, want pass with 0 remaining", tc.phase, v)
		}
		c.advance(time.Nanosecond)
		v = b.Check(c.now(), slot, epoch, tc.phase)
		if v.RuleID != RuleSlotWallclock || v.Remaining != 0 {
			t.Errorf("%s 1ns past its bound: %+v, want B01", tc.phase, v)
		}
	}
}

func TestCheckEpochCapTakesPrecedence(t *testing.T) {
	b := c5()
	c := newClock()
	epoch := c.now()
	c.advance(PilotEpochCap - time.Minute)
	slot := c.now()
	c.advance(30 * time.Second)
	if v := b.Check(c.now(), slot, epoch, PhaseEpisode); !v.OK() || v.Remaining != 30*time.Second {
		t.Fatalf("near the cap: %+v, want pass with the epoch's 30s remaining (tighter than the slot's)", v)
	}
	c.advance(31 * time.Second)
	v := b.Check(c.now(), slot, epoch, PhaseEpisode)
	if v.RuleID != RuleEpochWallclock {
		t.Fatalf("past the cap mid-episode: %+v, want B02", v)
	}
	// Both exceeded: B02 wins, both reasons recorded.
	c.advance(2 * C5EpisodeMax)
	v = b.Check(c.now(), slot, epoch, PhaseEpisode)
	if v.RuleID != RuleEpochWallclock || len(v.Reasons) != 2 {
		t.Fatalf("both exceeded: %+v, want B02 with two reasons", v)
	}
}

func TestCheckRefusesMissingOrBackwardsClock(t *testing.T) {
	b := c5()
	c := newClock()
	epoch := c.now()
	c.advance(time.Hour)
	now := c.now()
	slot := epoch.Add(30 * time.Minute)
	cases := []struct {
		name             string
		now, slot, epoch time.Time
		phase            Phase
		want             string
	}{
		{"zero now", time.Time{}, slot, epoch, PhaseEpisode, RuleEpochWallclock},
		{"zero epoch", now, slot, time.Time{}, PhaseEpisode, RuleEpochWallclock},
		{"epoch in future", now, slot, now.Add(time.Second), PhaseEpisode, RuleEpochWallclock},
		{"zero slot", now, time.Time{}, epoch, PhaseEpisode, RuleSlotWallclock},
		{"slot in future", now, now.Add(time.Second), epoch, PhaseEpisode, RuleSlotWallclock},
		{"slot before epoch", now, epoch.Add(-time.Second), epoch, PhaseEpisode, RuleSlotWallclock},
		{"unknown phase", now, slot, epoch, Phase("RUNNING"), RuleSlotWallclock},
		{"empty phase", now, slot, epoch, Phase(""), RuleSlotWallclock},
	}
	for _, tc := range cases {
		if v := b.Check(tc.now, tc.slot, tc.epoch, tc.phase); v.RuleID != tc.want || v.Remaining != 0 || len(v.Reasons) == 0 {
			t.Errorf("%s: %+v, want %s with a reason and 0 remaining", tc.name, v, tc.want)
		}
	}
}

func TestAdmitSlotOnlyWhenWorstCaseFits(t *testing.T) {
	b := c5()
	c := newClock()
	epoch := c.now()
	gated := C5GateAMax + C5EpisodeMax + 600*time.Second // 10800 s
	c.advance(PilotEpochCap - gated)
	if v := b.AdmitSlot(c.now(), epoch, true, true); !v.OK() || v.Remaining != 0 {
		t.Fatalf("gated slot that exactly fits: %+v", v)
	}
	c.advance(time.Second)
	if v := b.AdmitSlot(c.now(), epoch, true, true); v.RuleID != RuleEpochWallclock {
		t.Fatalf("gated slot 1s too late: %+v, want B02", v)
	}
	// The same instant still admits an ungated slot (4200 s less).
	if v := b.AdmitSlot(c.now(), epoch, true, false); !v.OK() {
		t.Fatalf("ungated slot: %+v", v)
	}
	if v := b.AdmitSlot(c.now(), epoch, false, true); v.RuleID != RuleEpochWallclock {
		t.Fatalf("gated non-runnable slot: %+v, want refusal", v)
	}
	if v := b.AdmitSlot(c.now(), c.now().Add(time.Second), true, false); v.OK() {
		t.Fatal("epoch start in the future admitted")
	}
	if v := b.AdmitSlot(time.Time{}, epoch, true, false); v.OK() {
		t.Fatal("zero now admitted")
	}
}

func slots(healthy, gated int) []SlotSpec {
	var s []SlotSpec
	for i := 0; i < healthy; i++ {
		s = append(s, SlotSpec{ID: "H" + string(rune('0'+i)), Runnable: true})
	}
	for i := 0; i < gated; i++ {
		s = append(s, SlotSpec{ID: "F" + string(rune('0'+i)), Runnable: true, GateA: true})
	}

	return s
}

// TestPilotSixSlotsRefusedUnderC5Bounds records a real finding: the forensics
// §F pilot (3 HEALTHY + 3 CONTROLLED_FAULT with Gate-A, 8 h cap) cannot be
// authorized under the c5 worst-case bounds: 3x6000 + 3x(4200+6000) = 48600 s
// = 13.5 h even before inter-slot overhead. The bound is not weakened here; a
// human must change the scope, the cap or pre-register tighter per-slot
// bounds with evidence.
func TestPilotSixSlotsRefusedUnderC5Bounds(t *testing.T) {
	b := c5()
	v := b.AuthorizeEpoch(EpochPlan{Slots: slots(3, 3), FreeBytes: 200 * gib})
	want := 3*C5EpisodeMax + 3*(C5GateAMax+C5EpisodeMax) + 6*600*time.Second
	if v.RuleID != RuleEpochWallclock || v.WorstCase != want || v.Runnable != 6 || v.Gated != 3 {
		t.Fatalf("pilot: %+v, want B02 with worst case %s", v, want)
	}
	if want <= PilotEpochCap {
		t.Fatalf("arithmetic: %s should exceed %s", want, PilotEpochCap)
	}
	// Even with zero-cost inter-slot overhead (not a valid budget, computed by
	// hand) the pilot is 48600 s.
	if 3*C5EpisodeMax+3*(C5GateAMax+C5EpisodeMax) != 48600*time.Second {
		t.Fatal("c5 arithmetic changed")
	}
}

func TestAuthorizeEpochWorstCaseArithmetic(t *testing.T) {
	b := c5()
	// 1 gated + 2 healthy: 10800 + 2x6600 = 24000 s <= 28800 s.
	v := b.AuthorizeEpoch(EpochPlan{Slots: slots(2, 1), FreeBytes: 100 * gib})
	if !v.OK() || v.WorstCase != 24000*time.Second {
		t.Fatalf("1 gated + 2 healthy: %+v", v)
	}
	// Non-runnable (empty / skipped) slots cost the inter-slot bound only.
	p := EpochPlan{Slots: append(slots(2, 1), SlotSpec{ID: "E0"}, SlotSpec{ID: "E1"}), FreeBytes: 100 * gib}
	if v := b.AuthorizeEpoch(p); !v.OK() || v.WorstCase != 25200*time.Second || v.Runnable != 3 {
		t.Fatalf("with 2 empty slots: %+v", v)
	}
	// 1 gated + 3 healthy: 10800 + 3x6600 = 30600 > 28800.
	if v := b.AuthorizeEpoch(EpochPlan{Slots: slots(3, 1), FreeBytes: 100 * gib}); v.RuleID != RuleEpochWallclock {
		t.Fatalf("1 gated + 3 healthy: %+v, want B02", v)
	}
}

func TestAuthorizeEpochRefusesMalformedPlans(t *testing.T) {
	b := c5()
	cases := map[string]EpochPlan{
		"empty":              {FreeBytes: 100 * gib},
		"duplicate id":       {Slots: []SlotSpec{{ID: "P1", Runnable: true}, {ID: "P1", Runnable: true}}, FreeBytes: 100 * gib},
		"empty id":           {Slots: []SlotSpec{{ID: "", Runnable: true}}, FreeBytes: 100 * gib},
		"gated not runnable": {Slots: []SlotSpec{{ID: "P1", GateA: true}}, FreeBytes: 100 * gib},
	}
	for name, p := range cases {
		if v := b.AuthorizeEpoch(p); v.RuleID != RuleEpochWallclock || len(v.Reasons) == 0 {
			t.Errorf("%s: %+v, want B02 refusal", name, v)
		}
	}
}

func TestAuthorizeEpochDiskProjection(t *testing.T) {
	b := c5()
	// 3 runnable x 10 GiB from 55 GiB leaves 25 GiB: exactly the pause floor.
	if v := b.AuthorizeEpoch(EpochPlan{Slots: slots(2, 1), FreeBytes: 55 * gib}); !v.OK() || v.ProjectedFreeBytes != 25*gib {
		t.Fatalf("at the floor: %+v", v)
	}
	if v := b.AuthorizeEpoch(EpochPlan{Slots: slots(2, 1), FreeBytes: 55*gib - 1}); v.DiskRuleID != DiskRulePauseAtBoundary || v.RuleID != "" || v.OK() {
		t.Fatalf("1 byte short: %+v, want D01 projection refusal only", v)
	}
	for _, free := range []int64{0, -1} {
		if v := b.AuthorizeEpoch(EpochPlan{Slots: slots(1, 0), FreeBytes: free}); v.DiskRuleID != DiskRulePauseAtBoundary {
			t.Fatalf("free=%d: %+v, want refusal (missing reading)", free, v)
		}
	}
}

func TestCheckDisk(t *testing.T) {
	b := c5()
	cases := []struct {
		free       int64
		err        error
		atBoundary bool
		want       string
	}{
		{40 * gib, nil, true, ""},
		{25 * gib, nil, true, ""},
		{25*gib - 1, nil, true, DiskRulePauseAtBoundary},
		{25*gib - 1, nil, false, ""},
		{12*gib - 1, nil, false, DiskRuleHardStop},
		{12*gib - 1, nil, true, DiskRuleHardStop},
		{100 * gib, errors.New("statfs: EIO"), false, DiskRuleHardStop},
		{-1, nil, true, DiskRuleHardStop},
	}
	for _, tc := range cases {
		if v := b.CheckDisk(tc.free, tc.err, tc.atBoundary); v.RuleID != tc.want {
			t.Errorf("free=%d err=%v boundary=%t: %+v, want %q", tc.free, tc.err, tc.atBoundary, v, tc.want)
		}
	}
}

func TestOverflowIsRefused(t *testing.T) {
	b := c5()
	b.GateAMax, b.SlotMax = MaxAnyBound-1, MaxAnyBound-1
	b.EpochMax = MaxAnyBound - 1
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "exceeds epoch_max") {
		t.Fatalf("Validate = %v", err)
	}
	if _, ok := addChecked(time.Duration(math.MaxInt64), 1); ok {
		t.Fatal("addChecked overflowed silently")
	}
	if _, ok := addChecked(-1, 1); ok {
		t.Fatal("addChecked accepted a negative operand")
	}
}
