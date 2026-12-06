package quiescence

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Outcomes. Only PASS admits; INCONCLUSIVE (evidence missing) and REJECT
// (measured outside a tolerance, or contradictory evidence) never do.
const (
	OutcomePass         = "PASS"
	OutcomeInconclusive = "INCONCLUSIVE"
	OutcomeReject       = "REJECT"
)

// Check statuses.
const (
	StatusPass    = "PASS"
	StatusFail    = "FAIL"
	StatusMissing = "MISSING"
)

// Input names one gated episode's sealed evidence and its sealed identity.
type Input struct {
	// StageDir is the slot's sealed episode stage (episode directory); its
	// run/ is the arena-gate run directory, prometheus-export/ the pinned
	// export and gate-a/ the slot's sealed Gate-A sub-stage.
	StageDir   string
	EpisodeID  string
	Seed       int64
	ActuatorID string
	// TargetService / TargetSlot are the slot's sealed fault target.
	TargetService, TargetSlot string
	// QueuesDeclared: the slot's sealed world declares queues (its queue
	// series are then required).
	QueuesDeclared bool
	CampaignID     string
	ClusterUID     string
	// GateAEnd is when the controller ledgered the slot's Gate-A verdict
	// (after the Gate-A world's teardown): the authoritative Gate-A end.
	// Zero falls back to the stage's gate-a/RUNNER-END-TIME (diagnostic use).
	GateAEnd   time.Time
	Tolerances Tolerances
	// TolerancesSHA256 is the pinned record's hash (recorded).
	TolerancesSHA256 string
}

// Check is one judged property.
type Check struct {
	ID     string             `json:"id"`
	Status string             `json:"status"`
	Detail string             `json:"detail,omitempty"`
	Values map[string]float64 `json:"values,omitempty"`
}

// Verdict is the Q01 decision with every check.
type Verdict struct {
	Schema           string   `json:"schema"`
	Contract         string   `json:"contract"`
	Outcome          string   `json:"outcome"`
	EpisodeID        string   `json:"episode_id"`
	ActuatorID       string   `json:"actuator_id"`
	TolerancesSHA256 string   `json:"tolerances_sha256"`
	Checks           []Check  `json:"checks"`
	Reasons          []string `json:"reasons"`
}

// Established reports a Q01 PASS.
func (v Verdict) Established() bool { return v.Outcome == OutcomePass }

type manifest struct {
	EpisodeID       string `json:"episode_id"`
	EpisodeSeed     int64  `json:"episode_seed"`
	ScenarioShape   string `json:"scenario_shape"`
	EpisodeState    string `json:"episode_state"`
	CleanupState    string `json:"cleanup_state"`
	ArchiveComplete bool   `json:"archive_complete"`
	Phases          struct {
		EpisodeStart time.Time `json:"episode_start"`
		EpisodeEnd   time.Time `json:"episode_end"`
		Baseline     phase     `json:"baseline"`
		Observation  phase     `json:"observation"`
		Faults       []struct {
			FaultID   string    `json:"fault_id"`
			AppliedAt time.Time `json:"applied_at"`
			ClearedAt time.Time `json:"cleared_at"`
			Effect    phase     `json:"effect"`
			Recovery  phase     `json:"recovery"`
			// Read by v4 only (Q01-RECOVERY-ANCHOR).
			RecoveryAnchor       string `json:"recovery_anchor"`
			RecoveryTailNS       int64  `json:"recovery_tail_ns"`
			RecoveryConfirmation *struct {
				Confirmed     bool              `json:"confirmed"`
				TailAffected  *int64            `json:"tail_affected"`
				InflightBound *int64            `json:"inflight_bound"`
				PreRemoval    *confirmationRead `json:"pre_removal"`
				Attribution   *confirmationRead `json:"attribution"`
				TailDecision  *tailDecision     `json:"tail_decision"`
			} `json:"recovery_confirmation"`
		} `json:"faults"`
	} `json:"phases"`
	Decision struct {
		Disposition   string `json:"disposition"`
		RecoveryClass string `json:"recovery_class"`
	} `json:"decision"`
}

type phase struct {
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Criterion   string    `json:"criterion"`
	Consecutive int       `json:"consecutive"`
}

type journal struct {
	EpisodeID string    `json:"episode_id"`
	FaultID   string    `json:"fault_id"`
	State     string    `json:"state"`
	Actuation string    `json:"actuation"`
	Recovery  string    `json:"recovery"`
	AppliedAt time.Time `json:"applied_at"`
	RemovedAt time.Time `json:"removed_at"`
}

// exportMetrics are the export files Q01 reads.
var exportMetrics = []string{"http_requests_total", "http_request_duration_seconds_bucket", "datastore_ops_total",
	"datastore_duration_seconds_bucket", "queue_depth", "queue_depth_known", "up"}

func unix(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

type evaluation struct {
	in     Input
	tol    Tolerances
	checks []Check
	fail   bool
	miss   bool
	// pre is the pre-injection segment (a pod replacement must not
	// precede the application).
	pre window
	// v3 is the contract v3 state (bounded_exceptions.go); unused by v1 and v2.
	v3 v3State
	// v4 is the contract v4 state (generalized.go); unused by v1-v3.
	v4 v4State
}

func (e *evaluation) add(id, status, detail string, values map[string]float64) {
	e.checks = append(e.checks, Check{ID: id, Status: status, Detail: detail, Values: values})
	switch status {
	case StatusFail:
		e.fail = true
	case StatusMissing:
		e.miss = true
	}
}

// Evaluate judges in. It never panics on malformed evidence: every problem
// is a check.
func Evaluate(in Input) Verdict {
	e := &evaluation{in: in, tol: in.Tolerances}
	contract := ContractV1
	if c := in.Tolerances.Contract; c == ContractV2 || c == ContractV3 || c == ContractV4 {
		contract = c
	}
	v := Verdict{Schema: VerdictSchemaOf(contract), Contract: contract, EpisodeID: in.EpisodeID, ActuatorID: in.ActuatorID, TolerancesSHA256: in.TolerancesSHA256}
	e.run()
	e.finishV4()
	e.finishV3()
	e.guardPrecedenceV4()
	v.Checks = e.checks
	switch {
	case e.fail:
		v.Outcome = OutcomeReject
	case e.miss:
		v.Outcome = OutcomeInconclusive
	default:
		v.Outcome = OutcomePass
	}
	for _, c := range e.checks {
		if c.Status != StatusPass {
			v.Reasons = append(v.Reasons, fmt.Sprintf("%s %s: %s", c.ID, c.Status, c.Detail))
		}
	}
	if len(v.Reasons) == 0 {
		v.Reasons = []string{}
	}

	return v
}

func readJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	return json.NewDecoder(bytes.NewReader(raw)).Decode(out)
}

func (e *evaluation) run() {
	in, tol := e.in, e.tol
	// Q01-TOL: the record is valid and bound to this campaign.
	if err := tol.Validate(); err != nil {
		e.add("Q01-TOL", StatusMissing, err.Error(), nil)
		return
	}
	if tol.CampaignID != in.CampaignID || tol.ClusterUID != in.ClusterUID {
		e.add("Q01-TOL", StatusFail, fmt.Sprintf("record bound to campaign %q / cluster %q, the slot is %q / %q", tol.CampaignID, tol.ClusterUID, in.CampaignID, in.ClusterUID), nil)
		return
	}
	fam, ok := tol.Families[in.ActuatorID]
	if !ok {
		e.add("Q01-TOL", StatusMissing, fmt.Sprintf("no pre-registered effect threshold for %s", in.ActuatorID), nil)
		return
	}
	e.add("Q01-TOL", StatusPass, "", nil)

	run := filepath.Join(in.StageDir, "run")
	var m manifest
	if err := readJSON(filepath.Join(run, "dataset", in.EpisodeID+".json"), &m); err != nil {
		e.add("Q01-ID", StatusMissing, "dataset manifest: "+err.Error(), nil)
		return
	}
	// Q01-ID: the sealed identity of episode, seed, scenario and fault.
	var ids []string
	if m.EpisodeID != in.EpisodeID || m.EpisodeSeed != in.Seed {
		ids = append(ids, fmt.Sprintf("manifest episode %s seed %d, slot %s seed %d", m.EpisodeID, m.EpisodeSeed, in.EpisodeID, in.Seed))
	}
	// v1-v3: E2 (one fault). v4: the record's shape (Shape; one fault --
	// a compound episode is q01c's, never this evaluator's).
	if want := e.scenarioShape(); m.ScenarioShape != want {
		ids = append(ids, fmt.Sprintf("scenario shape %q is not %s", m.ScenarioShape, want))
	}
	if len(m.Phases.Faults) != 1 || m.Phases.Faults[0].FaultID != in.ActuatorID {
		ids = append(ids, fmt.Sprintf("manifest faults %d, want exactly %s", len(m.Phases.Faults), in.ActuatorID))
	}
	if len(ids) > 0 {
		e.add("Q01-ID", StatusFail, strings.Join(ids, "; "), nil)
		return
	}
	var j journal
	if err := readJSON(filepath.Join(run, "journal", in.EpisodeID, in.ActuatorID+".json"), &j); err != nil {
		e.add("Q01-ID", StatusMissing, "fault journal record: "+err.Error(), nil)
		return
	}
	if j.EpisodeID != in.EpisodeID || j.FaultID != in.ActuatorID {
		e.add("Q01-ID", StatusFail, fmt.Sprintf("journal %s/%s", j.EpisodeID, j.FaultID), nil)
		return
	}
	e.add("Q01-ID", StatusPass, "", nil)
	e.freezeV4(j.AppliedAt)
	e.capture(run)
	f := m.Phases.Faults[0]
	skew := tol.Timing.MaxClockSkewSeconds

	// Q01-APPLY / Q01-REMOVE / Q01-RECOVERY: the fault really applied, was
	// removed and recovery was established by the harness, in agreement.
	switch {
	case j.Actuation != "APPLIED" || j.AppliedAt.IsZero() || f.AppliedAt.IsZero():
		e.add("Q01-APPLY", StatusFail, fmt.Sprintf("journal actuation %q applied_at %v, manifest applied_at %v", j.Actuation, j.AppliedAt, f.AppliedAt), nil)
	case math.Abs(unix(j.AppliedAt)-unix(f.AppliedAt)) > skew:
		e.add("Q01-APPLY", StatusFail, fmt.Sprintf("journal and manifest disagree on applied_at by %.3f s", math.Abs(unix(j.AppliedAt)-unix(f.AppliedAt))), nil)
	case f.Effect.Criterion != "OBSERVED":
		e.add("Q01-APPLY", StatusFail, fmt.Sprintf("harness effect criterion %q", f.Effect.Criterion), nil)
	default:
		e.add("Q01-APPLY", StatusPass, "", nil)
	}
	switch {
	case j.RemovedAt.IsZero() || f.ClearedAt.IsZero() || !j.RemovedAt.After(j.AppliedAt):
		e.add("Q01-REMOVE", StatusFail, fmt.Sprintf("journal removed_at %v, manifest cleared_at %v", j.RemovedAt, f.ClearedAt), nil)
	case math.Abs(unix(j.RemovedAt)-unix(f.ClearedAt)) > skew:
		e.add("Q01-REMOVE", StatusFail, fmt.Sprintf("journal and manifest disagree on removal by %.3f s", math.Abs(unix(j.RemovedAt)-unix(f.ClearedAt))), nil)
	default:
		e.add("Q01-REMOVE", StatusPass, "", nil)
	}
	if j.Recovery != "RECOVERED" || j.State != "RECOVERY_VERIFIED" || f.Recovery.Criterion != "RECOVERED" || m.Decision.RecoveryClass != "RECOVERED" {
		disagree := fmt.Sprintf("journal recovery %q state %q, harness recovery %q, recovery class %q (all must be RECOVERED / RECOVERY_VERIFIED)",
			j.Recovery, j.State, f.Recovery.Criterion, m.Decision.RecoveryClass)
		// v3 (AnchoredRecovery): the one bounded exception, for a
		// pre-registered actuator only; every condition must hold, otherwise
		// the v2 failure stands (with the conditions that do not hold).
		if e.anchoredRecoveryApplies() {
			if why, vals := e.anchoredRecovery(run); len(why) > 0 {
				e.add("Q01-RECOVERY", StatusFail, disagree+"; the "+ContractV3+" anchored-recovery exception does not apply: "+strings.Join(why, "; "), vals)
			} else {
				e.add("Q01-RECOVERY", StatusPass, AnchoredRecoveryPassDetail, vals)
			}
		} else {
			e.add("Q01-RECOVERY", StatusFail, disagree, nil)
		}
	} else {
		e.add("Q01-RECOVERY", StatusPass, "", nil)
	}
	if m.Decision.Disposition != "TRAINABLE" || m.EpisodeState != "ARCHIVED" || m.CleanupState != "COMPLETE" || !m.ArchiveComplete {
		e.add("Q01-DISPOSITION", StatusFail, fmt.Sprintf("manifest disposition %q state %q cleanup %q archive complete %t (an interrupted, failed or uncleaned episode is never admitted)",
			m.Decision.Disposition, m.EpisodeState, m.CleanupState, m.ArchiveComplete), nil)
	} else {
		e.add("Q01-DISPOSITION", StatusPass, "", nil)
	}

	// Q01-WINDOWS: every window is ordered, long enough and observed.
	ph := m.Phases
	applied, cleared := unix(f.AppliedAt), unix(f.ClearedAt)
	B := window{unix(ph.Baseline.Start), unix(ph.Baseline.End)}
	obs := window{unix(ph.Observation.Start), unix(ph.Observation.End)}
	P := window{math.Max(obs.a, applied-tol.Timing.PreInjectionSeconds), applied}
	anchor := func(a string) float64 {
		if a == AnchorCleared {
			return cleared
		}
		return applied
	}
	X := window{anchor(fam.EffectWindow.From) + fam.EffectWindow.StartOffsetSeconds, anchor(fam.EffectWindow.To) + fam.EffectWindow.EndOffsetSeconds}
	R := window{unix(f.Recovery.Start), unix(f.Recovery.End)}
	// RJ is the judged recovery window: the harness recovery window (v1),
	// or its part from the pre-registered offset after the removal on (v2).
	v2 := judgesRecoveryObservation(tol.Contract) // v2 and v3
	RJ := R
	if v2 {
		RJ = window{math.Max(R.a, cleared+tol.RecoveryObservation.StartOffsetSeconds), R.b}
	}
	var order []string
	need := func(ok bool, f string, a ...any) {
		if !ok {
			order = append(order, fmt.Sprintf(f, a...))
		}
	}
	need(B.a < B.b && B.b <= obs.a, "baseline [%.1f, %.1f] must end before the observation %.1f", B.a, B.b, obs.a)
	need(obs.a <= applied && applied < cleared, "application %.1f / removal %.1f must lie in the observation from %.1f", applied, cleared, obs.a)
	need(R.a >= cleared && R.b > R.a && R.b <= obs.b, "recovery [%.1f, %.1f] must follow the removal %.1f and end in the observation (end %.1f)", R.a, R.b, cleared, obs.b)
	need(X.a >= applied && X.a < cleared && X.b > X.a && X.b <= R.b,
		"effect window [%.1f, %.1f] must start at or after the application, before the removal %.1f (overlap the fault), and end by the recovery end", X.a, X.b, cleared)
	need(!ph.EpisodeEnd.IsZero() && obs.b <= unix(ph.EpisodeEnd), "the observation must end by the episode end")
	if len(order) > 0 {
		e.add("Q01-WINDOWS", StatusFail, strings.Join(order, "; "), nil)
		return
	}
	lengths := map[string]float64{"baseline_s": B.dur(), "pre_injection_s": P.dur(), "effect_s": X.dur(), "recovery_s": R.dur()}
	type minWindow struct {
		name     string
		got, min float64
	}
	mins := []minWindow{{"baseline", B.dur(), tol.Timing.MinBaselineSeconds}, {"pre-injection", P.dur(), tol.Timing.MinPreInjectionSeconds},
		{"effect", X.dur(), tol.Timing.MinEffectSeconds}, {"recovery", R.dur(), tol.Timing.MinRecoverySeconds}}
	if v2 {
		// The judged part must itself be as long as the minimum recovery.
		lengths["judged_recovery_s"] = RJ.dur()
		mins = append(mins, minWindow{"judged recovery (from the recovery observation offset)", RJ.dur(), tol.Timing.MinRecoverySeconds})
	}
	var short []string
	for _, c := range mins {
		if c.got < c.min {
			short = append(short, fmt.Sprintf("%s %.1f s < %.1f s", c.name, c.got, c.min))
		}
	}
	if len(short) > 0 {
		e.add("Q01-WINDOWS", StatusMissing, "insufficient window: "+strings.Join(short, "; "), lengths)
		return
	}
	e.add("Q01-WINDOWS", StatusPass, "", lengths)
	conf := tailConfirmation{}
	if rc := f.RecoveryConfirmation; rc != nil {
		conf = tailConfirmation{present: true, confirmed: rc.Confirmed, affected: rc.TailAffected, bound: rc.InflightBound}
		if p := rc.PreRemoval; p != nil {
			conf.hasPre, conf.preStart, conf.preEnd, conf.preWindow = true, unix(p.WindowStart), unix(p.WindowEnd), p.WindowEnd.Sub(p.WindowStart)
			conf.pre = newTailRead(p.Observations, p.Reason)
		}
		if a := rc.Attribution; a != nil {
			conf.hasAttr, conf.attrStart, conf.attrEnd, conf.attr = true, unix(a.WindowStart), unix(a.WindowEnd), newTailRead(a.Observations, a.Reason)
		}
		if d := rc.TailDecision; d != nil {
			conf.hasTD, conf.td = true, *d
		}
	}
	e.recoveryAnchorV4(f.RecoveryAnchor, f.RecoveryTailNS, conf, applied, cleared, R)
	e.pre = P

	// Q01-GATE-A-GAP: the Gate-A world was gone long enough before the
	// episode baseline (spec Q_min).
	end, endErr := in.GateAEnd, error(nil)
	if end.IsZero() {
		var raw []byte
		if raw, endErr = os.ReadFile(filepath.Join(in.StageDir, "gate-a", "RUNNER-END-TIME")); endErr == nil {
			end, endErr = time.Parse(time.RFC3339, strings.TrimSpace(string(raw)))
		}
	}
	if endErr != nil || end.IsZero() {
		e.add("Q01-GATE-A-GAP", StatusMissing, fmt.Sprintf("Gate-A end time: %v", endErr), nil)
	} else if gap := B.a - unix(end); gap < tol.Timing.MinGateAGapSeconds {
		e.add("Q01-GATE-A-GAP", StatusFail, fmt.Sprintf("the baseline started %.1f s after the Gate-A stage ended (< %.1f s)", gap, tol.Timing.MinGateAGapSeconds), map[string]float64{"gap_s": gap})
	} else {
		e.add("Q01-GATE-A-GAP", StatusPass, "", map[string]float64{"gap_s": gap})
	}

	// Q01-TELEMETRY: the stage's own export covers every judged window.
	x, err := loadExport(filepath.Join(in.StageDir, "prometheus-export"), e.exportMetrics()...)
	if err != nil {
		e.add("Q01-TELEMETRY", StatusMissing, err.Error(), nil)
		return
	}
	if x.namespace != "arena-"+in.EpisodeID {
		e.add("Q01-TELEMETRY", StatusFail, fmt.Sprintf("export namespace %s is not the episode's arena-%s", x.namespace, in.EpisodeID), nil)
		return
	}
	var gaps []string
	if B.a < x.start || R.b > x.end {
		gaps = append(gaps, fmt.Sprintf("the export [%.1f, %.1f] does not span the baseline to the recovery end", x.start, x.end))
	}
	required := []string{"http_requests_total", "http_request_duration_seconds_bucket", "up"}
	if in.QueuesDeclared {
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
		}{{"baseline", B}, {"pre-injection", P}, {"effect", X}, {"recovery", R}, {"judged recovery", RJ}} {
			if c.name == "judged recovery" && !v2 {
				continue
			}
			if ok, why := coverage(ss, c.w, tol.Telemetry.MinSamples, tol.Telemetry.MaxGapSeconds); !ok {
				gaps = append(gaps, fmt.Sprintf("%s %s: %s", metric, c.name, why))
			}
		}
	}
	if in.QueuesDeclared {
		if v, ok := x.gaugeMin("queue_depth_known", nil, window{B.a, R.b}); !ok || v < 1 {
			gaps = append(gaps, "queue depth unknown for part of the episode (queue_depth_known < 1)")
		}
	}
	all := selector{}
	if _, ok, why := sumIncrease(x.sel("http_requests_total", all), window{B.a, R.b}); !ok {
		gaps = append(gaps, "http_requests_total: "+why)
	}
	sort.Strings(gaps)
	if len(gaps) > 0 {
		e.add("Q01-TELEMETRY", StatusMissing, strings.Join(gaps, "; "), nil)
		return
	}
	e.add("Q01-TELEMETRY", StatusPass, "", nil)

	// Q01-BASELINE: the harness baseline itself is quiet and healthy.
	bErr, why1 := x.non2xxRatio(all, B)
	bRPS, why2 := x.rate("http_requests_total", all, B)
	bQ, _ := x.gaugeMax("queue_depth", nil, B)
	if !in.QueuesDeclared {
		bQ = 0
	}
	upB, _ := x.gaugeMin("up", nil, B)
	switch {
	case why1 != "" || why2 != "":
		e.add("Q01-BASELINE", StatusMissing, strings.TrimSpace(why1+" "+why2), nil)
	case bErr > tol.Baseline.MaxNon2xxRatio || bQ > tol.Baseline.MaxQueueDepth || bRPS < tol.Baseline.MinRequestsPerSec || (tol.Baseline.RequireTargetsUp && upB < 1):
		e.add("Q01-BASELINE", StatusFail, "the baseline is outside its tolerance", map[string]float64{"non2xx_ratio": bErr, "queue_depth_max": bQ, "requests_per_s": bRPS, "up_min": upB})
	default:
		e.add("Q01-BASELINE", StatusPass, "", map[string]float64{"non2xx_ratio": bErr, "queue_depth_max": bQ, "requests_per_s": bRPS, "up_min": upB})
	}

	// Q01-PRE-INJECTION and Q01-POST-RECOVERY: stationarity against the
	// baseline.
	e.stationary("Q01-PRE-INJECTION", x, B, P, P, tol.PreInjection)
	// v2: the recovery checks judge RJ only once Q01-RECOVERY-WINDOW shows
	// that RJ counts no request in flight at the removal.
	// Gauges (queue depth, up) are instantaneous, not counted completions:
	// a backlog or a down target right after the removal is the world's
	// state, never boundary contamination, so they stay judged over the
	// whole harness recovery window R (v1's) under v2 as well.
	// v3 (QueueDrain): only where that whole-R queue gauge bound FAILs, it
	// is judged over QJ after the pre-registered drain allowance, and only
	// on a proven monotone drain (Q01-QUEUE-DRAIN); up stays on R.
	judged := true
	removal := math.Max(cleared, unix(j.RemovedAt))
	e.v3.B, e.v3.R, e.v3.removal = B, R, removal
	if v2 {
		judged = e.recoveryWindow(x, fam, applied, removal, RJ)
	}
	if judged {
		e.stationary("Q01-POST-RECOVERY", x, B, RJ, R, tol.PostRecovery)
	} else {
		e.add("Q01-POST-RECOVERY", StatusMissing, "not judged: Q01-RECOVERY-WINDOW did not show a post-fault window", nil)
	}

	// Q01-EFFECT: the family's pre-registered effect, measured in the
	// effect window against the baseline (Affected > 0 alone never
	// qualifies); Q01-FAMILY-RECOVERY: its recovery criteria.
	e.criteria("Q01-EFFECT", x, B, X, R, X, fam.Effect)
	if len(fam.Recovery) > 0 {
		if judged {
			e.criteria("Q01-FAMILY-RECOVERY", x, B, RJ, RJ, R, fam.Recovery)
		} else {
			e.add("Q01-FAMILY-RECOVERY", StatusMissing, "not judged: Q01-RECOVERY-WINDOW did not show a post-fault window", nil)
		}
	}
	// v4 (I4 1.7): the record's guard checks, after the family criteria.
	e.stationarityV4(x, B, P)
	e.guardsV4(x, B, P)
}

// recoveryWindow is Q01-RECOVERY-WINDOW (contract v2): the judged recovery
// window RJ counts no request that was in flight at the removal.
//
// A counter's increase over RJ counts what completed after the scrape
// behind each contributing series' last sample at or before RJ's start.
// That scrape's real instant is read from the export's scrape timestamps
// (SCRAPE-TIMESTAMPS.json: timestamp(up) per target at the same steps;
// every series of a target comes from the same scrape), never assumed from
// the step: Prometheus' lookback can hold an older scrape. A series first
// sampled inside RJ counts from its creation, after its target's last
// scrape at or before RJ's start (when it did not exist yet); a target
// first scraped inside RJ counts from its process start, which the export
// cannot bound: MISSING. A series without samples inside RJ adds nothing.
//
// A request in flight at the removal started under the fault and completes
// at the latest removal + D, where D is the upper bound of the highest
// finite bucket of the duration histogram that received an observation from
// the application to the recovery end: such a request, if it completed
// inside RJ, is one of those observations. RJ is post-fault when every
// earliest counted completion, less the clock skew, is at or after
// removal + D, for the namespace's HTTP series (every recovery check) and,
// when a recovery criterion judges the target datastore slot, that slot's
// series. D unbounded (an observation beyond the last finite bucket), a
// reset, a missing scrape instant or an edge too early: MISSING, so the
// recovery checks are not judged and the episode is INCONCLUSIVE, never
// PASS.
func (e *evaluation) recoveryWindow(x *export, fam FamilyThresholds, applied, removal float64, RJ window) bool {
	skew := e.tol.Timing.MaxClockSkewSeconds
	type group struct {
		name     string
		duration string
		sel      selector
		counters []string
	}
	groups := []group{{"http", "http_request_duration_seconds_bucket", selector{}, []string{"http_requests_total", "http_request_duration_seconds_bucket"}}}
	for _, c := range fam.Recovery {
		if (c.Metric == MetricSlotDatastoreP95S || c.Metric == MetricSlotOpRateRatio) && e.in.TargetSlot != "" {
			slot := selector{"service": e.in.TargetService, "datastore_slot": e.in.TargetSlot}
			groups = append(groups, group{"datastore", "datastore_duration_seconds_bucket", slot, []string{"datastore_ops_total", "datastore_duration_seconds_bucket"}})
			break
		}
	}
	vals := map[string]float64{"offset_s": RJ.a - removal, "clock_skew_s": skew}
	scrapes, err := loadScrapes(e.in.StageDir)
	if err != nil {
		e.add("Q01-RECOVERY-WINDOW", StatusMissing, "scrape timestamps: "+err.Error(), vals)
		return false
	}
	var why []string
	for _, g := range groups {
		d, reason := drainBound(x.sel(g.duration, g.sel), window{applied, RJ.b})
		if reason != "" {
			why = append(why, fmt.Sprintf("%s: %s", g.name, reason))
			continue
		}
		earliest, contributing, maxAge := math.Inf(1), 0, 0.0
		var gaps []string
		for _, m := range g.counters {
			for _, s := range x.sel(m, g.sel) {
				last, in := math.Inf(-1), false
				for _, t := range s.t {
					if t <= RJ.a {
						last = t
					} else if t <= RJ.b {
						in = true
					}
				}
				if !in {
					continue // no sample inside RJ: the series adds nothing to it
				}
				contributing++
				sc, ok := scrapes[targetKey(s.labels)]
				if !ok {
					gaps = append(gaps, fmt.Sprintf("no scrape timestamps for the target of %s %v", m, s.labels))
					continue
				}
				at := last
				if math.IsInf(last, -1) {
					// Born inside RJ: from its target's last scrape at or
					// before RJ's start.
					at = sc.lastAtOrBefore(RJ.a)
					if math.IsInf(at, -1) {
						gaps = append(gaps, fmt.Sprintf("the target of %s %v was first scraped inside the judged window (its counters count from its process start)", m, s.labels))
						continue
					}
				}
				when, ok := sc.at(at)
				if !ok || when > at {
					gaps = append(gaps, fmt.Sprintf("no valid scrape instant for %s %v at %.1f", m, s.labels, at))
					continue
				}
				earliest, maxAge = math.Min(earliest, when), math.Max(maxAge, at-when)
			}
		}
		vals[g.name+"_drain_bound_s"] = d
		vals[g.name+"_max_edge_scrape_age_s"] = maxAge
		if !math.IsInf(earliest, 1) {
			vals[g.name+"_earliest_counted_after_removal_s"] = earliest - skew - removal
			vals[g.name+"_margin_s"] = earliest - skew - (removal + d)
		}
		sort.Strings(gaps)
		switch {
		case len(gaps) > 0:
			if len(gaps) > 3 {
				gaps = append(gaps[:3], fmt.Sprintf("and %d more", len(gaps)-3))
			}
			why = append(why, fmt.Sprintf("%s: %s", g.name, strings.Join(gaps, "; ")))
		case contributing == 0:
			why = append(why, fmt.Sprintf("%s: no series contributes to the judged recovery window", g.name))
		case earliest-skew < removal+d:
			why = append(why, fmt.Sprintf("%s: the window counts completions from %.1f s after the removal, but a request in flight at the removal may take up to %.1f s (the offset is insufficient for this episode)",
				g.name, earliest-skew-removal, d))
		}
	}
	if len(why) > 0 {
		e.add("Q01-RECOVERY-WINDOW", StatusMissing, strings.Join(why, "; "), vals)
		return false
	}
	e.add("Q01-RECOVERY-WINDOW", StatusPass, "", vals)

	return true
}

// capture is Q01-CAPTURE: the final telemetry capture is complete, the
// streaming log capture proved every in-window container (complete, none
// uncovered or tainted, no read or watch decode error), and the legacy final
// log snapshot is complete -- or, the one reviewed exception (DQ v4), it is
// logs_incomplete for pod_identity_discontinuity while the streaming
// capture shows the pod turnover it could not span. Traces are judged by DQ
// v4 (TRACE_CAPTURE_COMPLETE), an admission precondition before Q01 runs.
func (e *evaluation) capture(run string) {
	one := func(pattern string) (map[string]any, string) {
		m, _ := filepath.Glob(filepath.Join(run, pattern))
		if len(m) != 1 {
			return nil, fmt.Sprintf("%d files match %s", len(m), pattern)
		}
		var doc map[string]any
		if err := readJSON(m[0], &doc); err != nil {
			return nil, err.Error()
		}
		return doc, ""
	}
	var probs []string
	tel, why := one("telemetry/episodes/*-phase-final-telemetry.json")
	if why != "" {
		e.add("Q01-CAPTURE", StatusMissing, "final telemetry capture: "+why, nil)
		return
	}
	if id, _ := tel["identity"].(map[string]any); tel["capture_status"] != "telemetry_complete" || id == nil || id["episode_id"] != e.in.EpisodeID {
		probs = append(probs, fmt.Sprintf("final telemetry capture %v for %v", tel["capture_status"], id["episode_id"]))
	}
	diag, why := one("logs/episodes/*-phase-final-log-capture-diagnostics.json")
	if why != "" {
		e.add("Q01-CAPTURE", StatusMissing, "streaming log capture diagnostics: "+why, nil)
		return
	}
	totals, _ := diag["totals"].(map[string]any)
	watch, _ := diag["watch"].(map[string]any)
	num := func(m map[string]any, k string) float64 { v, _ := m[k].(float64); return v }
	if diag["complete"] != true || totals == nil || num(totals, "containers_uncovered") != 0 || num(totals, "containers_tainted") != 0 ||
		num(totals, "read_errors") != 0 || num(watch, "decode_errors") != 0 {
		probs = append(probs, fmt.Sprintf("streaming log capture complete=%v uncovered=%v tainted=%v read_errors=%v",
			diag["complete"], num(totals, "containers_uncovered"), num(totals, "containers_tainted"), num(totals, "read_errors")))
	}
	logs, why := one("logs/episodes/*-phase-final-logs.json")
	if why != "" {
		e.add("Q01-CAPTURE", StatusMissing, "final log capture: "+why, nil)
		return
	}
	churn := num(totals, "pods_deleted") > 0
	if pods, ok := diag["pods"].([]any); ok {
		for _, p := range pods {
			if pm, ok := p.(map[string]any); ok && num(pm, "restarts") > 0 {
				churn = true
			}
		}
	}
	switch {
	case logs["capture_status"] == "logs_complete":
	case logs["capture_status"] == "logs_incomplete" && logs["reason"] == "pod_identity_discontinuity" && churn:
	default:
		probs = append(probs, fmt.Sprintf("final log capture %v (%v) without the pod turnover that explains it", logs["capture_status"], logs["reason"]))
	}
	if len(probs) > 0 {
		e.add("Q01-CAPTURE", StatusMissing, "incomplete capture: "+strings.Join(probs, "; "), nil)
		return
	}
	e.add("Q01-CAPTURE", StatusPass, "", nil)
}

// stationary compares window w with the baseline B; the gauges (queue
// depth, up) are judged over gw (w itself in v1 and before the fault).
func (e *evaluation) stationary(id string, x *export, B, w, gw window, s Stationarity) {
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
	passDetail := "" // v3: QueueDrainPassDetail when the queue clause held only over QJ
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
			// v2's detail; v3 (QueueDrain) re-judges only this FAIL, and
			// only for Q01-POST-RECOVERY.
			if id == "Q01-POST-RECOVERY" && e.queueDrainDrained(x, vals, lim) {
				passDetail = QueueDrainPassDetail
			} else {
				out = append(out, fmt.Sprintf("queue depth max %.0f > %.1f", wQ, lim))
			}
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
	e.add(id, StatusPass, passDetail, vals)
}

// criteria judges a family's criteria for window w (after is the window a
// pod replacement is judged in, gw the window of a gauge criterion).
func (e *evaluation) criteria(id string, x *export, B, w, after, gw window, cs []Criterion) {
	if e.tol.Contract == ContractV4 {
		e.criteriaV4(id, x, B, w, after, gw, cs)

		return
	}
	vals := map[string]float64{}
	var fails, missing []string
	for _, c := range cs {
		v, why := e.metric(x, c.Metric, B, w, after, gw)
		if why != "" {
			missing = append(missing, c.Metric+": "+why)
			continue
		}
		vals[c.Metric] = v
		ok := (c.Op == OpAtLeast && v >= c.Value) || (c.Op == OpAtMost && v <= c.Value)
		// v3 (QueueDrain): a family recovery ceiling on the queue growth
		// that fails over R is re-judged over QJ, on a proven drain only.
		reason := ""
		if !ok && id == "Q01-FAMILY-RECOVERY" && c.Metric == MetricSlotQueueDepthGrowth && c.Op == OpAtMost {
			ok, reason = e.queueGrowthDrained(x, c, B, w, after, vals)
		}
		if !ok {
			f := fmt.Sprintf("%s = %.4f, criterion %s %g", c.Metric, v, c.Op, c.Value)
			if reason != "" {
				f += " (" + reason + ")"
			}
			fails = append(fails, f)
		}
	}
	switch {
	case len(fails) > 0:
		e.add(id, StatusFail, strings.Join(append(fails, missing...), "; "), vals)
	case len(missing) > 0:
		e.add(id, StatusMissing, strings.Join(missing, "; "), vals)
	default:
		e.add(id, StatusPass, "", vals)
	}
}

// metric is one catalogue metric of window w against the baseline B.
func (e *evaluation) metric(x *export, name string, B, w, after, gw window) (float64, string) {
	t := selector{"service": e.in.TargetService}
	slot := selector{"service": e.in.TargetService, "datastore_slot": e.in.TargetSlot}
	queue := selector{"service": e.in.TargetService, "queue_slot": e.in.TargetSlot}
	tel := e.tol.Telemetry
	// covered requires the metric's own selected series to cover both
	// windows: a target series that is absent or stops is MISSING, never a
	// zero (C10 review MAJOR-1).
	covered := func(metric string, sel selector, ss []series, judged window) string {
		if ss == nil {
			ss = x.sel(metric, sel)
		}
		for _, c := range []struct {
			name string
			win  window
		}{{"baseline", B}, {"judged", judged}} {
			if ok, why := coverage(ss, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
				return fmt.Sprintf("%s %v %s window: %s", metric, map[string]string(sel), c.name, why)
			}
		}
		return ""
	}
	delta := func(f func(window) (float64, string)) (float64, string) {
		b, why := f(B)
		if why != "" {
			return 0, "baseline: " + why
		}
		v, why := f(w)
		if why != "" {
			return 0, why
		}
		return v - b, ""
	}
	need := map[string]struct {
		metric string
		sel    selector
	}{
		MetricTargetP95DeltaS: {"http_request_duration_seconds_bucket", t}, MetricTargetNon2xxDelta: {"http_requests_total", t},
		MetricNSNon2xxDelta: {"http_requests_total", selector{}}, MetricSlotDatastoreP95S: {"datastore_duration_seconds_bucket", slot},
		MetricSlotOpRateRatio: {"datastore_ops_total", slot}, MetricSlotQueueDepthGrowth: {"queue_depth", queue},
	}
	if n, ok := need[name]; ok && (e.in.TargetSlot != "" || (n.metric != "datastore_ops_total" && n.metric != "datastore_duration_seconds_bucket" && n.metric != "queue_depth")) {
		judged := w
		if n.metric == "queue_depth" {
			judged = gw
		}
		if why := covered(n.metric, n.sel, nil, judged); why != "" {
			return 0, why
		}
	}
	switch name {
	case MetricTargetP95DeltaS:
		return delta(func(win window) (float64, string) {
			return x.quantile(0.95, "http_request_duration_seconds_bucket", t, win)
		})
	case MetricTargetNon2xxDelta:
		return delta(func(win window) (float64, string) { return x.non2xxRatio(t, win) })
	case MetricNSNon2xxDelta:
		return delta(func(win window) (float64, string) { return x.non2xxRatio(selector{}, win) })
	case MetricSlotDatastoreP95S:
		if e.in.TargetSlot == "" {
			return 0, "the target has no datastore slot"
		}
		return delta(func(win window) (float64, string) {
			return x.quantile(0.95, "datastore_duration_seconds_bucket", slot, win)
		})
	case MetricSlotOpRateRatio:
		if e.in.TargetSlot == "" {
			return 0, "the target has no datastore slot"
		}
		b, why := x.rate("datastore_ops_total", slot, B)
		if why != "" {
			return 0, "baseline: " + why
		}
		if !(b > 0) {
			return 0, "baseline: no datastore operation"
		}
		v, why := x.rate("datastore_ops_total", slot, w)
		if why != "" {
			return 0, why
		}
		return v / b, ""
	case MetricSlotQueueDepthGrowth:
		if e.in.TargetSlot == "" {
			return 0, "the target has no queue slot"
		}
		b, ok1 := x.gaugeMax("queue_depth", queue, B)
		v, ok2 := x.gaugeMax("queue_depth", queue, gw)
		if !ok1 || !ok2 {
			return 0, "queue_depth: no sample of the target queue slot"
		}
		return v - b, ""
	case MetricTargetPodReplaced:
		pods := x.podsOf(e.in.TargetService)
		for _, c := range []struct {
			name string
			win  window
		}{{"baseline", B}, {"after", after}} {
			if ok, why := coverage(pods, c.win, tel.MinSamples, tel.MaxGapSeconds); !ok {
				return 0, fmt.Sprintf("up of the target's pods, %s window: %s", c.name, why)
			}
		}
		before, later := x.podsReporting(e.in.TargetService, B), x.podsReporting(e.in.TargetService, after)
		if len(before) == 0 || len(later) == 0 {
			return 0, "up: no pod of the target reports in the baseline or after the effect"
		}
		// A replacement before the application (eviction, start-up crash)
		// is not the fault's effect.
		if pre := x.podsReporting(e.in.TargetService, window{e.pre.a, e.pre.b}); !sameSet(pre, before) {
			return 0, "the target's pods changed between the baseline and the application"
		}
		for p := range before {
			if later[p] {
				return 0, ""
			}
		}
		return 1, ""
	}

	return 0, "unknown metric"
}

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}

	return true
}
