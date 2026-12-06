package compound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// Generic compound (arena.d9.q01c.v2) tests. The I7 specs and the per-member attribution planning come from
// compound_spec (ops/factory/v2/tests/compound/generic/build_fixtures.py); this file builds, around them, a
// synthetic sealed N-member stage, a v4 record and a binding-sufficient frozen I4 contract. The actuator table
// below is test data (families.FAMILIES); generic.go names no family.

const (
	gT0       = 1_800_000_000.0
	gEpisode  = "ep-0123456789abcdef0456"
	gSeed     = 2_345_678
	gCampaign = "nf-compound-generic"
	gCluster  = "5e5e0004-0000-4000-8000-5e5e00000004"
	gOnset    = gT0 + 500 // the first member's application
	gFrozen   = "2026-10-23T00:00:00Z"
	gDeriv    = "1111111111111111111111111111111111111111111111111111111111111111"
	gPolicy   = "2222222222222222222222222222222222222222222222222222222222222222"
)

var gActuators = map[string]string{"F01": "F-POD-CRASH", "F02": "F-SERVICE-LATENCY", "F03": "F-ERROR-RATE", "F04": "F-PG-LOCK-CONTENTION",
	"F05": "F-REDIS-LATENCY", "F06": "F-BAD-DEPLOY", "F07": "F-KAFKA-CONSUMER-SLOWDOWN", "F08": "F-RABBIT-CONSUMER-SLOWDOWN", "F09": "F-MINIO-LATENCY"}

type gFixture struct {
	Case     string          `json:"case"`
	Spec     json.RawMessage `json:"spec"`
	Planning map[string]struct {
		Separation     string   `json:"separation"`
		RemovalGuardS  float64  `json:"removal_guard_s"`
		ContaminatedBy []string `json:"contaminated_by"`
	} `json:"planning"`
}

// gMember is one fixture member with its realised instants.
type gMember struct {
	step, family, actuator, service, slot, signal string
	applied, cleared                              float64
	// manifested: the member's effect is in the telemetry (default true)
	manifested bool
	// effect window anchors (record), set by alone()
	from    string
	fromOff float64
	to      string
	toOff   float64
}

type gCase struct {
	t       *testing.T
	fx      gFixture
	spec    i7Spec
	members []*gMember // spec schedule order
	shape   string
	// knobs
	method       string                 // family_wise method (default bonferroni)
	holmBinomial bool                   // add a binomial_upper effect check per error member in holm family "binom"
	extraChecks  []map[string]any       // extra contract checks (compound metrics)
	guard        bool                   // a gate_a_departure guard check in the record and contract
	guardRef     float64                // the guard's reference (0 = the fixture baseline's non-2xx ratio, no departure)
	nsOnly       map[string]bool        // the member's criteria are ns_non2xx_ratio_delta only (namespace-scoped)
	editContract func(c map[string]any) // after the checks are built, before stamping
	editRecord   func(t *quiescence.Tolerances)
	shiftApplied map[string]float64 // realised application shift per step (timing)
}

func loadCase(t *testing.T, name string) *gCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ops", "factory", "v2", "tests", "compound", "generic", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	c := &gCase{t: t, method: "bonferroni", shiftApplied: map[string]float64{}, nsOnly: map[string]bool{}}
	if err := json.Unmarshal(raw, &c.fx); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(c.fx.Spec, &c.spec); err != nil {
		t.Fatal(err)
	}
	if err := quiescence.VerifyStamp(c.fx.Spec, "content_sha256"); err != nil {
		t.Fatalf("fixture spec stamp: %v", err)
	}
	c.shape = map[string]string{RelationshipIndependent: "E3", RelationshipCausalChain: "E4"}[c.spec.Relationship]
	// schedule (relative starts as generic.go resolves them)
	byID := map[string]i7Member{}
	for _, m := range c.spec.Members {
		byID[m.StepID] = m
	}
	var start func(id string) float64
	start = func(id string) float64 {
		sc := byID[id].Schedule
		if sc.AtS != nil {
			return *sc.AtS
		}
		ref := start(sc.After.Step)
		if sc.After.Edge == "end" {
			ref += byID[sc.After.Step].Schedule.DurationS
		}
		return ref + sc.After.DelayS
	}
	for _, m := range c.spec.Members {
		gm := &gMember{step: m.StepID, family: m.Family, actuator: gActuators[m.Family], service: m.Target.Service, slot: slotOf(m.Target.Slot),
			manifested: true}
		gm.applied = gOnset + start(m.StepID)
		gm.cleared = gm.applied + m.Schedule.DurationS
		var sig struct {
			Signal string `json:"signal"`
		}
		for _, raw := range mustMembers(t, c.fx.Spec) {
			if json.Unmarshal(raw, &sig) == nil && strings.Contains(string(raw), `"step_id":"`+m.StepID+`"`) {
				gm.signal = sig.Signal
			}
		}
		c.members = append(c.members, gm)
	}
	sort.SliceStable(c.members, func(i, j int) bool { return c.members[i].applied < c.members[j].applied })
	c.alone()

	return c
}

func mustMembers(t *testing.T, spec json.RawMessage) []json.RawMessage {
	var s struct {
		Members []json.RawMessage `json:"members"`
	}
	if err := json.Unmarshal(spec, &s); err != nil {
		t.Fatal(err)
	}
	out := make([]json.RawMessage, len(s.Members))
	for i, m := range s.Members {
		var v any
		_ = json.Unmarshal(m, &v)
		out[i], _ = json.Marshal(v) // compact
	}

	return out
}

// alone sets each member's record effect window: [applied + 15, cleared] for TARGET_DISJOINT, its longest guarded
// ALONE interval inside [applied + 15, cleared] for TEMPORAL_ALONE (the window the plan powered).
func (c *gCase) alone() {
	for _, m := range c.members {
		m.from, m.fromOff, m.to, m.toOff = quiescence.AnchorApplied, 15, quiescence.AnchorCleared, 0
		p := c.fx.Planning[m.step]
		if p.Separation != SeparationTemporalAlone {
			continue
		}
		segs := [][2]float64{{m.applied + 15, m.cleared}}
		for _, o := range c.members {
			if o == m {
				continue
			}
			cut := [2]float64{o.applied, o.cleared + p.RemovalGuardS}
			var next [][2]float64
			for _, s := range segs {
				if cut[1] <= s[0] || cut[0] >= s[1] {
					next = append(next, s)
					continue
				}
				if s[0] < cut[0] {
					next = append(next, [2]float64{s[0], cut[0]})
				}
				if cut[1] < s[1] {
					next = append(next, [2]float64{cut[1], s[1]})
				}
			}
			segs = next
		}
		best := segs[0]
		for _, s := range segs {
			if s[1]-s[0] > best[1]-best[0] {
				best = s
			}
		}
		m.fromOff, m.to, m.toOff = best[0]-m.applied, quiescence.AnchorApplied, best[1]-m.applied
	}
}

func (c *gCase) byStep(s string) *gMember {
	for _, m := range c.members {
		if m.step == s {
			return m
		}
	}
	c.t.Fatalf("no member %s", s)

	return nil
}

// ---------------------------------------------------------------- record and contract

type gCrit struct {
	step, role string
	crit       quiescence.Criterion
}

func (c *gCase) criteria() []gCrit {
	var out []gCrit
	add := func(m *gMember, role, metric, op string, v float64, n int64, unit, test string) {
		dir := "increase"
		if op == quiescence.OpAtMost {
			dir = "decrease"
		}
		id := fmt.Sprintf("%s-%s-%s", m.step, role, metric)
		k := &quiescence.CheckSpec{ID: id, H0: "no " + id, H1: id + " beyond the criterion", Direction: dir, Test: test,
			Alpha: quiescence.AlphaAllocation{HolmFamily: "episode", FamilyAlpha: 0.05, RankRule: quiescence.RankRuleBonferroni}, NRequired: quiescence.NRequired{Value: n, Unit: unit}}
		if test == quiescence.TestBinomialUpper {
			k.Alpha.HolmFamily = "binom"
			k.Alpha.RankRule = quiescence.RankRuleHolm
		}
		out = append(out, gCrit{m.step, role, quiescence.Criterion{Metric: metric, Op: op, Value: v, Check: k}})
	}
	for _, m := range c.members {
		if c.nsOnly[m.step] {
			add(m, "effect", quiescence.MetricNSNon2xxDelta, quiescence.OpAtLeast, 0.01, 100, "requests", quiescence.TestThreshold)
			add(m, "recovery", quiescence.MetricNSNon2xxDelta, quiescence.OpAtMost, 0.01, 50, "requests", quiescence.TestThreshold)

			continue
		}
		switch m.signal {
		case "error_ratio":
			add(m, "effect", quiescence.MetricTargetNon2xxDelta, quiescence.OpAtLeast, 0.2, 100, "requests", quiescence.TestThreshold)
			if c.holmBinomial {
				add(m, "effect", quiescence.MetricTargetNon2xxExactBinomial, quiescence.OpAtLeast, 0.1, 100, "requests", quiescence.TestBinomialUpper)
			}
			add(m, "recovery", quiescence.MetricTargetNon2xxDelta, quiescence.OpAtMost, 0.05, 50, "requests", quiescence.TestThreshold)
		case "datastore_latency":
			add(m, "effect", quiescence.MetricSlotDatastoreP95S, quiescence.OpAtLeast, 0.2, 50, "observations", quiescence.TestThreshold)
			add(m, "recovery", quiescence.MetricSlotDatastoreP95S, quiescence.OpAtMost, 0.05, 50, "observations", quiescence.TestThreshold)
		case "queue_backlog":
			add(m, "effect", quiescence.MetricSlotQueueDepthGrowth, quiescence.OpAtLeast, 20, 2, "observations", quiescence.TestThreshold)
			add(m, "recovery", quiescence.MetricSlotQueueDepthGrowth, quiescence.OpAtMost, 5, 2, "observations", quiescence.TestThreshold)
		default:
			c.t.Fatalf("member %s: fixture signal %q", m.step, m.signal)
		}
	}
	// m per holm family, counting the extra (compound) checks of the family too
	size := map[string]int{}
	for _, x := range out {
		size[x.crit.Check.Alpha.HolmFamily]++
	}
	for _, ex := range c.extraChecks {
		size[ex["alpha_allocated"].(map[string]any)["holm_family"].(string)]++
	}
	if c.guard {
		size["guard"]++
	}
	for _, x := range out {
		a := &x.crit.Check.Alpha
		a.M = size[a.HolmFamily]
		a.DesignAlpha = a.FamilyAlpha / float64(a.M)
	}
	for _, ex := range c.extraChecks {
		a := ex["alpha_allocated"].(map[string]any)
		a["m"] = size[a["holm_family"].(string)]
		a["design_alpha"] = a["family_alpha"].(float64) / float64(size[a["holm_family"].(string)])
	}

	return out
}

// guardCheck is a gate_a_departure.v1 guard on the episode baseline B = [T0 + 100, T0 + 220] (8 x 15 s windows) of the
// namespace non-2xx ratio; the fixture baseline has none, so a reference of 0.5 is a measured departure.
func guardCheck(ref float64) quiescence.Criterion {
	tr := fmt.Sprintf("gate_a_departure.v1 statistic=ratio series=namespace window=baseline length_s=120 step_s=15 base_windows=8 q=0.95 reference=%v se=0.01 z_crit=3 alpha=0.05 V_window=1.0 V_reference=0.1 V_between=0.0 nu=20.0 blocks=10.0 tau_hi_windows=1.0", ref)
	return quiescence.Criterion{Metric: quiescence.MetricGateADeparture, Op: quiescence.OpAtMost, Value: 3, Check: &quiescence.CheckSpec{ID: "GATE-A-GUARD", H0: "the episode baseline is the Gate-A distribution",
		H1: "it departs", Direction: "increase", Test: quiescence.TestThreshold, Role: "baseline", ToleranceRef: tr,
		Alpha:     quiescence.AlphaAllocation{HolmFamily: "guard", FamilyAlpha: 0.05, M: 1, DesignAlpha: 0.05, RankRule: quiescence.RankRuleBonferroni},
		NRequired: quiescence.NRequired{Value: 8, Unit: "windows"}, Guard: true, OnFail: quiescence.OnFailInconclusive}}
}

func stampJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	delete(m, "content_sha256")
	raw, _ = json.Marshal(m)
	sha, err := quiescence.CanonicalSHA256(raw)
	if err != nil {
		t.Fatal(err)
	}
	m["content_sha256"] = sha
	raw, _ = json.Marshal(m)

	return raw
}

func (c *gCase) record(cs []gCrit) []byte {
	t := quiescence.Tolerances{Schema: quiescence.TolerancesSchemaV4, Contract: quiescence.ContractV4, Status: quiescence.StatusPreregistered, PreregisteredBy: "Test Operator",
		PreregisteredAt: "2026-10-23T00:00:00Z", CampaignID: gCampaign, ClusterUID: gCluster, BaselineReference: quiescence.BaselineReferenceEpisodeInternalV1,
		Telemetry: quiescence.TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
		Timing: quiescence.TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
			MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
		Baseline:            quiescence.BaselineTolerances{MaxNon2xxRatio: 0.05, MaxQueueDepth: 5, RequireTargetsUp: true, MinRequestsPerSec: 0.5},
		PreInjection:        quiescence.Stationarity{Non2xxAbsDelta: 0.005, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		PostRecovery:        quiescence.Stationarity{Non2xxAbsDelta: 0.01, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		RecoveryObservation: &quiescence.RecoveryObservation{StartOffsetSeconds: 20},
		Shape:               &quiescence.Shape{ScenarioShape: c.shape, FaultCount: len(c.members)},
		Derivation:          &quiescence.Derivation{DerivationSHA256: gDeriv, PolicySHA256: gPolicy, FrozenAt: gFrozen},
		Families:            map[string]quiescence.FamilyThresholds{}}
	for _, m := range c.members {
		f := quiescence.FamilyThresholds{EffectWindow: quiescence.Window{From: m.from, StartOffsetSeconds: m.fromOff, To: m.to, EndOffsetSeconds: m.toOff}}
		for _, x := range cs {
			if x.step != m.step {
				continue
			}
			if x.role == "effect" {
				f.Effect = append(f.Effect, x.crit)
			} else {
				f.Recovery = append(f.Recovery, x.crit)
			}
		}
		t.Families[m.actuator] = f
	}
	if c.guard {
		t.GuardChecks = []quiescence.Criterion{guardCheck(c.guardRef)}
	}
	if c.editRecord != nil {
		c.editRecord(&t)
	}

	return stampJSON(c.t, t)
}

func i4CheckOf(step, role string, cr quiescence.Criterion) map[string]any {
	k := cr.Check
	return map[string]any{"id": k.ID, "role": role, "member": step, "metric": cr.Metric, "h0": k.H0, "h1": k.H1, "direction": k.Direction,
		"criterion": map[string]any{"op": cr.Op, "value": cr.Value, "unit": "x"},
		"alpha_allocated": map[string]any{"holm_family": k.Alpha.HolmFamily, "family_alpha": k.Alpha.FamilyAlpha, "m": k.Alpha.M,
			"design_alpha": k.Alpha.DesignAlpha, "rank_rule": k.Alpha.RankRule},
		"n_required":       map[string]any{"value": k.NRequired.Value, "unit": k.NRequired.Unit, "formula": "test"},
		"n_effective_rule": map[string]any{"method": "iid", "formula": "test", "inflation": 1},
		"guard":            k.Guard, "on_fail": onFail(k.OnFail), "tolerance_ref": k.ToleranceRef}
}

// contract is a binding-sufficient frozen I4 contract (the keys generic.go binds; the full I4 shape is the Python
// interface's) with its scientific_sha256 and content stamp.
func (c *gCase) contract(cs []gCrit, tolRaw []byte) ([]byte, string) {
	var checks []any
	for _, x := range cs {
		checks = append(checks, i4CheckOf(x.step, x.role, x.crit))
	}
	for _, ex := range c.extraChecks {
		checks = append(checks, ex)
	}
	if c.guard {
		checks = append(checks, i4CheckOf(c.members[0].step, "baseline", guardCheck(c.guardRef)))
	}
	by := map[string]any{}
	var fams []string
	for _, m := range c.members {
		p := c.fx.Planning[m.step]
		var slot any
		if m.slot != "" {
			slot = m.slot
		}
		by[m.step] = map[string]any{"family": m.family, "actuator": m.actuator, "target": map[string]any{"service": m.service, "slot": slot},
			"planning": map[string]any{"separation": p.Separation, "removal_guard_s": p.RemovalGuardS, "contaminated_by": p.ContaminatedBy}}
		fams = append(fams, m.family)
	}
	ct := map[string]any{"schema": ExperimentContractSchema, "contract_id": "generic-" + c.fx.Case, "status": "FROZEN", "effective": false,
		"freeze_at": gFrozen, "lifecycle": map[string]any{"freeze": map[string]any{"at": gFrozen}, "admission": nil},
		"scope": map[string]any{"relationship": c.spec.Relationship, "families": fams},
		"acceptance": map[string]any{"tolerances": map[string]any{"sha256": shaHex(tolRaw), "schema": quiescence.TolerancesSchemaV4, "derivation_sha256": gDeriv,
			"policy_sha256": gPolicy, "path": "tolerances.json"}, "family_wise": map[string]any{"method": c.method, "alpha": 0.05}, "checks": checks},
		"members": map[string]any{"compound_spec": map[string]any{"schema": CompoundSpecSchema, "sha256": c.spec.ContentSHA256}, "by_step": by}}
	if c.editContract != nil {
		c.editContract(ct)
	}
	raw, _ := json.Marshal(ct)
	sci, err := i4ScientificSHA256(raw)
	if err != nil {
		c.t.Fatal(err)
	}
	ct["scientific_sha256"] = sci

	return stampJSON(c.t, ct), sci
}

// ---------------------------------------------------------------- stage

func (c *gCase) build(dir string) {
	t := c.t
	put := func(rel string, v any) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		if err := os.WriteFile(p, raw, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	var faults []any
	for _, m := range c.members {
		a := m.applied + c.shiftApplied[m.step]
		faults = append(faults, map[string]any{"fault_id": m.actuator, "applied_at": iso(a), "cleared_at": iso(m.cleared),
			"effect":   map[string]any{"start": iso(a), "end": iso(m.cleared), "criterion": "OBSERVED", "consecutive": 2},
			"recovery": map[string]any{"start": iso(m.cleared + 20), "end": iso(m.cleared + 80), "criterion": "RECOVERED", "consecutive": 3}})
		put("run/journal/"+gEpisode+"/"+m.actuator+".json", map[string]any{"episode_id": gEpisode, "fault_id": m.actuator, "state": "RECOVERY_VERIFIED",
			"actuation": "APPLIED", "recovery": "RECOVERED", "applied_at": iso(a + 0.004), "removed_at": iso(m.cleared)})
	}
	put("run/dataset/"+gEpisode+".json", map[string]any{"episode_id": gEpisode, "episode_seed": gSeed, "scenario_shape": c.shape, "episode_state": "ARCHIVED",
		"cleanup_state": "COMPLETE", "archive_complete": true,
		"phases": map[string]any{"episode_start": iso(gT0 + 100), "episode_end": iso(gT0 + 905),
			"baseline":    map[string]any{"start": iso(gT0 + 100), "end": iso(gT0 + 220), "criterion": "ADMITTED"},
			"observation": map[string]any{"start": iso(gT0 + 260), "end": iso(gT0 + 900)}, "faults": faults},
		"decision": map[string]any{"disposition": "TRAINABLE", "reasons": []any{}, "recovery_class": "RECOVERED"}})
	put("run/telemetry/episodes/episode-x-phase-final-telemetry.json", map[string]any{"capture_status": "telemetry_complete", "identity": map[string]any{"episode_id": gEpisode}})
	put("run/logs/episodes/episode-x-phase-final-log-capture-diagnostics.json", map[string]any{"complete": true,
		"totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 0, "pods_deleted": 0}, "watch": map[string]any{"decode_errors": 0}})
	put("run/logs/episodes/episode-x-phase-final-logs.json", map[string]any{"capture_status": "logs_complete"})
	c.export(filepath.Join(dir, "prometheus-export"))
}

type gSeries struct {
	labels map[string]string
	vals   [][2]any
}

// export: a 5 s grid over [T0, T0 + 960]; svc-000 and every member target serve 10 rps; a member's effect is on its own
// target in (applied + 15, cleared]: 3 rps non-2xx (error_ratio), every slot operation in the 0.5 s bucket
// (datastore_latency), queue depth 40 (queue_backlog).
func (c *gCase) export(dir string) {
	t := c.t
	_ = os.MkdirAll(dir, 0o700)
	ns := "arena-" + gEpisode
	series := map[string][]*gSeries{}
	get := func(metric string, l map[string]string) *gSeries {
		key := fmt.Sprint(l)
		for _, s := range series[metric] {
			if fmt.Sprint(s.labels) == key {
				return s
			}
		}
		s := &gSeries{labels: l}
		series[metric] = append(series[metric], s)
		return s
	}
	tl := func(pod string, l map[string]string) map[string]string {
		l["job"], l["instance"], l["pod"] = "arena-node", pod+":8080", pod
		return l
	}
	podOf := func(svc string) string { return svc + "-5f6d7c8b9-kxzqp" }
	svcs := []string{"svc-000"}
	for _, m := range c.members {
		svcs = append(svcs, m.service)
	}
	inEffect := func(m *gMember, ts float64) bool { return m.manifested && ts > m.applied+15 && ts <= m.cleared }
	cnt := map[string]float64{}
	scrapes := map[string][][2]any{}
	for ts := gT0; ts <= gT0+960; ts += 5 {
		for _, svc := range svcs {
			pod := podOf(svc)
			okRPS, errRPS := 10.0, 0.0
			for _, m := range c.members {
				if m.service == svc && m.signal == "error_ratio" && inEffect(m, ts) {
					okRPS, errRPS = 7, 3
				}
			}
			for status, rps := range map[string]float64{"200": okRPS, "500": errRPS} {
				cnt[pod+status] += rps * 5
				s := get("http_requests_total", tl(pod, map[string]string{"service": svc, "status": status, "namespace": ns}))
				s.vals = append(s.vals, [2]any{ts, fmt.Sprint(cnt[pod+status])})
			}
			total := cnt[pod+"200"] + cnt[pod+"500"]
			for le, frac := range map[string]float64{"0.1": 0.9, "0.5": 0.99, "1": 1, "2.5": 1, "5": 1, "10": 1, "+Inf": 1} {
				s := get("http_request_duration_seconds_bucket", tl(pod, map[string]string{"service": svc, "le": le}))
				s.vals = append(s.vals, [2]any{ts, fmt.Sprint(math.Floor(total * frac))})
			}
			u := get("up", map[string]string{"pod": pod})
			u.vals = append(u.vals, [2]any{ts, "1"})
			scrapes[pod] = append(scrapes[pod], [2]any{ts, fmt.Sprint(ts - 1)})
		}
		for _, m := range c.members {
			pod := podOf(m.service)
			switch m.signal {
			case "datastore_latency":
				k := pod + "ds"
				cnt[k] += 100
				if inEffect(m, ts) {
					cnt[k+"slow"] += 100
				}
				s := get("datastore_ops_total", tl(pod, map[string]string{"service": m.service, "datastore_slot": m.slot}))
				s.vals = append(s.vals, [2]any{ts, fmt.Sprint(cnt[k])})
				fast := cnt[k] - cnt[k+"slow"]
				for le, frac := range map[string]float64{"0.01": 0.95, "0.1": 1, "0.25": 1, "0.5": 1, "1": 1, "2.5": 1, "+Inf": 1} {
					v := math.Floor(fast * frac)
					if le != "0.01" && le != "0.1" && le != "0.25" {
						v += cnt[k+"slow"]
					}
					b := get("datastore_duration_seconds_bucket", tl(pod, map[string]string{"service": m.service, "datastore_slot": m.slot, "le": le}))
					b.vals = append(b.vals, [2]any{ts, fmt.Sprint(v)})
				}
			case "queue_backlog":
				d := 0.0
				if inEffect(m, ts) {
					d = 40
				}
				q := get("queue_depth", map[string]string{"service": m.service, "queue_slot": m.slot})
				q.vals = append(q.vals, [2]any{ts, fmt.Sprint(d)})
				qk := get("queue_depth_known", map[string]string{"service": m.service, "queue_slot": m.slot})
				qk.vals = append(qk.vals, [2]any{ts, "1"})
			}
		}
		q := get("queue_depth", map[string]string{"service": "svc-000", "queue_slot": "q9"})
		q.vals = append(q.vals, [2]any{ts, "0"})
		qk := get("queue_depth_known", map[string]string{"service": "svc-000", "queue_slot": "q9"})
		qk.vals = append(qk.vals, [2]any{ts, "1"})
	}
	write := func(name string, res []map[string]any) {
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	var sres []map[string]any
	for p, vals := range scrapes {
		sres = append(sres, map[string]any{"metric": tl(p, map[string]string{"namespace": ns}), "values": vals})
	}
	write(ScrapeTimestampsFile, sres)
	for metric, ss := range series {
		var res []map[string]any
		for _, s := range ss {
			res = append(res, map[string]any{"metric": s.labels, "values": s.vals})
		}
		write(metric+".json", res)
	}
	raw, _ := json.Marshal(map[string]any{"namespace": ns, "start": gT0, "end": gT0 + 960, "step_s": 5})
	_ = os.WriteFile(filepath.Join(dir, "SUMMARY.json"), raw, 0o400)
}

// run builds everything and evaluates.
// respec re-stamps the fixture spec with edit applied (a spec compound_spec would refuse; for q01c's own defences).
func (c *gCase) respec(edit func(m map[string]any)) {
	var m map[string]any
	if err := numberJSON(c.fx.Spec, &m); err != nil {
		c.t.Fatal(err)
	}
	edit(m)
	c.fx.Spec = stampJSON(c.t, m)
	if err := json.Unmarshal(c.fx.Spec, &c.spec); err != nil {
		c.t.Fatal(err)
	}
}

func (c *gCase) run() (CompoundVerdict, string) {
	c.t.Helper()
	dir := c.t.TempDir()
	stage := filepath.Join(dir, "stage")
	c.build(stage)
	before := treeSHA(c.t, stage)
	cs := c.criteria()
	rec := c.record(cs)
	con, sci := c.contract(cs, rec)
	scratch := filepath.Join(dir, "scratch")
	_ = os.MkdirAll(scratch, 0o700)
	v := EvaluateCompound(CompoundInputs{StageDir: stage, EpisodeID: gEpisode, Seed: gSeed, CampaignID: gCampaign, ClusterUID: gCluster,
		GateAEnd: fxTime(gT0 - 200), QueuesDeclared: true, Contract: con, ContractSHA256: sci, Spec: c.fx.Spec, Tolerances: rec, ScratchDir: scratch})
	if after := treeSHA(c.t, stage); after != before {
		c.t.Fatal("the sealed stage changed during the evaluation")
	}
	if left, _ := os.ReadDir(scratch); len(left) != 0 {
		c.t.Fatalf("member views left behind: %d", len(left))
	}

	return v, sci
}

func treeSHA(t *testing.T, root string) string {
	h := sha256.New()
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, _ := os.ReadFile(p)
		fmt.Fprintf(h, "%s %x\n", p, sha256.Sum256(raw))
		return nil
	})

	return hex.EncodeToString(h.Sum(nil))
}

func gCheck(v CompoundVerdict, step, id string) Check {
	cs := v.Checks
	if step != "" {
		cs = nil
		for _, m := range v.Members {
			if m.Step == step {
				cs = m.Checks
			}
		}
	}
	for _, c := range cs {
		if c.ID == id {
			return c
		}
	}

	return Check{ID: id, Status: "ABSENT"}
}

func gWant(t *testing.T, v CompoundVerdict, outcome string, want map[string]string) {
	t.Helper()
	bad := v.Outcome != outcome || (outcome != OutcomePass && v.Established())
	for k, st := range want {
		step, id := "", k
		if i := strings.Index(k, " "); i > 0 {
			step, id = k[:i], k[i+1:]
		}
		if gCheck(v, step, id).Status != st {
			bad = true
			t.Errorf("%s: %s, want %s", k, gCheck(v, step, id).Status, st)
		}
	}
	if bad {
		raw, _ := json.MarshalIndent(v, "", " ")
		t.Fatalf("want %s, got:\n%s", outcome, raw)
	}
}

// ---------------------------------------------------------------- tests

func TestQ01CGenericPairsPass(t *testing.T) {
	for _, name := range []string{"f05_f09", "f06_f08", "f03_f09", "f03_f06"} {
		t.Run(name, func(t *testing.T) {
			c := loadCase(t, name)
			v, sci := c.run()
			a, b := c.members[0], c.members[1]
			want := map[string]string{"Q01C-CONTRACT": StatusPass, "Q01C-SPEC": StatusPass, "Q01C-RECORD": StatusPass, "Q01C-ID": StatusPass,
				"Q01C-TIMING": StatusPass, "Q01C-ATTRIBUTION:a": StatusPass, "Q01C-ATTRIBUTION:b": StatusPass, "Q01C-MULTIPLICITY:episode": StatusPass}
			for _, m := range c.members {
				want[m.step+" Q01-ID"] = StatusPass
				want[m.step+" Q01-FREEZE"] = StatusPass
				for _, x := range c.criteria() {
					if x.step == m.step {
						want[m.step+" Q01-"+map[string]string{"effect": "EFFECT", "recovery": "FAMILY-RECOVERY"}[x.role]+":"+x.crit.Check.ID] = StatusPass
					}
				}
			}
			want[a.step+" Q01-PRE-INJECTION"], want[b.step+" Q01-POST-RECOVERY"] = StatusPass, StatusPass
			gWant(t, v, OutcomePass, want)
			if v.ContractSHA256 != sci || v.Relationship != RelationshipIndependent {
				t.Errorf("verdict identity %s %s", v.ContractSHA256, v.Relationship)
			}
			// episode-level stationarity is judged once: the other members' copies are recorded, never gating
			if _, ok := v.Members[1].NotGating["Q01-PRE-INJECTION"]; !ok {
				t.Errorf("member %s's pre-injection copy should be recorded as not gating: %v", b.step, v.Members[1].NotGating)
			}
			if _, ok := v.Members[0].NotGating["Q01-POST-RECOVERY"]; !ok {
				t.Errorf("member %s's post-recovery copy should be recorded as not gating: %v", a.step, v.Members[0].NotGating)
			}
			// m counts every member's checks: design_alpha = 0.05 / m
			if got := gCheck(v, "", "Q01C-MULTIPLICITY:episode").Values["m"]; int(got) != len(c.criteria()) {
				t.Errorf("m = %v, want %d", got, len(c.criteria()))
			}
		})
	}
}

func TestQ01CGenericMemberNotManifestedRejects(t *testing.T) {
	for _, name := range []string{"f05_f09", "f06_f08", "f03_f09"} {
		for _, miss := range []string{"a", "b"} {
			t.Run(name+"/"+miss, func(t *testing.T) {
				c := loadCase(t, name)
				m := c.byStep(miss)
				m.manifested = false
				v, _ := c.run()
				var eff string
				for _, x := range c.criteria() {
					if x.step == miss && x.role == "effect" {
						eff = "Q01-EFFECT:" + x.crit.Check.ID
					}
				}
				gWant(t, v, OutcomeReject, map[string]string{miss + " " + eff: StatusFail})
			})
		}
	}
}

func TestQ01CGenericCausalChainN3(t *testing.T) {
	c := loadCase(t, "chain3")
	if len(c.members) != 3 || c.fx.Planning["b"].Separation != SeparationTemporalAlone || c.fx.Planning["c"].Separation != SeparationTemporalAlone {
		t.Fatalf("fixture: %+v", c.fx.Planning)
	}
	v, _ := c.run()
	want := map[string]string{"Q01C-CONTRACT": StatusPass, "Q01C-SPEC": StatusPass, "Q01C-RECORD": StatusPass, "Q01C-TIMING": StatusPass,
		// a: TARGET_DISJOINT by the frozen closure proof (contaminated_by = []) under a multiplicative spec
		"Q01C-ATTRIBUTION:a": StatusPass,
		// b: its ALONE effect window is attributable, its recovery window overlaps c's fault
		"Q01C-ATTRIBUTION:b": StatusMissing,
		"Q01C-ATTRIBUTION:c": StatusPass,
		// the declared propagation edges are not judged (no exported test): never PASS
		"Q01C-PROPAGATION:a->b": StatusMissing, "Q01C-PROPAGATION:b->c": StatusMissing}
	for _, x := range c.criteria() {
		id := x.step + " Q01-" + map[string]string{"effect": "EFFECT", "recovery": "FAMILY-RECOVERY"}[x.role] + ":" + x.crit.Check.ID
		want[id] = StatusPass
		if x.step == "b" && x.role == "recovery" {
			want[id] = StatusMissing
		}
	}
	gWant(t, v, OutcomeInconclusive, want)
	if d := gCheck(v, "b", "Q01-FAMILY-RECOVERY:b-recovery-"+quiescence.MetricSlotDatastoreP95S).Detail; !strings.HasPrefix(d, "ATTRIBUTION (") {
		t.Errorf("b's recovery check detail %q", d)
	}

	// the realised order breaks the causal order: c applied before b -> REJECT
	c2 := loadCase(t, "chain3")
	c2.shiftApplied["c"] = -110 // c applied before b
	v2, _ := c2.run()
	if v2.Outcome != OutcomeReject || gCheck(v2, "", "Q01C-TIMING").Status != StatusFail || !strings.Contains(gCheck(v2, "", "Q01C-TIMING").Detail, "causal_chain") {
		raw, _ := json.MarshalIndent(v2.Checks, "", " ")
		t.Fatalf("broken causal order: %s\n%s", v2.Outcome, raw)
	}
}

func TestQ01CGenericHolmAcrossMembers(t *testing.T) {
	c := loadCase(t, "f03_f06")
	c.method, c.holmBinomial = "holm", true
	v, _ := c.run()
	gWant(t, v, OutcomePass, map[string]string{"Q01C-MULTIPLICITY:binom": StatusPass, "Q01C-MULTIPLICITY:episode": StatusPass,
		"a Q01-EFFECT:a-effect-" + quiescence.MetricTargetNon2xxExactBinomial: StatusPass, "b Q01-EFFECT:b-effect-" + quiescence.MetricTargetNon2xxExactBinomial: StatusPass})
	ck := gCheck(v, "a", "Q01-EFFECT:a-effect-"+quiescence.MetricTargetNon2xxExactBinomial)
	if ck.Values["rule_holm"] != 1 || ck.Values["holm_threshold"] <= 0 || !strings.Contains(gCheck(v, "", "Q01C-MULTIPLICITY:binom").Detail, "2 member") {
		t.Errorf("holm across members not applied: %v / %s", ck.Values, gCheck(v, "", "Q01C-MULTIPLICITY:binom").Detail)
	}
	// b not manifested: its binomial check fails the step-down -> REJECT
	c2 := loadCase(t, "f03_f06")
	c2.method, c2.holmBinomial = "holm", true
	c2.byStep("b").manifested = false
	v2, _ := c2.run()
	gWant(t, v2, OutcomeReject, map[string]string{"b Q01-EFFECT:b-effect-" + quiescence.MetricTargetNon2xxExactBinomial: StatusFail})

	// holm_stepdown on a family holding a threshold check is refused (fail-closed)
	c3 := loadCase(t, "f03_f06")
	c3.method, c3.holmBinomial = "holm", true
	v3 := func() CompoundVerdict {
		cs := c3.criteria()
		for _, x := range cs {
			if x.crit.Metric == quiescence.MetricTargetNon2xxDelta && x.role == "effect" && x.step == "a" {
				x.crit.Check.Alpha.HolmFamily, x.crit.Check.Alpha.RankRule = "binom", quiescence.RankRuleHolm
			}
		}
		size := map[string]int{}
		for _, x := range cs {
			size[x.crit.Check.Alpha.HolmFamily]++
		}
		for _, x := range cs {
			x.crit.Check.Alpha.M = size[x.crit.Check.Alpha.HolmFamily]
			x.crit.Check.Alpha.DesignAlpha = 0.05 / float64(x.crit.Check.Alpha.M)
		}
		dir := t.TempDir()
		c3.build(filepath.Join(dir, "s"))
		rec := c3.record(cs)
		con, sci := c3.contract(cs, rec)
		return EvaluateCompound(CompoundInputs{StageDir: filepath.Join(dir, "s"), EpisodeID: gEpisode, Seed: gSeed, CampaignID: gCampaign, ClusterUID: gCluster,
			GateAEnd: fxTime(gT0 - 200), QueuesDeclared: true, Contract: con, ContractSHA256: sci, Spec: c3.fx.Spec, Tolerances: rec, ScratchDir: dir})
	}()
	if v3.Established() {
		t.Fatal("holm over a threshold check must never PASS")
	}
	if st := gCheck(v3, "", "Q01C-MULTIPLICITY:binom").Status; st != StatusMissing {
		raw, _ := json.MarshalIndent(v3, "", " ")
		t.Fatalf("holm over a threshold family: %s\n%s", st, raw)
	}
}

func TestQ01CGenericCompoundMetrics(t *testing.T) {
	attr := func(id, step string) map[string]any {
		return map[string]any{"id": id, "role": "effect", "member": step, "metric": MetricMemberAttribution, "h0": "not attributed", "h1": "attributed",
			"direction": "increase", "criterion": map[string]any{"op": ">=", "value": 1, "unit": "bool"},
			"alpha_allocated": map[string]any{"holm_family": "episode", "family_alpha": 0.05, "rank_rule": "bonferroni"},
			"n_required":      map[string]any{"value": 1, "unit": "events"}, "n_effective_rule": map[string]any{"inflation": 1}}
	}
	c := loadCase(t, "f05_f09")
	c.extraChecks = []map[string]any{attr("ATTR-a", "a"), attr("ATTR-b", "b")}
	v, _ := c.run()
	gWant(t, v, OutcomePass, map[string]string{"Q01C-COMPOUND:ATTR-a": StatusPass, "Q01C-COMPOUND:ATTR-b": StatusPass})

	c = loadCase(t, "f05_f09")
	c.extraChecks = []map[string]any{attr("ATTR-a", "a"), attr("ATTR-b", "b")}
	c.byStep("b").manifested = false
	v, _ = c.run()
	gWant(t, v, OutcomeReject, map[string]string{"Q01C-COMPOUND:ATTR-a": StatusPass, "Q01C-COMPOUND:ATTR-b": StatusFail})

	for _, metric := range []string{quiescence.MetricCompoundOverlapErrorExcess, quiescence.MetricCompoundOverlapSlowExcess, quiescence.MetricCompoundPropagationEdge} {
		c = loadCase(t, "f05_f09")
		x := attr("INTER", "a")
		x["metric"] = metric
		c.extraChecks = []map[string]any{x}
		v, _ = c.run()
		gWant(t, v, OutcomeInconclusive, map[string]string{"Q01C-COMPOUND:INTER": StatusMissing})
	}
}

func TestQ01CGenericBindingRefusals(t *testing.T) {
	type mut struct {
		name, id string
		edit     func(c *gCase)
	}
	for _, m := range []mut{
		{"draft", "Q01C-CONTRACT", func(c *gCase) { c.editContract = func(ct map[string]any) { ct["status"] = "DRAFT" } }},
		{"spec pin", "Q01C-SPEC", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ct["members"].(map[string]any)["compound_spec"].(map[string]any)["sha256"] = strings.Repeat("e", 64)
			}
		}},
		{"record pin", "Q01C-RECORD", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ct["acceptance"].(map[string]any)["tolerances"].(map[string]any)["sha256"] = strings.Repeat("e", 64)
			}
		}},
		{"criterion differs", "Q01C-RECORD", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ck := ct["acceptance"].(map[string]any)["checks"].([]any)[0].(map[string]any)
				ck["criterion"].(map[string]any)["value"] = 0.01
			}
		}},
		{"wrong member", "Q01C-RECORD", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ct["acceptance"].(map[string]any)["checks"].([]any)[0].(map[string]any)["member"] = "b"
			}
		}},
		{"m not across members", "Q01C-CONTRACT", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				for _, x := range ct["acceptance"].(map[string]any)["checks"].([]any) {
					a := x.(map[string]any)["alpha_allocated"].(map[string]any)
					a["m"], a["design_alpha"] = 2, 0.025 // as if each member were its own family
				}
			}
		}},
		{"unknown check field (strict)", "Q01C-CONTRACT", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ct["acceptance"].(map[string]any)["checks"].([]any)[0].(map[string]any)["thresholdz"] = 1
			}
		}},
		{"unknown planning key (strict)", "Q01C-CONTRACT", func(c *gCase) {
			c.editContract = func(ct map[string]any) {
				ct["members"].(map[string]any)["by_step"].(map[string]any)["a"].(map[string]any)["planning"].(map[string]any)["override"] = true
			}
		}},
		{"scope families", "Q01C-CONTRACT", func(c *gCase) {
			c.editContract = func(ct map[string]any) { ct["scope"].(map[string]any)["families"] = []string{"F01", "F02"} }
		}},
		{"unknown spec field (strict)", "Q01C-SPEC", func(c *gCase) { c.respec(func(m map[string]any) { m["shortcut"] = true }) }},
		{"relationship", "Q01C-SPEC", func(c *gCase) {
			c.editContract = func(ct map[string]any) { ct["scope"].(map[string]any)["relationship"] = RelationshipCausalChain }
		}},
	} {
		t.Run(m.name, func(t *testing.T) {
			c := loadCase(t, "f06_f08")
			m.edit(c)
			v, _ := c.run()
			gWant(t, v, OutcomeInconclusive, map[string]string{m.id: StatusMissing})
		})
	}
	t.Run("pin", func(t *testing.T) {
		c := loadCase(t, "f06_f08")
		dir := t.TempDir()
		c.build(dir)
		cs := c.criteria()
		rec := c.record(cs)
		con, _ := c.contract(cs, rec)
		v := EvaluateCompound(CompoundInputs{StageDir: dir, EpisodeID: gEpisode, Seed: gSeed, CampaignID: gCampaign, ClusterUID: gCluster,
			GateAEnd: fxTime(gT0 - 200), QueuesDeclared: true, Contract: con, ContractSHA256: strings.Repeat("f", 64), Spec: c.fx.Spec, Tolerances: rec, ScratchDir: dir})
		gWant(t, v, OutcomeInconclusive, map[string]string{"Q01C-CONTRACT": StatusMissing})
	})
}

func TestQ01CGenericAttributionRefusals(t *testing.T) {
	for _, sep := range []string{"NOT_SEPARABLE", ""} {
		c := loadCase(t, "f05_f09")
		p := c.fx.Planning["b"]
		p.Separation = sep
		c.fx.Planning["b"] = p
		v, _ := c.run()
		gWant(t, v, OutcomeInconclusive, map[string]string{"Q01C-ATTRIBUTION:b": StatusMissing, "Q01C-ATTRIBUTION:a": StatusPass})
	}
	// TARGET_DISJOINT under an additive spec still needs the frozen closure result contaminated_by = [] (review MINOR)
	c0 := loadCase(t, "f05_f09")
	p0 := c0.fx.Planning["a"]
	p0.ContaminatedBy = []string{"b"}
	c0.fx.Planning["a"] = p0
	v0, _ := c0.run()
	gWant(t, v0, OutcomeInconclusive, map[string]string{"Q01C-ATTRIBUTION:a": StatusMissing, "Q01C-ATTRIBUTION:b": StatusPass})
	// declared TEMPORAL_ALONE but judged over the whole (overlapping) effect interval
	c := loadCase(t, "f05_f09")
	p := c.fx.Planning["a"]
	p.Separation = SeparationTemporalAlone
	c.fx.Planning["a"] = p
	c.byStep("a").to, c.byStep("a").toOff = quiescence.AnchorCleared, 0
	c.byStep("a").from, c.byStep("a").fromOff = quiescence.AnchorApplied, 15
	v, _ := c.run() // the record keeps the whole (overlapping) effect interval
	gWant(t, v, OutcomeInconclusive, map[string]string{"Q01C-ATTRIBUTION:a": StatusMissing})
	// a member not manifested whose checks are unattributable stays INCONCLUSIVE, never PASS
	c = loadCase(t, "f05_f09")
	p = c.fx.Planning["b"]
	p.Separation = "NOT_SEPARABLE"
	c.fx.Planning["b"] = p
	c.byStep("b").manifested = false
	v, _ = c.run()
	if v.Established() {
		t.Fatal("an unattributable member must never PASS")
	}
}

// D-STAT-5a: a MEASURED guard departure downgrades scientific FAILs only (q01's own scientificCheck inside each member view;
// q01c's own scientific decisions at the compound level); integrity FAILs stand; an unmeasured guard is never a departure.
func TestQ01CGenericGuardPrecedence(t *testing.T) {
	// unmeasured (the q01 gate is closed): the guard is MISSING, not a departure, so b's effect FAIL stands
	c := loadCase(t, "f06_f08")
	c.guard = true
	c.byStep("b").manifested = false
	v, _ := c.run()
	gWant(t, v, OutcomeReject, map[string]string{"a Q01-GUARD:GATE-A-GUARD": StatusMissing, "b Q01-GUARD:GATE-A-GUARD": StatusMissing,
		"b Q01-EFFECT:b-effect-" + quiescence.MetricTargetNon2xxDelta: StatusFail, "Q01C-GUARD-PRECEDENCE": "ABSENT"})

	restore := quiescence.SetGateADepartureEnabled(true)
	defer restore()
	// measured, no departure (reference = the baseline's 0): nothing is downgraded
	c = loadCase(t, "f06_f08")
	c.guard = true
	c.byStep("b").manifested = false
	v, _ = c.run()
	gWant(t, v, OutcomeReject, map[string]string{"a Q01-GUARD:GATE-A-GUARD": StatusPass, "b Q01-GUARD:GATE-A-GUARD": StatusPass})

	// measured departure: the guard is judged in every member view; b's scientific FAIL becomes MISSING -> INCONCLUSIVE
	dep := func() *gCase {
		c := loadCase(t, "f06_f08")
		c.guard, c.guardRef = true, 0.5
		c.byStep("b").manifested = false
		return c
	}
	v, _ = dep().run()
	eff := "b Q01-EFFECT:b-effect-" + quiescence.MetricTargetNon2xxDelta
	gWant(t, v, OutcomeInconclusive, map[string]string{eff: StatusMissing, "Q01C-GUARD-PRECEDENCE": StatusMissing})
	if d := gCheck(v, "b", strings.TrimPrefix(eff, "b ")).Detail; !strings.HasPrefix(d, GuardDeparturePrefix) {
		t.Errorf("b's effect detail %q", d)
	}
	// a departure never masks an integrity FAIL: q01c's TIMING stands ...
	c = dep()
	c.shiftApplied["b"] = 10
	v, _ = c.run()
	gWant(t, v, OutcomeReject, map[string]string{"Q01C-TIMING": StatusFail, eff: StatusMissing})
	// ... and so does q01's FREEZE (the record frozen after the application)
	c = dep()
	late := "2027-02-01T00:00:00Z"
	c.editRecord = func(tol *quiescence.Tolerances) { tol.Derivation.FrozenAt = late }
	c.editContract = func(ct map[string]any) {
		ct["freeze_at"] = late
		ct["lifecycle"].(map[string]any)["freeze"].(map[string]any)["at"] = late
	}
	v, _ = c.run()
	gWant(t, v, OutcomeReject, map[string]string{"a Q01-FREEZE": StatusFail, "b Q01-FREEZE": StatusFail})

	// the compound-level rule on its own: q01c's scientific FAIL is downgraded, an integrity FAIL is not
	in := CompoundVerdict{Checks: []Check{{ID: "Q01C-TIMING", Status: StatusFail, Detail: "late"}},
		Members: []MemberResult{{Step: "a", Checks: []Check{{ID: "Q01-GUARD:G", Status: StatusMissing, Detail: "GUARD_DEPARTURE: measured"},
			{ID: "Q01-EFFECT:x", Status: StatusFail, Detail: "holm", Values: map[string]float64{ValueQ01CScientific: 1}},
			{ID: "Q01-ID", Status: StatusFail, Detail: "id"}}}}}
	g := GuardPrecedence(in)
	if g.Members[0].Checks[1].Status != StatusMissing || g.Members[0].Checks[2].Status != StatusFail || g.Checks[0].Status != StatusFail || g.Outcome != OutcomeReject {
		raw, _ := json.MarshalIndent(g, "", " ")
		t.Fatalf("D-STAT-5a: %s", raw)
	}
	if in.Members[0].Checks[1].Status != StatusFail {
		t.Error("GuardPrecedence must not mutate its input")
	}
	// a pre_injection-window guard is refused in a compound (fail-closed)
	c = loadCase(t, "f06_f08")
	c.guard = true
	c.editRecord = func(tol *quiescence.Tolerances) {
		tol.GuardChecks[0].Check.ToleranceRef = strings.Replace(tol.GuardChecks[0].Check.ToleranceRef, "window=baseline", "window=pre_injection", 1)
	}
	c.editContract = func(ct map[string]any) {
		for _, x := range ct["acceptance"].(map[string]any)["checks"].([]any) {
			if k := x.(map[string]any); k["id"] == "GATE-A-GUARD" {
				k["tolerance_ref"] = strings.Replace(k["tolerance_ref"].(string), "window=baseline", "window=pre_injection", 1)
			}
		}
	}
	v, _ = c.run()
	gWant(t, v, OutcomeInconclusive, map[string]string{"Q01C-RECORD": StatusMissing})
}

// MAJOR-3 (the reviewer's scenario): member a does not manifest, member b raises namespace errors, a is judged by a
// namespace-scoped criterion under TARGET_DISJOINT. q01's own view would PASS it; the compound must not.
func TestQ01CGenericNamespaceScopeIsNotAttributable(t *testing.T) {
	c := loadCase(t, "f03_f06")
	c.nsOnly["a"] = true
	c.byStep("a").manifested = false
	c.respec(func(m map[string]any) {
		m["attribution_plan"].(map[string]any)["member_metrics"].(map[string]any)["a"] = quiescence.MetricNSNon2xxDelta
	})
	v, _ := c.run()
	id := "Q01-EFFECT:a-effect-" + quiescence.MetricNSNon2xxDelta
	gWant(t, v, OutcomeInconclusive, map[string]string{"a " + id: StatusMissing, "Q01C-ATTRIBUTION:a": StatusMissing})
	if d := gCheck(v, "a", id).Detail; !strings.Contains(d, "NAMESPACE_SCOPE") || !strings.Contains(d, "was PASS") {
		t.Fatalf("a's namespace criterion: %q (q01's own view must have passed it on b's errors)", d)
	}
}

// memberScoped is exactly the I10 catalogue's target / slot / queue / pod series.
func TestQ01CGenericMemberScopedIsI10(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ops", "factory", "v2", "iface", "examples", "metric-catalogue.v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Metrics map[string]struct {
			Series string `json:"series"`
		} `json:"metrics"`
	}
	if err := json.Unmarshal(raw, &cat); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for n, e := range cat.Metrics {
		switch e.Series {
		case "target", "slot", "queue", "pod":
			want[n] = true
		}
	}
	if fmt.Sprint(sortedKeys(want)) != fmt.Sprint(sortedKeys(memberScoped)) {
		t.Fatalf("memberScoped %v, I10 %v", sortedKeys(memberScoped), sortedKeys(want))
	}
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

// No pair-specific code: generic.go names no family, actuator or step.
func TestQ01CGenericNamesNoFamily(t *testing.T) {
	raw, err := os.ReadFile("generic.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for fam, act := range gActuators {
		if strings.Contains(src, `"`+fam+`"`) || strings.Contains(src, act) {
			t.Errorf("generic.go names %s / %s", fam, act)
		}
	}
	for _, s := range []string{ActuatorA, ActuatorB, Scenario, "svc-"} {
		if strings.Contains(src, s) {
			t.Errorf("generic.go names %q", s)
		}
	}
}
