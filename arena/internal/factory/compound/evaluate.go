package compound

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Read windows of the sealed compound reads (INTERFACE.md section 4).
const (
	WindowAOnly   = "A_ONLY"
	WindowBEffect = "B_EFFECT"
	WindowOverlap = "OVERLAP"
	WindowPost    = "POST"
)

// ReadWindows are the four fixed read windows, in order.
var ReadWindows = []string{WindowAOnly, WindowBEffect, WindowOverlap, WindowPost}

type phase struct {
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Criterion   string    `json:"criterion"`
	StopReason  string    `json:"stop_reason"`
	Consecutive int       `json:"consecutive"`
	DurationNS  int64     `json:"duration_ns"`
}

type confirmationRead struct {
	WindowStart     time.Time        `json:"window_start"`
	WindowEnd       time.Time        `json:"window_end"`
	Outcome         string           `json:"outcome"`
	NaturalEvidence bool             `json:"natural_evidence"`
	TargetReplaced  bool             `json:"target_replaced"`
	Observations    map[string]int64 `json:"observations"`
	Reason          string           `json:"reason"`
}

type recoveryConfirmation struct {
	confirmationRead
	AfterVerdictAt  time.Time         `json:"after_verdict_at"`
	TargetClearedAt time.Time         `json:"target_cleared_at"`
	Confirmed       bool              `json:"confirmed"`
	Attribution     *confirmationRead `json:"attribution"`
}

// read is one sealed compound read (INTERFACE.md 3.1 compound_reads[]).
type read struct {
	Window          string           `json:"window"`
	Start           time.Time        `json:"start"`
	End             time.Time        `json:"end"`
	NaturalEvidence bool             `json:"natural_evidence"`
	Reason          string           `json:"reason"`
	Observations    map[string]int64 `json:"observations"`
}

// edgeRead is one sealed call-slot read (INTERFACE.md 3.1 compound_edges[]).
type edgeRead struct {
	Window string      `json:"window"`
	Start  time.Time   `json:"start"`
	End    time.Time   `json:"end"`
	Reason string      `json:"reason"`
	Counts []edgeCount `json:"counts"`
}

type edgeCount struct {
	Service   string `json:"service"`
	Slot      string `json:"slot"`
	Exercised int64  `json:"exercised"`
	Failed    int64  `json:"failed"`
}

type drainCheck struct {
	At       time.Time `json:"at"`
	Drained  bool      `json:"drained"`
	Deferred bool      `json:"deferred"`
}

type faultPhase struct {
	FaultID              string                `json:"fault_id"`
	AppliedAt            time.Time             `json:"applied_at"`
	ClearedAt            time.Time             `json:"cleared_at"`
	Effect               phase                 `json:"effect"`
	Recovery             phase                 `json:"recovery"`
	RecoveryAnchor       string                `json:"recovery_anchor"`
	RecoveryMode         string                `json:"recovery_mode"`
	RecoveryConfirmation *recoveryConfirmation `json:"recovery_confirmation"`
	CompoundReads        []read                `json:"compound_reads"`
	DrainChecks          []drainCheck          `json:"drain_checks"`
}

type manifest struct {
	EpisodeID       string    `json:"episode_id"`
	EpisodeSeed     int64     `json:"episode_seed"`
	CatalogueID     string    `json:"catalogue_id"`
	ScenarioShape   string    `json:"scenario_shape"`
	ScenarioVersion int       `json:"scenario_version"`
	WindowStart     time.Time `json:"window_start"`
	WindowEnd       time.Time `json:"window_end"`
	EpisodeState    string    `json:"episode_state"`
	CleanupState    string    `json:"cleanup_state"`
	ArchiveComplete bool      `json:"archive_complete"`
	Phases          struct {
		Policy struct {
			EffectMinEvidenceNS int64 `json:"effect_min_evidence_ns"`
			EffectConsecutive   int   `json:"effect_consecutive"`
			RecoveryConsecutive int   `json:"recovery_consecutive"`
		} `json:"policy"`
		EpisodeEnd    time.Time    `json:"episode_end"`
		Baseline      phase        `json:"baseline"`
		Observation   phase        `json:"observation"`
		Faults        []faultPhase `json:"faults"`
		CompoundEdges []edgeRead   `json:"compound_edges"`
	} `json:"phases"`
	Decision struct {
		Disposition   string `json:"disposition"`
		RecoveryClass string `json:"recovery_class"`
	} `json:"decision"`
}

type journal struct {
	EpisodeID           string    `json:"episode_id"`
	FaultID             string    `json:"fault_id"`
	State               string    `json:"state"`
	Actuation           string    `json:"actuation"`
	Recovery            string    `json:"recovery"`
	RecoveryMode        string    `json:"recovery_mode"`
	AppliedAt           time.Time `json:"applied_at"`
	RemovedAt           time.Time `json:"removed_at"`
	Deadline            time.Time `json:"deadline"`
	RecoveryDeadline    time.Time `json:"recovery_deadline"`
	LastProgressAt      time.Time `json:"last_progress_at"`
	TargetIdentity      string    `json:"target_identity"`
	TargetIdentityKnown bool      `json:"target_identity_known"`
}

// windows are the judged instants and windows (INTERFACE.md section 4).
type windows struct {
	t0, end                 window
	aA, rA, aB, rB          float64
	tLast, tClear           float64
	BL, obs, PRE, AJ, XB    window
	OJ, REF, RA, RB, RJ, RG window
	reads                   map[string]window
}

type evaluation struct {
	in     Inputs
	tol    Tolerances
	checks []Check
	m      manifest
	jA, jB journal
	fA, fB *faultPhase
	w      windows
	wOK    bool
	topo   *topology
	x      *export
	// reads[fault][window], edges[window] (only well-formed reads).
	reads map[string]map[string]read
	edges map[string]edgeRead
	// recovery judged: Q01C-RECOVERY-WINDOW passed.
	judged bool
}

func (e *evaluation) add(id, status, detail string, values map[string]float64) {
	e.checks = append(e.checks, Check{ID: id, Status: status, Detail: detail, Values: values})
}

// Evaluate judges in. It never panics on malformed evidence: every problem
// is a check, and a panic is recovered as a MISSING check.
func Evaluate(in Inputs) (v Verdict) {
	sum := sha256.Sum256(in.TolerancesRecord)
	v = Verdict{Schema: VerdictSchema, Contract: Contract, Scenario: in.Scenario, EpisodeID: in.EpisodeID,
		Actuators: []string{in.A.ActuatorID, in.B.ActuatorID}, TolerancesSHA256: hex.EncodeToString(sum[:]),
		DependencySHA256: in.Dependency.RecordSHA256}
	e := &evaluation{in: in, reads: map[string]map[string]read{}, edges: map[string]edgeRead{}}
	func() {
		defer func() {
			if r := recover(); r != nil {
				e.add("Q01C-INTERNAL", StatusMissing, fmt.Sprintf("evaluation aborted: %v", r), nil)
			}
		}()
		e.run()
	}()

	return finish(v, e.checks)
}

// finish computes the hypotheses and the outcome from the checks: any FAIL
// is REJECT; any MISSING or other non-PASS status, or any absent required
// check, is INCONCLUSIVE; only a complete all-PASS verdict is PASS.
func finish(v Verdict, checks []Check) Verdict {
	v.Checks = checks
	if v.Checks == nil {
		v.Checks = []Check{}
	}
	got := map[string]string{}
	rank := func(s string) int {
		switch s {
		case StatusPass:
			return 0
		case StatusFail:
			return 2
		}
		return 1
	}
	fail, notPass := false, false
	for _, c := range checks {
		if prev, dup := got[c.ID]; !dup || rank(c.Status) > rank(prev) {
			got[c.ID] = c.Status
		}
		switch c.Status {
		case StatusPass:
		case StatusFail:
			fail = true
		default:
			notPass = true
		}
	}
	v.Hypotheses = map[string]string{}
	for _, h := range Hypotheses {
		st := StatusPass
		for _, id := range h.Checks {
			s, ok := got[id]
			switch {
			case !ok:
				if st != StatusFail {
					st = StatusMissing
				}
				notPass = true
			case s == StatusFail:
				st = StatusFail
			case s != StatusPass && st != StatusFail:
				st = StatusMissing
			}
		}
		v.Hypotheses[h.ID] = st
	}
	switch {
	case fail:
		v.Outcome = OutcomeReject
	case notPass:
		v.Outcome = OutcomeInconclusive
	default:
		v.Outcome = OutcomePass
	}
	v.Reasons = []string{}
	for _, c := range checks {
		if c.Status != StatusPass {
			v.Reasons = append(v.Reasons, fmt.Sprintf("%s %s: %s", c.ID, c.Status, c.Detail))
		}
	}
	var absent []string
	for _, id := range RequiredChecks() {
		if _, ok := got[id]; !ok {
			absent = append(absent, id)
		}
	}
	if len(absent) > 0 {
		v.Reasons = append(v.Reasons, "not judged (absent, never PASS): "+strings.Join(absent, ", "))
	}

	return v
}

func (e *evaluation) run() {
	in := e.in
	// Q01C-TOL: the exact pinned bytes, a valid record bound to this campaign.
	sum := sha256.Sum256(in.TolerancesRecord)
	if got := hex.EncodeToString(sum[:]); got != in.TolerancesSHA256 {
		e.add("Q01C-TOL", StatusFail, fmt.Sprintf("the tolerance record's sha256 %s is not the pinned %q", got, in.TolerancesSHA256), nil)
		return
	}
	spec := DC1Schedule
	if in.Schedule != nil {
		spec = *in.Schedule
	}
	tol, err := ParseTolerancesFor(in.TolerancesRecord, spec)
	if err != nil {
		e.add("Q01C-TOL", StatusMissing, err.Error(), nil)
		return
	}
	if tol.CampaignID != in.CampaignID || tol.ClusterUID != in.ClusterUID {
		e.add("Q01C-TOL", StatusFail, fmt.Sprintf("record bound to campaign %q / cluster %q, the slot is %q / %q", tol.CampaignID, tol.ClusterUID, in.CampaignID, in.ClusterUID), nil)
		return
	}
	e.tol = tol
	e.add("Q01C-TOL", StatusPass, "", nil)

	run := filepath.Join(in.StageDir, "run")
	if !e.identity(run) {
		return
	}
	e.topology(run)
	e.noCascade()
	e.gateA()
	e.capture(run)
	e.instants()
	e.parseReads()
	e.activation()
	e.disposition()
	if !e.windowsCheck() {
		return
	}
	e.gateAGap()
	if !e.telemetry() {
		return
	}
	e.baseline()
	e.stationary("Q01C-PRE-INJECTION", e.w.BL, e.w.PRE, e.w.PRE, e.tol.PreInjection)
	e.effectA()
	e.effectB()
	e.overlap()
	e.distinct()
	e.propagation()
	e.userFacing()
	e.recoveryA()
	e.recoveryB(run)
	e.drain()
	e.judged = e.recoveryWindow()
	if e.judged {
		e.stationary("Q01C-POST-RECOVERY", e.w.BL, e.w.RJ, e.w.RG, e.tol.PostRecovery)
		e.familyRecovery()
	} else {
		for _, id := range []string{"Q01C-POST-RECOVERY", "Q01C-FAMILY-RECOVERY-A", "Q01C-FAMILY-RECOVERY-B"} {
			e.add(id, StatusMissing, "not judged: Q01C-RECOVERY-WINDOW did not show a post-fault window", nil)
		}
	}
	e.postReads()
}

// identity is Q01C-ID: the pre-registered DC-1 episode, exactly its two
// faults in order, both journals.
func (e *evaluation) identity(run string) bool {
	in := e.in
	var ids []string
	if in.Scenario != Scenario {
		ids = append(ids, fmt.Sprintf("scenario %q is not %s", in.Scenario, Scenario))
	}
	if in.A.ActuatorID != ActuatorA || in.B.ActuatorID != ActuatorB {
		ids = append(ids, fmt.Sprintf("roots %q, %q: DC-1 is exactly A=%s then B=%s", in.A.ActuatorID, in.B.ActuatorID, ActuatorA, ActuatorB))
	}
	if in.A.TargetService == "" || in.B.TargetService == "" || in.A.TargetService == in.B.TargetService {
		ids = append(ids, fmt.Sprintf("targets X %q and Y %q must be two distinct services", in.A.TargetService, in.B.TargetService))
	}
	if in.A.TargetSlot != "" || in.B.TargetSlot != "" {
		ids = append(ids, "DC-1 targets are services (no target slot)")
	}
	if pc, ok := in.B.Params["pod_count"]; !ok || pc != 1 {
		ids = append(ids, fmt.Sprintf("B pod_count %v: the demonstrated F01 envelope is exactly one pod", in.B.Params["pod_count"]))
	}
	if lat, ok := in.A.Params["latency_ms"]; !ok || !(lat > 0) {
		ids = append(ids, fmt.Sprintf("A latency_ms %v", in.A.Params["latency_ms"]))
	}
	if err := readJSON(filepath.Join(run, "dataset", in.EpisodeID+".json"), &e.m); err != nil {
		if len(ids) > 0 {
			e.add("Q01C-ID", StatusFail, strings.Join(ids, "; "), nil)
			return false
		}
		e.add("Q01C-ID", StatusMissing, "dataset manifest: "+err.Error(), nil)
		return false
	}
	m := e.m
	if m.EpisodeID != in.EpisodeID || m.EpisodeSeed != in.Seed {
		ids = append(ids, fmt.Sprintf("manifest episode %s seed %d, slot %s seed %d", m.EpisodeID, m.EpisodeSeed, in.EpisodeID, in.Seed))
	}
	if m.ScenarioShape != ScenarioShape || m.CatalogueID != ScenarioShape || m.ScenarioVersion != ScenarioVersion {
		ids = append(ids, fmt.Sprintf("scenario shape %q catalogue %q version %d is not the DC-1 harness identity %s v%d", m.ScenarioShape, m.CatalogueID, m.ScenarioVersion, ScenarioShape, ScenarioVersion))
	}
	fs := m.Phases.Faults
	if len(fs) != 2 || fs[0].FaultID != ActuatorA || fs[1].FaultID != ActuatorB {
		var got []string
		for _, f := range fs {
			got = append(got, f.FaultID)
		}
		ids = append(ids, fmt.Sprintf("manifest faults %v, want exactly [%s %s] in this order", got, ActuatorA, ActuatorB))
	}
	if len(ids) > 0 {
		e.add("Q01C-ID", StatusFail, strings.Join(ids, "; "), nil)
		return false
	}
	e.fA, e.fB = &e.m.Phases.Faults[0], &e.m.Phases.Faults[1]
	for _, j := range []struct {
		id  string
		out *journal
	}{{ActuatorA, &e.jA}, {ActuatorB, &e.jB}} {
		if err := readJSON(filepath.Join(run, "journal", in.EpisodeID, j.id+".json"), j.out); err != nil {
			e.add("Q01C-ID", StatusMissing, "fault journal record: "+err.Error(), nil)
			return false
		}
		if j.out.EpisodeID != in.EpisodeID || j.out.FaultID != j.id {
			e.add("Q01C-ID", StatusFail, fmt.Sprintf("journal %s/%s, want %s/%s", j.out.EpisodeID, j.out.FaultID, in.EpisodeID, j.id), nil)
			return false
		}
	}
	e.add("Q01C-ID", StatusPass, "", nil)

	return true
}

// gateA is Q01C-GATE-A: both sequential Gate-A stages QUALIFIED at the
// slot's exact bindings, A before B, the stage copies equal to the ledger.
func (e *evaluation) gateA() {
	var fails, miss []string
	for _, g := range []struct {
		name string
		v    GateAVerdict
		root Root
		copy string
	}{{"A", e.in.GateA, e.in.A, "gate-a-CONTROLLER-GATE-A-VERDICT.json"}, {"B", e.in.GateAB, e.in.B, "gate-a-b-CONTROLLER-GATE-A-VERDICT.json"}} {
		if g.v.State == "" || g.v.At.IsZero() || g.v.ReceiptSHA256 == "" {
			miss = append(miss, fmt.Sprintf("no ledgered Gate-A verdict for root %s", g.name))
			continue
		}
		if g.v.State != "QUALIFIED" {
			fails = append(fails, fmt.Sprintf("root %s Gate-A %s", g.name, g.v.State))
		}
		if g.v.ActuatorID != g.root.ActuatorID || g.v.TargetService != g.root.TargetService {
			fails = append(fails, fmt.Sprintf("root %s Gate-A bound to %s/%s, the root is %s/%s", g.name, g.v.ActuatorID, g.v.TargetService, g.root.ActuatorID, g.root.TargetService))
		}
		var c struct {
			State         string `json:"state"`
			ReceiptSHA256 string `json:"receipt_sha256"`
			SealSHA256    string `json:"seal_sha256"`
		}
		if err := readJSON(filepath.Join(e.in.StageDir, g.copy), &c); err != nil {
			miss = append(miss, fmt.Sprintf("root %s stage verdict copy: %v", g.name, err))
			continue
		}
		if c.State != g.v.State || c.ReceiptSHA256 != g.v.ReceiptSHA256 || c.SealSHA256 != g.v.SealSHA256 {
			fails = append(fails, fmt.Sprintf("root %s stage verdict copy %s/%s/%s differs from the ledger %s/%s/%s", g.name, c.State, c.ReceiptSHA256, c.SealSHA256, g.v.State, g.v.ReceiptSHA256, g.v.SealSHA256))
		}
	}
	if len(miss) == 0 && !e.in.GateA.At.Before(e.in.GateAB.At) {
		fails = append(fails, fmt.Sprintf("Gate-A A (%v) did not precede Gate-A B (%v): the stages are sequential", e.in.GateA.At, e.in.GateAB.At))
	}
	if len(miss) == 0 && e.in.GateA.ReceiptSHA256 == e.in.GateAB.ReceiptSHA256 {
		fails = append(fails, "both roots carry the same Gate-A receipt (one receipt per root)")
	}
	switch {
	case len(fails) > 0:
		e.add("Q01C-GATE-A", StatusFail, strings.Join(append(fails, miss...), "; "), nil)
	case len(miss) > 0:
		e.add("Q01C-GATE-A", StatusMissing, strings.Join(miss, "; "), nil)
	default:
		e.add("Q01C-GATE-A", StatusPass, "", nil)
	}
}

// instants computes the sealed instants and windows (INTERFACE.md 4).
func (e *evaluation) instants() {
	w := &e.w
	t := e.tol
	ph := e.m.Phases
	w.aA, w.rA = unix(e.jA.AppliedAt), unix(e.jA.RemovedAt)
	w.aB, w.rB = unix(e.jB.AppliedAt), unix(e.jB.RemovedAt)
	w.tLast = math.Max(math.Max(w.rA, w.rB), math.Max(unix(e.fA.ClearedAt), unix(e.fB.ClearedAt)))
	eB := t.MemberB.EffectWindow.EndOffsetSeconds
	M := t.AnchoredMember.MaxEffectAfterRemovalSeconds
	off := t.RecoveryObservation.StartOffsetSeconds
	w.tClear = math.Max(w.tLast, w.aB+M)
	w.BL = window{unix(ph.Baseline.Start), unix(ph.Baseline.End)}
	w.obs = window{unix(ph.Observation.Start), unix(ph.Observation.End)}
	w.PRE = window{math.Max(w.obs.a, w.aA-t.Timing.PreInjectionSeconds), w.aA}
	w.AJ = window{w.aA + t.MemberA.EffectWindow.StartOffsetSeconds, w.aB}
	w.XB = window{w.aB + t.MemberB.EffectWindow.StartOffsetSeconds, w.aB + eB}
	w.OJ = window{w.aB, w.rA}
	w.REF = window{w.PRE.a, w.aB}
	w.RA = window{unix(e.fA.Recovery.Start), unix(e.fA.Recovery.End)}
	w.RB = window{unix(e.fB.Recovery.Start), unix(e.fB.Recovery.End)}
	rEnd := math.Max(w.RA.b, w.RB.b)
	w.RJ = window{w.tClear + off, rEnd}
	w.RG = window{w.tClear, rEnd}
	w.end = window{unix(e.m.WindowEnd), unix(e.m.WindowEnd)}
	w.t0 = window{unix(e.m.WindowStart), unix(e.m.WindowStart)}
	w.reads = map[string]window{
		WindowAOnly:   {w.aA, w.aB},
		WindowBEffect: {w.aB, w.aB + eB},
		WindowOverlap: {w.aB, w.rA},
		WindowPost:    {w.tLast + off, w.obs.b},
	}
}

// parseReads is Q01C-READS: both faults' four reads and the four call-slot
// reads are present, of exactly the fixed windows, readable, natural, and
// carry every observation q01c judges.
func (e *evaluation) parseReads() {
	skew := e.tol.Timing.MaxClockSkewSeconds
	var fails, miss []string
	near := func(t time.Time, want float64) bool { return !t.IsZero() && math.Abs(unix(t)-want) <= skew }
	for _, f := range []struct {
		id     string
		fp     *faultPhase
		signal string
	}{{ActuatorA, e.fA, SignalA}, {ActuatorB, e.fB, SignalB}} {
		byW := map[string]read{}
		for _, r := range f.fp.CompoundReads {
			if _, dup := byW[r.Window]; dup {
				fails = append(fails, fmt.Sprintf("%s: two %s reads", f.id, r.Window))
			}
			byW[r.Window] = r
		}
		e.reads[f.id] = map[string]read{}
		for _, name := range ReadWindows {
			r, ok := byW[name]
			want := e.w.reads[name]
			switch {
			case !ok:
				miss = append(miss, fmt.Sprintf("%s: no %s read", f.id, name))
			case !near(r.Start, want.a) || !near(r.End, want.b):
				fails = append(fails, fmt.Sprintf("%s %s read [%v, %v) is not the fixed window [%.3f, %.3f) within %.0f s", f.id, name, r.Start, r.End, want.a, want.b, skew))
			case r.Reason != "" || !r.NaturalEvidence:
				miss = append(miss, fmt.Sprintf("%s %s read unusable (natural=%t reason %q)", f.id, name, r.NaturalEvidence, r.Reason))
			default:
				_, a := r.Observations["exercised_ops"]
				_, b := r.Observations[f.signal]
				_, c := r.Observations["mutation_present"]
				if !a || !b || !c {
					miss = append(miss, fmt.Sprintf("%s %s read lacks exercised_ops / %s / mutation_present", f.id, name, f.signal))
				} else {
					e.reads[f.id][name] = r
				}
			}
		}
		for name := range byW {
			if _, ok := e.w.reads[name]; !ok {
				fails = append(fails, fmt.Sprintf("%s: unknown read window %q", f.id, name))
			}
		}
	}
	byW := map[string]edgeRead{}
	for _, r := range e.m.Phases.CompoundEdges {
		if _, dup := byW[r.Window]; dup {
			fails = append(fails, fmt.Sprintf("two %s call-slot reads", r.Window))
		}
		byW[r.Window] = r
	}
	for _, name := range ReadWindows {
		r, ok := byW[name]
		want := e.w.reads[name]
		switch {
		case !ok:
			miss = append(miss, fmt.Sprintf("no %s call-slot read", name))
		case !near(r.Start, want.a) || !near(r.End, want.b):
			fails = append(fails, fmt.Sprintf("%s call-slot read [%v, %v) is not the fixed window [%.3f, %.3f)", name, r.Start, r.End, want.a, want.b))
		case r.Reason != "":
			miss = append(miss, fmt.Sprintf("%s call-slot read unusable (%s)", name, r.Reason))
		default:
			have := map[Edge]bool{}
			for _, c := range r.Counts {
				if have[Edge{c.Service, c.Slot}] {
					fails = append(fails, fmt.Sprintf("%s call-slot read lists %s/%s twice", name, c.Service, c.Slot))
				}
				have[Edge{c.Service, c.Slot}] = true
				if c.Exercised < 0 || c.Failed < 0 || c.Failed > c.Exercised {
					fails = append(fails, fmt.Sprintf("%s call-slot read %s/%s exercised %d failed %d is inconsistent", name, c.Service, c.Slot, c.Exercised, c.Failed))
				}
			}
			complete := e.topo != nil
			if e.topo != nil {
				for _, ed := range append(append([]Edge{}, e.topo.xCallers...), e.topo.edges()...) {
					if !have[ed] {
						miss = append(miss, fmt.Sprintf("%s call-slot read has no count for %s/%s", name, ed.Service, ed.Slot))
						complete = false
					}
				}
			}
			if complete {
				e.edges[name] = r
			}
		}
	}
	sort.Strings(fails)
	sort.Strings(miss)
	switch {
	case len(fails) > 0:
		e.add("Q01C-READS", StatusFail, strings.Join(append(fails, miss...), "; "), nil)
	case len(miss) > 0:
		e.add("Q01C-READS", StatusMissing, strings.Join(miss, "; "), nil)
	default:
		e.add("Q01C-READS", StatusPass, "", nil)
	}
}

// obs returns fault id's observation k in window name (ok false when the
// read is not usable).
func (e *evaluation) obs(id, name, k string) (int64, bool) {
	r, ok := e.reads[id][name]
	if !ok {
		return 0, false
	}
	v, ok := r.Observations[k]

	return v, ok
}

// edgeSum sums the call-slot read of window name over edges.
func (e *evaluation) edgeSum(name string, edges []Edge) (exercised, failed int64, ok bool) {
	r, ok := e.edges[name]
	if !ok {
		return 0, 0, false
	}
	want := map[Edge]bool{}
	for _, ed := range edges {
		want[ed] = true
	}
	for _, c := range r.Counts {
		if want[Edge{c.Service, c.Slot}] {
			exercised, failed = exercised+c.Exercised, failed+c.Failed
		}
	}

	return exercised, failed, true
}

// activation is Q01C-APPLY-A/-B and Q01C-REMOVE-A/-B: each fault really
// applied (journal, harness, its own actuator read) at no earlier than its
// pre-registered instant, and was removed, the journal and the manifest in
// agreement (q01's Q01-APPLY / Q01-REMOVE, per member).
func (e *evaluation) activation() {
	skew := e.tol.Timing.MaxClockSkewSeconds
	sch := e.tol.Compound.Schedule
	t0 := e.w.t0.a
	for _, f := range []struct {
		name, id, signal, win string
		j                     journal
		fp                    *faultPhase
		earliest              float64
	}{{"A", ActuatorA, SignalA, WindowAOnly, e.jA, e.fA, t0 + sch.AApplySeconds - skew},
		{"B", ActuatorB, SignalB, WindowBEffect, e.jB, e.fB, t0 + sch.BApplySeconds - skew}} {
		vals := map[string]float64{}
		var why []string
		miss := ""
		switch {
		case f.j.Actuation != "APPLIED" || f.j.AppliedAt.IsZero() || f.fp.AppliedAt.IsZero():
			why = append(why, fmt.Sprintf("journal actuation %q applied_at %v, manifest applied_at %v", f.j.Actuation, f.j.AppliedAt, f.fp.AppliedAt))
		case math.Abs(unix(f.j.AppliedAt)-unix(f.fp.AppliedAt)) > skew:
			why = append(why, fmt.Sprintf("journal and manifest disagree on applied_at by %.3f s", math.Abs(unix(f.j.AppliedAt)-unix(f.fp.AppliedAt))))
		}
		if !f.j.AppliedAt.IsZero() {
			vals["applied_after_window_start_s"] = unix(f.j.AppliedAt) - t0
			if unix(f.j.AppliedAt) < f.earliest {
				why = append(why, fmt.Sprintf("applied %.1f s after the window start, before its pre-registered instant", unix(f.j.AppliedAt)-t0))
			}
		}
		if f.fp.Effect.Criterion != "OBSERVED" {
			why = append(why, fmt.Sprintf("harness effect criterion %q", f.fp.Effect.Criterion))
		}
		ex, ok1 := e.obs(f.id, f.win, "exercised_ops")
		af, ok2 := e.obs(f.id, f.win, f.signal)
		switch {
		case !ok1 || !ok2:
			miss = fmt.Sprintf("no usable %s read of %s", f.win, f.id)
		case !(af >= 1 && ex >= af):
			why = append(why, fmt.Sprintf("its own actuator read over %s: %s=%d of exercised_ops=%d (the actuator did not see its fault applied)", f.win, f.signal, af, ex))
		default:
			vals["read_"+f.signal], vals["read_exercised_ops"] = float64(af), float64(ex)
		}
		switch {
		case len(why) > 0:
			e.add("Q01C-APPLY-"+f.name, StatusFail, strings.Join(why, "; "), vals)
		case miss != "":
			e.add("Q01C-APPLY-"+f.name, StatusMissing, miss, vals)
		default:
			e.add("Q01C-APPLY-"+f.name, StatusPass, "", vals)
		}
		switch {
		case f.j.RemovedAt.IsZero() || f.fp.ClearedAt.IsZero() || !f.j.RemovedAt.After(f.j.AppliedAt):
			e.add("Q01C-REMOVE-"+f.name, StatusFail, fmt.Sprintf("journal removed_at %v, manifest cleared_at %v", f.j.RemovedAt, f.fp.ClearedAt), nil)
		case math.Abs(unix(f.j.RemovedAt)-unix(f.fp.ClearedAt)) > skew:
			e.add("Q01C-REMOVE-"+f.name, StatusFail, fmt.Sprintf("journal and manifest disagree on removal by %.3f s", math.Abs(unix(f.j.RemovedAt)-unix(f.fp.ClearedAt))), nil)
		default:
			e.add("Q01C-REMOVE-"+f.name, StatusPass, "", map[string]float64{"active_s": unix(f.j.RemovedAt) - unix(f.j.AppliedAt)})
		}
	}
}

// disposition is q01's Q01-DISPOSITION.
func (e *evaluation) disposition() {
	m := e.m
	if m.Decision.Disposition != "TRAINABLE" || m.EpisodeState != "ARCHIVED" || m.CleanupState != "COMPLETE" || !m.ArchiveComplete {
		e.add("Q01C-DISPOSITION", StatusFail, fmt.Sprintf("manifest disposition %q state %q cleanup %q archive complete %t (an interrupted, failed or uncleaned episode is never admitted)",
			m.Decision.Disposition, m.EpisodeState, m.CleanupState, m.ArchiveComplete), nil)
		return
	}
	e.add("Q01C-DISPOSITION", StatusPass, "", nil)
}

// windowsCheck is Q01C-WINDOWS: every window ordered (FAIL), long enough
// (MISSING), inside the observation.
func (e *evaluation) windowsCheck() bool {
	w, tm := e.w, e.tol.Timing
	skew := tm.MaxClockSkewSeconds
	var order []string
	need := func(ok bool, f string, a ...any) {
		if !ok {
			order = append(order, fmt.Sprintf(f, a...))
		}
	}
	need(w.BL.a < w.BL.b && w.BL.b <= w.obs.a, "baseline [%.1f, %.1f] must end before the observation %.1f", w.BL.a, w.BL.b, w.obs.a)
	need(w.obs.a <= w.aA && w.aA < w.aB && w.aB < w.rA, "the order must be observation start <= A applied < B applied < A removed (got %.1f, %.1f, %.1f, %.1f): B starts strictly after A and while A is active",
		w.obs.a, w.aA, w.aB, w.rA)
	need(w.rB > w.aB, "B removed %.1f must follow B applied %.1f", w.rB, w.aB)
	for _, r := range []struct {
		name    string
		R       window
		cleared float64
	}{{"A", w.RA, w.rA}, {"B", w.RB, w.rB}} {
		need(r.R.a >= r.cleared-skew && r.R.b > r.R.a && r.R.b <= w.obs.b, "recovery %s [%.1f, %.1f] must follow its removal %.1f and end in the observation (end %.1f)", r.name, r.R.a, r.R.b, r.cleared, w.obs.b)
	}
	need(!e.m.Phases.EpisodeEnd.IsZero() && w.obs.b <= unix(e.m.Phases.EpisodeEnd), "the observation must end by the episode end")
	need(w.reads[WindowPost].b > w.reads[WindowPost].a, "the POST read window [%.1f, %.1f) is empty", w.reads[WindowPost].a, w.reads[WindowPost].b)
	if len(order) > 0 {
		e.add("Q01C-WINDOWS", StatusFail, strings.Join(order, "; "), nil)
		return false
	}
	lengths := map[string]float64{"baseline_s": w.BL.dur(), "pre_injection_s": w.PRE.dur(), "a_only_judged_s": w.AJ.dur(), "b_effect_s": w.XB.dur(),
		"overlap_s": w.OJ.dur(), "judged_recovery_s": w.RJ.dur(), "recovery_a_s": w.RA.dur(), "recovery_b_s": w.RB.dur()}
	var short []string
	for _, c := range []struct {
		name     string
		got, min float64
	}{{"baseline", w.BL.dur(), tm.MinBaselineSeconds}, {"pre-injection", w.PRE.dur(), tm.MinPreInjectionSeconds},
		{"A-only effect", w.AJ.dur(), tm.MinEffectSeconds}, {"B effect", w.XB.dur(), tm.MinEffectSeconds}, {"overlap", w.OJ.dur(), tm.MinEffectSeconds},
		{"recovery A", w.RA.dur(), tm.MinRecoverySeconds}, {"recovery B", w.RB.dur(), tm.MinRecoverySeconds},
		{"judged recovery (after both removals and B's anchored effect allowance, from the recovery observation offset)", w.RJ.dur(), tm.MinRecoverySeconds}} {
		if c.got < c.min {
			short = append(short, fmt.Sprintf("%s %.1f s < %.1f s", c.name, c.got, c.min))
		}
	}
	if w.RJ.b > w.obs.b {
		short = append(short, fmt.Sprintf("judged recovery ends %.1f after the observation %.1f", w.RJ.b, w.obs.b))
	}
	if len(short) > 0 {
		e.add("Q01C-WINDOWS", StatusMissing, "insufficient window: "+strings.Join(short, "; "), lengths)
		return false
	}
	e.add("Q01C-WINDOWS", StatusPass, "", lengths)
	e.wOK = true

	return true
}

// gateAGap is q01's Q01-GATE-A-GAP from the later (B's) Gate-A verdict.
func (e *evaluation) gateAGap() {
	end := e.in.GateAB.At
	if e.in.GateA.At.After(end) {
		end = e.in.GateA.At
	}
	if end.IsZero() {
		e.add("Q01C-GATE-A-GAP", StatusMissing, "no ledgered Gate-A end", nil)
		return
	}
	gap := e.w.BL.a - unix(end)
	if gap < e.tol.Timing.MinGateAGapSeconds {
		e.add("Q01C-GATE-A-GAP", StatusFail, fmt.Sprintf("the baseline started %.1f s after the last Gate-A stage ended (< %.1f s)", gap, e.tol.Timing.MinGateAGapSeconds), map[string]float64{"gap_s": gap})
		return
	}
	e.add("Q01C-GATE-A-GAP", StatusPass, "", map[string]float64{"gap_s": gap})
}

// exportMetrics are the export files q01c reads.
var exportMetrics = []string{"http_requests_total", "http_request_duration_seconds_bucket", "downstream_calls_total",
	"downstream_duration_seconds_bucket", "queue_depth", "queue_depth_known", "up"}

// telemetry is Q01C-TELEMETRY: the stage's own export covers every judged
// window for every required metric.
func (e *evaluation) telemetry() bool {
	x, err := loadExport(filepath.Join(e.in.StageDir, "prometheus-export"), exportMetrics...)
	if err != nil {
		e.add("Q01C-TELEMETRY", StatusMissing, err.Error(), nil)
		return false
	}
	if x.namespace != "arena-"+e.in.EpisodeID {
		e.add("Q01C-TELEMETRY", StatusFail, fmt.Sprintf("export namespace %s is not the episode's arena-%s", x.namespace, e.in.EpisodeID), nil)
		return false
	}
	w, tel := e.w, e.tol.Telemetry
	var gaps []string
	if w.BL.a < x.start || w.RJ.b > x.end {
		gaps = append(gaps, fmt.Sprintf("the export [%.1f, %.1f] does not span the baseline to the judged recovery end", x.start, x.end))
	}
	required := []string{"http_requests_total", "http_request_duration_seconds_bucket", "downstream_calls_total", "downstream_duration_seconds_bucket", "up"}
	if e.in.QueuesDeclared {
		required = append(required, "queue_depth", "queue_depth_known")
	}
	for _, metric := range required {
		ss := x.metrics[metric]
		if len(ss) == 0 {
			gaps = append(gaps, metric+": no series")
			continue
		}
		for _, c := range []struct {
			name string
			w    window
		}{{"baseline", w.BL}, {"pre-injection", w.PRE}, {"A-only", w.AJ}, {"B effect", w.XB}, {"overlap", w.OJ}, {"recovery gauge", w.RG}, {"judged recovery", w.RJ}} {
			if ok, why := coverage(ss, c.w, tel.MinSamples, tel.MaxGapSeconds); !ok {
				gaps = append(gaps, fmt.Sprintf("%s %s: %s", metric, c.name, why))
			}
		}
	}
	if e.in.QueuesDeclared {
		if v, ok := x.gaugeMin("queue_depth_known", nil, window{w.BL.a, w.RJ.b}); !ok || v < 1 {
			gaps = append(gaps, "queue depth unknown for part of the episode (queue_depth_known < 1)")
		}
	}
	if _, ok, why := sumIncrease(x.sel("http_requests_total", selector{}), window{w.BL.a, w.RJ.b}); !ok {
		gaps = append(gaps, "http_requests_total: "+why)
	}
	sort.Strings(gaps)
	if len(gaps) > 0 {
		e.add("Q01C-TELEMETRY", StatusMissing, strings.Join(gaps, "; "), nil)
		return false
	}
	e.x = x
	e.add("Q01C-TELEMETRY", StatusPass, "", nil)

	return true
}

// baseline is q01's Q01-BASELINE.
func (e *evaluation) baseline() {
	x, B, tol := e.x, e.w.BL, e.tol
	all := selector{}
	bErr, why1 := x.non2xxRatio(all, B)
	bRPS, why2 := x.rate("http_requests_total", all, B)
	bQ, _ := x.gaugeMax("queue_depth", nil, B)
	if !e.in.QueuesDeclared {
		bQ = 0
	}
	upB, _ := x.gaugeMin("up", nil, B)
	vals := map[string]float64{"non2xx_ratio": bErr, "queue_depth_max": bQ, "requests_per_s": bRPS, "up_min": upB}
	switch {
	case why1 != "" || why2 != "":
		e.add("Q01C-BASELINE", StatusMissing, strings.TrimSpace(why1+" "+why2), nil)
	case bErr > tol.Baseline.MaxNon2xxRatio || bQ > tol.Baseline.MaxQueueDepth || bRPS < tol.Baseline.MinRequestsPerSec || (tol.Baseline.RequireTargetsUp && upB < 1):
		e.add("Q01C-BASELINE", StatusFail, "the baseline is outside its tolerance", vals)
	default:
		e.add("Q01C-BASELINE", StatusPass, "", vals)
	}
}

// stationary is q01's stationarity rule (window w against the baseline B;
// gauges over gw), without v3's queue-drain exception (DC-1 has no queue
// member; a queue bound that fails is a FAIL).
func (e *evaluation) stationary(id string, B, w, gw window, s q01Stationarity) {
	x := e.x
	all := selector{}
	bErr, w1 := x.non2xxRatio(all, B)
	wErr, w2 := x.non2xxRatio(all, w)
	bP, w3 := x.quantile(0.95, "http_request_duration_seconds_bucket", all, B)
	wP, w4 := x.quantile(0.95, "http_request_duration_seconds_bucket", all, w)
	if why := strings.TrimSpace(strings.Join([]string{w1, w2, w3, w4}, " ")); why != "" {
		e.add(id, StatusMissing, why, nil)
		return
	}
	vals := map[string]float64{"non2xx_baseline": bErr, "non2xx": wErr, "p95_baseline_s": bP, "p95_s": wP}
	var out []string
	if math.Abs(wErr-bErr) > s.Non2xxAbsDelta {
		out = append(out, fmt.Sprintf("non-2xx %.4f vs baseline %.4f (|delta| > %.4f)", wErr, bErr, s.Non2xxAbsDelta))
	}
	if !(bP > 0) || math.Abs(wP-bP)/bP > s.P95RelDelta {
		out = append(out, fmt.Sprintf("p95 %.4f s vs baseline %.4f s (relative > %.2f)", wP, bP, s.P95RelDelta))
	}
	if e.in.QueuesDeclared {
		bQ, ok1 := x.gaugeMax("queue_depth", nil, B)
		wQ, ok2 := x.gaugeMax("queue_depth", nil, gw)
		if !ok1 || !ok2 {
			e.add(id, StatusMissing, "queue_depth: no sample", vals)
			return
		}
		vals["queue_depth_max_baseline"], vals["queue_depth_max"] = bQ, wQ
		if lim := math.Max(s.QueueDepthFactor*bQ, bQ+s.QueueDepthAdd); wQ > lim {
			out = append(out, fmt.Sprintf("queue depth max %.0f > %.1f", wQ, lim))
		}
	}
	if s.RequireTargetsUp {
		up, ok := x.gaugeMin("up", nil, gw)
		vals["up_min"] = up
		if !ok {
			e.add(id, StatusMissing, "up: no sample", vals)
			return
		}
		if up < 1 {
			out = append(out, "a scrape target was down")
		}
	}
	if len(out) > 0 {
		e.add(id, StatusFail, strings.Join(out, "; "), vals)
		return
	}
	e.add(id, StatusPass, "", vals)
}
