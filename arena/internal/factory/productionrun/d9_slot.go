package productionrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/custody"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotbudget"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// GateAVerdictFile is the controller's copy of the Gate-A verdict, written
// next to the stage evidence it judged (GateAVerdictPath).
const GateAVerdictFile = "CONTROLLER-GATE-A-VERDICT.json"

// GateAVerdictPath is where the controller writes its Gate-A verdict copy.
// A sealed stage is never written into: a file added after its seal is an
// unlisted file to the external validator (dq_v3 SEAL), so the stage could
// never validate (LW-1); the copy goes beside it, in the slot's episode
// directory. An unsealed stage (nothing ran, or it never sealed) can never
// be admitted; the copy goes inside it, so it is not an empty directory.
func GateAVerdictPath(gateADir string) string {
	if _, err := os.Lstat(filepath.Join(gateADir, custody.ManifestName)); err == nil {
		return filepath.Join(filepath.Dir(gateADir), "gate-a-"+GateAVerdictFile)
	}

	return filepath.Join(gateADir, GateAVerdictFile)
}

// gateASubPhase is the D9 per-slot Gate-A (E2, A5 STOP-CLEANUP-SPEC
// section 2): Preflight (G02 refuses before any world, slot not consumed),
// the budget's AdmitSlot (B02), GATE_A_STARTED (from here the slot is
// consumed), exactly one Qualify + AdmitStageDir (slotgatea.RunSlot), the
// verdict ledgered in full, then G01 closes the slot GATE_A_NOT_QUALIFIED,
// G02/G03 close it STOPPED, and an admitted stage passes the Gate-A budget
// (B01/B02), the guard verdict for the Gate-A step (B03/B04) and records
// the quiescence verdict (Q01) before GATE_A_ADMITTED.
func (c *Controller) gateASubPhase(ctx context.Context, seq int64, pp production.PilotSlotPlan, base ClosedRecord) (*GateAVerdictRecord, map[string]int64, error) {
	return c.gateASubPhaseRoot(ctx, seq, pp, base, c.rootA(seq, pp))
}

// gateASubPhaseRoot is gateASubPhase for one root of the slot: member A
// (every fault slot; exactly the C13 sub-phase) or, for a C14-COMPOUND
// compound slot, member B after A's admission (rootB: its own directory,
// envelope, ledger kinds and guard step; the slot is already consumed, so
// every refusal before B's Gate-A world closes it consumed; both stages
// share the one GateAMax deadline from slot selection).
func (c *Controller) gateASubPhaseRoot(ctx context.Context, seq int64, pp production.PilotSlotPlan, base ClosedRecord, root gateARoot) (*GateAVerdictRecord, map[string]int64, error) {
	d := c.Cfg.D9
	policy := d.GateAPolicy
	if policy == (slotgatea.Policy{}) {
		policy = slotgatea.DefaultPolicy()
	}
	// pre is a refusal before the root's Gate-A world: the slot is not
	// consumed for member A, it is (A ran) for member B.
	pre := func(err error) error {
		if !root.memberB {
			return err
		}
		stops, ok := asStops(err)
		if !ok {
			stops = []Stop{NewStop("H24", seq, "GATE_A_B_PREFLIGHT", "%v", err)}
		}

		return c.closeConsumed(seq, base, stops...)
	}
	want := c.gateABindingOf(root.fault)
	if pf := slotgatea.Preflight(want, policy); !pf.Admitted() {
		rule := RuleID(pf.RuleID)
		if rule != "G02" && rule != "G03" {
			rule = "G02"
		}

		return nil, nil, pre(NewStop(rule, seq, "GATE_A_PREFLIGHT", "Gate-A preflight refused before any world (slot not consumed): %s", strings.Join(pf.Reasons, "; ")))
	}
	b, err := c.budget()
	if err != nil {
		return nil, nil, pre(NewStop("B02", seq, "GATE_A_PREFLIGHT", "budget: %v", err))
	}
	epoch, _ := production.EpochOf(seq)
	epochStart, g := c.st.EpochSealedAt[epoch], c.st.Gen(seq)
	if v := b.AdmitSlot(c.now(), epochStart, true, true); !v.OK() {
		return nil, nil, pre(NewStop("B02", seq, "GATE_A_PREFLIGHT", "%s", strings.Join(v.Reasons, "; ")))
	}
	// R3-F1: the Gate-A world is the slot's first world, so the host
	// preflight of START (other controllers H07, worlds H06, host floors,
	// disk) runs fresh before it, not only before the episode. A refusal
	// here does not consume the slot.
	obs := c.Observer.Observe(ctx, canary.PhasePreflight, campaignrun.FloorsPreflight, true)
	if stops := EvaluateObservation(c.Cfg.Sealed.Authority, c.Cfg.Canary, c.limits(), obs, c.st.Init.ProtectedRoots, seq, campaignrun.FloorsPreflight); len(stops) > 0 {
		return nil, nil, pre(fired(stops))
	}
	if len(obs.Canary.Worlds) > 0 {
		return nil, nil, pre(NewStop("H06", seq, "GATE_A_PREFLIGHT", "worlds %v present before the Gate-A world", obs.Canary.Worlds))
	}
	if err := c.disk(seq, true); err != nil {
		return nil, nil, pre(err)
	}
	dir := root.dir
	if _, err := os.Stat(dir); err == nil {
		return nil, nil, pre(NewStop("H28", seq, "GATE_A_PREFLIGHT", "Gate-A evidence dir %s already exists", dir))
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return nil, nil, pre(NewStop("H24", seq, "GATE_A_PREFLIGHT", "%v", err))
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, nil, pre(NewStop("H28", seq, "GATE_A_PREFLIGHT", "Gate-A evidence dir: %v", err))
	}
	if err := c.record(root.started, seq, GateAStartedRecord{Binding: want, EvidenceDir: dir}); err != nil {
		return nil, nil, err
	}
	// Consumed from here: every stop closes the slot (never retried).
	started := c.now()
	q := d.GateA
	if q == nil {
		q = slotgatea.NotExecuted{}
	}
	world := slotgatea.World{EpisodeID: pp.EpisodeID, Seed: pp.Seed, Regime: pp.Regime, LoadProfile: pp.LoadProfile}
	v := slotgatea.RunSlot(ctx, q, slotgatea.Request{Want: want, EvidenceDir: dir, Deadline: g.SelectedAt.Add(b.GateAMax), World: world}, policy, c.now)
	rec := GateAVerdictRecord{State: string(v.State), RuleID: v.RuleID, ReceiptSHA256: v.ReceiptSHA256, QualificationReceiptSHA256: v.QualificationReceiptSHA256,
		SealSHA256: v.SealSHA256, AttemptID: v.AttemptID, Reasons: append([]string{}, v.Reasons...)}
	if raw, err := json.MarshalIndent(rec, "", "  "); err == nil {
		// Evidence for the custody seal (also: a stage that produced
		// nothing still leaves the controller's verdict).
		_ = writeOnce(root.verdictPath(dir), append(raw, '\n'))
	}
	if err := c.record(root.verdict, seq, rec); err != nil {
		return nil, nil, err
	}
	reasons := strings.Join(v.Reasons, "; ")
	// R3-F2: a Gate-A stop never closes the slot before the Gate-A world's
	// teardown is verified (A5 STOP-CLEANUP-SPEC section 6, as for an
	// episode); unverifiable cleanup adds H08/H09.
	torn := func(stops ...Stop) []Stop { return c.afterStopCleanup(ctx, seq, c.limits(), c.now(), stops) }
	switch {
	case !v.Admitted() && (v.RuleID == "G01" || v.RuleID == ""):
		stops := torn(NewStop("G01", seq, "GATE_A", "Gate-A NOT_QUALIFIED: slot closed %s, consumed, no retry, no substitute world: %s", OutcomeGateANotQualified, reasons))
		closing := base
		closing.Outcome, closing.OutcomeClass, closing.StopRule = OutcomeGateANotQualified, ClassStoppedOutcome, "G01"
		if w := Worst(stops); w.Rule != "G01" {
			// R3b-N1: unverified teardown outranks G01; the ledger admits
			// GATE_A_NOT_QUALIFIED only with G01, so the slot closes STOPPED.
			closing.Outcome, closing.StopRule = OutcomeStopped, w.Rule
		}
		if err := c.closeSlot(seq, closing, true); err != nil {
			return nil, nil, err
		}

		return nil, nil, fired(stops)
	case !v.Admitted():
		return nil, nil, c.closeConsumed(seq, base, torn(NewStop(RuleID(v.RuleID), seq, "GATE_A", "Gate-A %s: %s", v.State, reasons))...)
	}
	if bv := b.Check(c.now(), g.SelectedAt, epochStart, slotbudget.PhaseGateA); !bv.OK() {
		return nil, nil, c.closeConsumed(seq, base, torn(NewStop(RuleID(bv.RuleID), seq, "GATE_A", "%s", strings.Join(bv.Reasons, "; ")))...)
	}
	if gv := d.Guard.Verdict(seq, root.guardStep, started, c.now()); !gv.OK() {
		return nil, nil, c.closeConsumed(seq, base, torn(NewStop(guardRule(gv.RuleID), seq, "GATE_A", "guard %s: %v", gv.Outcome, gv.Reasons))...)
	}
	if !root.memberB {
		qr := QuiescenceRecord{Established: false, Reasons: []string{
			"quiescence tolerances are not pre-registered (A5 STOP-CLEANUP-SPEC section 4): the gated episode is REVIEW, never INCLUDE"}}
		if q := d.QuiescenceTolerances; q != nil {
			qr.Reasons = []string{fmt.Sprintf("%s is evaluated at SLOT_ACCEPT over the sealed episode stage (pre-registered tolerances %s); until then not established",
				q.Record.Contract, q.PreRegistrationSHA256)}
		}
		if q := d.CompoundQuiescence; q != nil && root.compound {
			qr.Reasons = []string{fmt.Sprintf("%s is evaluated at SLOT_ACCEPT over the sealed episode stage (pre-registered record %s); until then not established",
				CompoundQuiescenceContract, q.PreRegistrationSHA256)}
		}
		if err := c.record(KindQuiescence, seq, qr); err != nil {
			return nil, nil, err
		}
	}
	// arena-gate re-admits the exact slot receipt envelope (A3 pilotgate,
	// ARENA_D9_SLOT_GATE_A_RECEIPT[_B]): write the admitted bytes once.
	env, err := slotgatea.LoadStageDir(dir, want.ActuatorID)
	if err != nil || sha256Hex(env) != v.ReceiptSHA256 {
		return nil, nil, c.closeConsumed(seq, base, NewStop("G03", seq, "GATE_A", "admitted stage envelope changed or unreadable: %v", err))
	}
	if err := writeOnce(root.envelope, env); err != nil {
		return nil, nil, c.closeConsumed(seq, base, NewStop("G03", seq, "GATE_A", "slot receipt envelope: %v", err))
	}
	if err := c.record(root.admitted, seq, rec); err != nil {
		return nil, nil, err
	}
	// A compound slot's member A is followed by member B's stage; the
	// Gate-A-only scope and the human STOP between Gate-A and the episode
	// apply after the slot's last Gate-A.
	if root.compound && !root.memberB {
		return &rec, cloneInt64(want.Params), nil
	}
	// LW-1 Gate-A-only scope (first-live runbook step 1): the human
	// authorized the Gate-A stage and a stop, not the episode. The slot is
	// consumed (its Gate-A ran) and closes with the human stop S01.
	if d.StopAfterGateA {
		return nil, nil, c.closeConsumed(seq, base, NewStop("S01", seq, "GATE_A",
			"Gate-A-only scope: Gate-A admitted, the episode is not authorized; slot consumed, human review required (first-live runbook step 9-10)"))
	}
	// A human STOP between Gate-A and the episode is honoured here; the
	// slot is consumed (its Gate-A ran).
	if req, _, _ := ReadStopRequest(c.StopRequestPath(), c.Cfg.Sealed.Authority.CampaignID); req != nil {
		if stops, ok := asStops(c.boundary(seq)); ok {
			return nil, nil, c.closeConsumed(seq, base, stops...)
		}
	}

	return &rec, cloneInt64(want.Params), nil
}

// GateAGapMargin is the bounded scheduling margin (C12) the controller adds
// to the pre-registered Q01 minimum Gate-A gap before a gated episode may
// start. It absorbs sub-second ordering between the ledger clock and the
// harness clock (both the host clock); it never shortens the gap.
const GateAGapMargin = 5 * time.Second

// GateAGapRecord is the Gate-A gap evidence a gated slot's START carries
// (C12): the ledgered Gate-A verdict instant the gap is measured from (the
// one Q01-GATE-A-GAP reads), the pre-registered minimum, the margin and the
// time elapsed when START was recorded.
type GateAGapRecord struct {
	GateAVerdictAt  time.Time `json:"gate_a_verdict_at"`
	RequiredSeconds float64   `json:"required_seconds"`
	MarginSeconds   float64   `json:"margin_seconds"`
	ElapsedSeconds  float64   `json:"elapsed_seconds"`
}

// gateAVerdictAt is the instant the slot's Gate-A verdict was ledgered
// (zero when none was).
func (c *Controller) gateAVerdictAt(seq int64) time.Time {
	var at time.Time
	for _, e := range c.ledger.Entries() {
		// C14-COMPOUND: the gap counts from the slot's last Gate-A verdict
		// (member B's for a compound slot; no B record exists otherwise).
		if (e.Kind == KindGateAVerdict || e.Kind == KindGateABVerdict) && e.Sequence == seq {
			at = e.At
		}
	}

	return at
}

// gateAGapRequired is the pre-registered minimum Gate-A gap (the pinned Q01
// record's timing.min_gate_a_gap_seconds, the value Q01 judges); ok is
// false when no Q01 record is pinned (every gated episode is REVIEW then).
func (c *Controller) gateAGapRequired() (time.Duration, bool) {
	// C14-COMPOUND: a compound authority's gap is its q01c record's.
	if c.Cfg.D9.Pilot.Authority.IsDependentCompound() {
		q := c.Cfg.D9.CompoundQuiescence
		if q == nil {
			return 0, false
		}

		return time.Duration(q.MinGateAGapSeconds * float64(time.Second)), true
	}
	q := c.Cfg.D9.QuiescenceTolerances
	if q == nil {
		return 0, false
	}

	return time.Duration(q.Record.Timing.MinGateAGapSeconds * float64(time.Second)), true
}

// awaitGateAGap (C12) holds an admitted gated slot, with no world, until
// the pre-registered minimum Gate-A gap plus GateAGapMargin has elapsed
// since the ledgered Gate-A verdict. The episode's baseline starts after
// START and its world's deploy, so it can never begin inside the gap. The
// gap is not redefined: Q01-GATE-A-GAP still measures the sealed baseline
// start against the same verdict instant, and START re-checks the elapsed
// time (startGateAGap). A human STOP during the wait is honoured at the
// boundary and closes the slot consumed; cancellation closes it consumed
// (H24).
func (c *Controller) awaitGateAGap(ctx context.Context, seq int64, base ClosedRecord) error {
	required, ok := c.gateAGapRequired()
	if !ok {
		return nil
	}
	at := c.gateAVerdictAt(seq)
	if at.IsZero() {
		return c.closeConsumed(seq, base, NewStop("Q01", seq, "GATE_A_GAP", "no ledgered Gate-A verdict to measure the Gate-A gap from"))
	}
	until := at.Add(required + GateAGapMargin)
	for {
		now := c.now()
		if !now.Before(until) {
			return nil
		}
		if req, _, _ := ReadStopRequest(c.StopRequestPath(), c.Cfg.Sealed.Authority.CampaignID); req != nil {
			if stops, ok := asStops(c.boundary(seq)); ok {
				return c.closeConsumed(seq, base, stops...)
			}
		}
		wait := until.Sub(now)
		if wait > 5*time.Second {
			wait = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return c.closeConsumed(seq, base, NewStop("H24", seq, "GATE_A_GAP", "cancelled during the Gate-A gap wait: %v", ctx.Err()))
		case <-c.after(wait):
		}
	}
}

// startGateAGap is the gated slot's START evidence (nil without a pinned
// Q01 record): the elapsed time since the Gate-A verdict must already
// cover the minimum gap plus the margin, or the slot closes consumed with
// Q01 before any episode world (a clock that moved backwards, a skipped
// wait).
func (c *Controller) startGateAGap(seq int64, base ClosedRecord) (*GateAGapRecord, error) {
	required, ok := c.gateAGapRequired()
	if !ok {
		return nil, nil
	}
	at := c.gateAVerdictAt(seq)
	elapsed := c.now().Sub(at)
	r := &GateAGapRecord{GateAVerdictAt: at, RequiredSeconds: required.Seconds(), MarginSeconds: GateAGapMargin.Seconds(), ElapsedSeconds: elapsed.Seconds()}
	if at.IsZero() || elapsed < required+GateAGapMargin {
		return nil, c.closeConsumed(seq, base, NewStop("Q01", seq, "START", "Gate-A gap at START %.1f s < pre-registered %.1f s + margin %.1f s (verdict at %v)",
			elapsed.Seconds(), required.Seconds(), GateAGapMargin.Seconds(), at))
	}

	return r, nil
}

// custodySegmentRE is one identity segment of a custody key.
var custodySegmentRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// CustodyKeyBase is a closed slot's custody key root (C12):
// <prefix>/<campaign>/<case>/<P0000NN>/<episode>, or without the case
// segment for an authority with no case partition. Every segment is an
// immutable sealed identity (campaign authority, case partition, slot
// sequence, episode id), so two cases (or two campaigns) whose slots share
// a sequence number never share a key; the writer stays no-clobber, so a
// repeated identity is refused, never overwritten.
func CustodyKeyBase(prefix, campaign, caseID string, seq int64, episodeID string) (string, error) {
	segs := []string{campaign}
	if caseID != "" {
		segs = append(segs, caseID)
	}
	segs = append(segs, production.ProductionID(seq), episodeID)
	for _, s := range segs {
		if !custodySegmentRE.MatchString(s) || strings.Contains(s, "..") {
			return "", fmt.Errorf("custody key segment %q is not a plain identity", s)
		}
	}

	return prefix + "/" + strings.Join(segs, "/"), nil
}

// boundSlot is the schedule slot with the parameter its Gate-A admitted
// (what the evaluator truth of the episode must carry).
func boundSlot(slot production.Slot, rung map[string]int64) production.Slot {
	f := *slot.Fault
	f.Params, f.ParametersSealed = cloneInt64(rung), true
	slot.Fault = &f

	return slot
}

// closeConsumed closes a consumed slot STOPPED with the worst stop.
func (c *Controller) closeConsumed(seq int64, base ClosedRecord, stops ...Stop) error {
	closing := base
	closing.Outcome, closing.OutcomeClass, closing.StopRule = OutcomeStopped, ClassStoppedOutcome, Worst(stops).Rule
	if err := c.closeSlot(seq, closing, true); err != nil {
		return err
	}

	return fired(stops)
}

// guardRule maps a guard verdict rule; anything but a breach is a missing
// verdict (fail closed).
func guardRule(r string) RuleID {
	if r == "B03" {
		return "B03"
	}

	return "B04"
}

// d9BudgetStops is the slot and epoch budget check (B01/B02) at phase.
func (c *Controller) d9BudgetStops(seq int64, phaseName string) []Stop {
	if !c.d9() {
		return nil
	}
	b, err := c.budget()
	if err != nil {
		return []Stop{NewStop("B02", seq, phaseName, "budget: %v", err)}
	}
	g := c.st.Gen(seq)
	epoch, _ := production.EpochOf(seq)
	phase := slotbudget.PhaseEpisode
	if g.GateAStarted {
		phase = slotbudget.PhaseEpisodeAfterGateA
	}
	if v := b.Check(c.now(), g.SelectedAt, c.st.EpochSealedAt[epoch], phase); !v.OK() {
		return []Stop{NewStop(RuleID(v.RuleID), seq, phaseName, "%s", strings.Join(v.Reasons, "; "))}
	}

	return nil
}

// d9EpisodeWatch is the D9 part of the episode poll: the slot and epoch
// budget (B01/B02) and the guard heartbeat (B04).
func (c *Controller) d9EpisodeWatch(seq int64) []Stop {
	if !c.d9() {
		return nil
	}
	stops := c.d9BudgetStops(seq, "EPISODE_RUNNING")
	if err := c.Cfg.D9.Guard.Live(seq, GuardStepEpisode); err != nil {
		stops = append(stops, NewStop("B04", seq, "EPISODE_RUNNING", "guard heartbeat lost: %v", err))
	}

	return stops
}

// externalAdmission seals the stage (custody, C01), runs the external DQ +
// eligibility tools on it and records the verdict (E3). It returns the
// deciding disposition: TRAINABLE only for a verified external ELIGIBLE.
func (c *Controller) externalAdmission(ctx context.Context, seq int64, slot production.Slot, plan production.SlotPlan, internal string) (string, error) {
	// LW-2: the stage is the slot's episode directory (the Day 8 stage
	// layout the external validator reads: run/ = the arena-gate run tree,
	// state/ = runner and guard, the launcher's admission evidence, the plan,
	// the credential copy and the sealed Gate-A sub-stage), not the run tree.
	stage := EpisodeStageDir(plan.RunDir)
	_, sealSHA, err := custody.SealSlot(stage)
	if err != nil {
		return "", NewStop("C01", seq, "STAGE_SEAL", "seal of the stage %s: %v", stage, err)
	}
	if v := custody.Reverify(stage, sealSHA); !v.OK() {
		return "", NewStop("C01", seq, "STAGE_SEAL", "stage re-verify: %v", v.Reasons)
	}
	if err := c.record(KindStageSealed, seq, StageSealedRecord{ManifestSHA256: sealSHA}); err != nil {
		return "", err
	}
	v := c.externalDQ(ctx, slot, plan, sealSHA, internal)
	if err := c.record(KindExternalDQ, seq, ExternalDQRecord{VerdictSHA256: v.SHA256(), Verdict: v, StageSeal: sealSHA}); err != nil {
		return "", err
	}
	if v.RuleID != "" {
		return "", NewStop(RuleID(v.RuleID), seq, "EXTERNAL_DQ", "external %q, internal %q: %s", v.ExternalVerdict, internal, strings.Join(v.Reasons, "; "))
	}
	if v.Eligible {
		return "TRAINABLE", nil
	}

	return "NOT_TRAINABLE", nil
}

// closeCustody seals the slot's episode and evaluator-private trees with
// custody.SealSlot, re-verifies each immediately and records both manifest
// digests in GENERATION_CLOSED (E6). A seal or re-verify failure closes the
// slot STOPPED with C01 and pauses; the returned stop is raised after the
// close (never a second close).
func (c *Controller) closeCustody(seq int64, r ClosedRecord) error {
	l := c.layout()
	var bad []string
	for _, t := range []struct {
		dir string
		dst *string
	}{{l.EpisodeDir(seq), &r.EpisodeManifestSHA256}, {l.PrivateDir(seq), &r.PrivateManifestSHA256}} {
		if _, err := os.Stat(t.dir); errors.Is(err, os.ErrNotExist) {
			continue
		}
		// LW-2: the D9 episode stage was sealed once before the external DQ
		// judged it; the close re-verifies that very seal (never a second
		// seal, so the custody tree is exactly the judged one).
		if g := c.st.Gen(seq); c.d9() && t.dir == l.EpisodeDir(seq) && g != nil && g.StageSeal != "" {
			if v := custody.Reverify(t.dir, g.StageSeal); !v.OK() {
				bad = append(bad, fmt.Sprintf("re-verify of the judged stage %s: %v", t.dir, v.Reasons))
				continue
			}
			*t.dst = g.StageSeal
			continue
		}
		_, sha, err := custody.SealSlot(t.dir)
		if err != nil {
			bad = append(bad, fmt.Sprintf("seal %s: %v", t.dir, err))
			continue
		}
		if v := custody.Reverify(t.dir, sha); !v.OK() {
			bad = append(bad, fmt.Sprintf("re-verify %s: %v", t.dir, v.Reasons))
			continue
		}
		*t.dst = sha
	}
	if len(bad) == 0 {
		return c.record(KindClosed, seq, r)
	}
	s := NewStop("C01", seq, "SEAL", "%s", strings.Join(bad, "; "))
	if r.Outcome != OutcomeGateANotQualified {
		r.Outcome, r.OutcomeClass, r.StopRule = OutcomeStopped, ClassStoppedOutcome, "C01"
	}
	if err := c.record(KindClosed, seq, r); err != nil {
		return err
	}

	return errPatternStop{fired([]Stop{s})}
}

// uploadPending uploads and independently reads back every closed slot
// whose sealed trees are not off-VM yet (E6), before the next slot.
func (c *Controller) uploadPending(seq int64) error {
	d := c.Cfg.D9
	var pending []int64
	for s, g := range c.st.Gens {
		if g.Closed && s < seq && g.Closing != nil && (g.Closing.EpisodeManifestSHA256 != "" || g.Closing.PrivateManifestSHA256 != "") && !c.st.Uploaded[s] {
			pending = append(pending, s)
		}
	}
	sort.Slice(pending, func(i, j int) bool { return pending[i] < pending[j] })
	l := c.layout()
	campaign := c.Cfg.Sealed.Authority.CampaignID
	for _, s := range pending {
		g := c.st.Gen(s)
		rec := UploadRecord{Trees: map[string]string{}}
		// Truth isolation (A7-P2-F3; C10 TRAIN-ROOT-LEAK-1): both sealed
		// trees go to the evaluator-private root, which shares no string
		// prefix with the training-readable one (checkD9). The episode stage
		// is evidence, not a model-facing export: its archive carries
		// evaluator/truth.json (fault ids, targets, windows, slot
		// mappings), its plan names the fault, its dataset manifest the
		// scenario and fault windows, and a gated slot's Gate-A sub-stage
		// alone reveals the arm. Nothing is uploaded to the training root
		// until a reviewed D9 model-facing export (BrainView plus a separate
		// labels tree behind a truth scan) exists.
		caseID := ""
		if p := d.Pilot.Authority.CasePartition; p != nil {
			caseID = p.CaseID
		}
		episodeID := ""
		if g.Selected != nil {
			episodeID = g.Selected.EpisodeID
		}
		base, err := CustodyKeyBase(privatePrefix(d), campaign, caseID, s, episodeID)
		if err != nil {
			return NewStop("C02", seq, "BOUNDARY", "custody key of P%06d: %v", s, err)
		}
		for _, t := range []struct{ name, dir, sha, prefix string }{
			{"episode", l.EpisodeDir(s), g.Closing.EpisodeManifestSHA256, base + "/episode"},
			{"private", l.PrivateDir(s), g.Closing.PrivateManifestSHA256, base + "/private"},
		} {
			if t.sha == "" {
				continue
			}
			v := custody.UploadSealed(context.Background(), d.Uploader, d.Reader, t.dir, t.sha, t.prefix)
			rec.Receipts = append(rec.Receipts, v.Receipts...)
			if !v.OK() {
				rule := RuleID(v.RuleID)
				if rule != "C01" {
					rule = "C02"
				}

				return NewStop(rule, seq, "BOUNDARY", "off-VM custody of P%06d %s: %v", s, t.name, v.Reasons)
			}
			rec.Trees[t.name] = t.sha
		}
		if err := c.record(KindUploadVerified, s, rec); err != nil {
			return err
		}
	}

	return nil
}

// admitNextSlot refuses (B02) a next slot whose worst case no longer fits
// before the epoch deadline.
func (c *Controller) admitNextSlot(seq int64) error {
	epoch, idx := production.EpochOf(seq)
	start, ok := c.st.EpochSealedAt[epoch]
	if !ok {
		return nil // the epoch is sealed next; AuthorizeEpoch bounded it
	}
	template, err := c.Cfg.D9.Pilot.Authority.Template(epoch)
	if err != nil || idx >= len(template) {
		return nil
	}
	t := template[idx]
	rec, _ := c.st.Authorization(seq)
	runnable := rec.admitsSlot(t.EpisodeMode, t.FaultFamily, t.CompoundFamily)
	gated := runnable && t.EpisodeMode == factory.EpisodeModeControlledFault
	b, err := c.budget()
	if err != nil {
		return NewStop("B02", seq, "BOUNDARY", "budget: %v", err)
	}
	if v := b.AdmitSlot(c.now(), start, runnable, gated); !v.OK() {
		return NewStop("B02", seq, "BOUNDARY", "%s", strings.Join(v.Reasons, "; "))
	}

	return nil
}
