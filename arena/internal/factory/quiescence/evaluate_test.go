package quiescence

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The synthetic sealed E2 stage: one ERROR_RATE-like fault on svc-001
// (slot d0, queue slot q0) in a world with queues. Times are unix seconds
// from t0.
const (
	t0         = 1_800_000_000.0
	fxEpisode  = "ep-0123456789abcdef0123"
	fxSeed     = 1_234_567
	fxActuator = "F-ERROR-RATE"
	fxTarget   = "svc-001"
	fxSlot     = "d0"
	fxCampaign = "nf-case-02"
	fxCluster  = "5e5e0004-0000-4000-8000-5e5e00000004"
)

// fixture is every knob a test turns.
type fixture struct {
	baselineStart, baselineEnd float64
	obsStart, obsEnd           float64
	applied, cleared           float64
	effectStart, effectEnd     float64
	recStart, recEnd           float64
	episodeEnd, gateAEnd       float64

	// errorRPS is the target's non-2xx rate in [applied+15, cleared].
	errorRPS float64
	// queueEffect / queueRecovery: queue depth in the effect window and in
	// the recovery window (0 otherwise).
	queueEffect, queueRecovery float64
	podReplaced                bool
	// preErrorRPS: target non-2xx in the 150 s before the application.
	preErrorRPS float64

	manifest map[string]any
	journal  map[string]any
	diag     map[string]any
	logs     map[string]any
	tel      map[string]any
	// dropMetrics are export files not written; gap / reset mutate series.
	dropMetrics map[string]bool
	// metricGap removes the samples of one metric's target series in a span.
	metricGap     [2]float64
	metricGapName string
	// extraPods are additional up series (pod names) reporting throughout.
	extraPods []string
	// earlyReplace replaces the target pod at this instant instead of at
	// the application.
	earlyReplace float64
	gap          [2]float64
	resetAt      float64
	noExport     bool
	noGateAEnd   bool
	// C12 (Q01 v2) knobs. slow puts a service's requests (http) or the
	// target slot's operations (service "ds") of the steps in (from, to]
	// into bucket le (le "+Inf": beyond the last finite bucket);
	// errorUntil extends the target's errors past the removal.
	slow       []slowSpan
	errorUntil float64
	// staleScrape: in (from, to] every target's exported sample holds a
	// scrape age s old (Prometheus' lookback after a missed scrape).
	staleScrape [3]float64
	// newPodAt: a second svc-000 pod first scraped at this instant whose
	// counters already hold 50 requests (counted since its process start).
	newPodAt float64
	// bornStatusAt: svc-000's first 503 series, first sampled here.
	bornStatusAt float64
	noScrapes    bool
	// queueRecoveryUntil limits queueRecovery to the recovery's first part.
	queueRecoveryUntil float64
	// C13: bgRPS overrides svc-000's request rate (default 10), so that the
	// target can be a small share of the namespace's traffic.
	bgRPS float64
}

const (
	fxPod000    = "svc-000-7b8b9c2d4-bcdfg"
	fxPod000New = "svc-000-7b8b9c2d4-zqxwv"
	fxPodTarget = fxTarget + "-5f6d7c8b9-kxzqp"
	fxPodNew    = fxTarget + "-5f6d7c8b9-wvnmr"
)

// fxInstance is a pod's scrape address.
func fxInstance(pod string) string {
	return map[string]string{fxPod000: "10.0.0.1:8080", fxPod000New: "10.0.0.4:8080", fxPodTarget: "10.0.0.2:8080", fxPodNew: "10.0.0.3:8080"}[pod]
}

// target labels Prometheus puts on every series it scrapes from pod.
func fxTargetLabels(pod string, l map[string]string) map[string]string {
	l["job"], l["instance"], l["pod"] = "arena-node", fxInstance(pod), pod
	if l["instance"] == "" {
		l["instance"] = pod + ":8080"
	}

	return l
}

type slowSpan struct {
	svc      string
	from, to float64
	le       string
}

// slowLE is the bucket the fixture's slow spans put svc's step ts into.
func (f *fixture) slowLE(svc string, ts float64) string {
	for _, s := range f.slow {
		if s.svc == svc && ts > s.from && ts <= s.to {
			return s.le
		}
	}

	return ""
}

func leValue(le string) float64 {
	if le == "+Inf" {
		return math.Inf(1)
	}
	v, _ := strconv.ParseFloat(le, 64)

	return v
}

func newFixture() *fixture {
	f := &fixture{baselineStart: t0 + 100, baselineEnd: t0 + 220, obsStart: t0 + 260, obsEnd: t0 + 800, applied: t0 + 500, cleared: t0 + 620,
		effectStart: t0 + 500, effectEnd: t0 + 575, recStart: t0 + 640, recEnd: t0 + 700, episodeEnd: t0 + 810, gateAEnd: t0 - 200,
		errorRPS: 3, queueEffect: 40, dropMetrics: map[string]bool{}}

	return f
}

func iso(s float64) string {
	sec, frac := math.Modf(s)
	return time.Unix(int64(sec), int64(frac*1e9)).UTC().Format(time.RFC3339Nano)
}

func (f *fixture) build(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := filepath.Join(dir, "run")
	put := func(rel string, v any) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(v)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := map[string]any{"episode_id": fxEpisode, "episode_seed": fxSeed, "scenario_shape": "E2", "episode_state": "ARCHIVED", "cleanup_state": "COMPLETE",
		"archive_complete": true,
		"phases": map[string]any{"episode_start": iso(f.baselineStart), "episode_end": iso(f.episodeEnd),
			"baseline":    map[string]any{"start": iso(f.baselineStart), "end": iso(f.baselineEnd), "criterion": "ADMITTED"},
			"observation": map[string]any{"start": iso(f.obsStart), "end": iso(f.obsEnd)},
			"faults": []any{map[string]any{"fault_id": fxActuator, "applied_at": iso(f.applied), "cleared_at": iso(f.cleared),
				"effect":   map[string]any{"start": iso(f.effectStart), "end": iso(f.effectEnd), "criterion": "OBSERVED", "consecutive": 2},
				"recovery": map[string]any{"start": iso(f.recStart), "end": iso(f.recEnd), "criterion": "RECOVERED", "consecutive": 3}}}},
		"decision": map[string]any{"disposition": "TRAINABLE", "reasons": []any{}, "recovery_class": "RECOVERED"}}
	for k, v := range f.manifest {
		m[k] = v
	}
	put("run/dataset/"+fxEpisode+".json", m)
	j := map[string]any{"episode_id": fxEpisode, "fault_id": fxActuator, "state": "RECOVERY_VERIFIED", "actuation": "APPLIED", "recovery": "RECOVERED",
		"applied_at": iso(f.applied + 0.004), "removed_at": iso(f.cleared)}
	for k, v := range f.journal {
		j[k] = v
	}
	put("run/journal/"+fxEpisode+"/"+fxActuator+".json", j)
	tel := map[string]any{"capture_status": "telemetry_complete", "identity": map[string]any{"episode_id": fxEpisode}}
	for k, v := range f.tel {
		tel[k] = v
	}
	put("run/telemetry/episodes/episode-x-phase-final-telemetry.json", tel)
	diag := map[string]any{"complete": true, "totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 0, "pods_deleted": 0},
		"watch": map[string]any{"decode_errors": 0}}
	for k, v := range f.diag {
		diag[k] = v
	}
	put("run/logs/episodes/episode-x-phase-final-log-capture-diagnostics.json", diag)
	logs := map[string]any{"capture_status": "logs_complete"}
	for k, v := range f.logs {
		logs[k] = v
	}
	put("run/logs/episodes/episode-x-phase-final-logs.json", logs)
	if !f.noGateAEnd {
		p := filepath.Join(dir, "gate-a", "RUNNER-END-TIME")
		_ = os.MkdirAll(filepath.Dir(p), 0o700)
		_ = os.WriteFile(p, []byte(time.Unix(int64(f.gateAEnd), 0).UTC().Format("2006-01-02T15:04:05Z")+"\n"), 0o444)
	}
	if !f.noExport {
		f.export(t, filepath.Join(dir, "prometheus-export"))
	}
	_ = run

	return dir
}

type fxSeries struct {
	labels map[string]string
	vals   [][2]any
}

// export writes a 5 s grid over [t0, t0+900]: two services at 10 rps each,
// latency mostly under 0.1 s, the target's errors in the effect, the queue
// depth knobs, up per pod.
func (f *fixture) export(t *testing.T, dir string) {
	t.Helper()
	_ = os.MkdirAll(dir, 0o700)
	ns := "arena-" + fxEpisode
	series := map[string][]*fxSeries{}
	get := func(metric string, labels map[string]string) *fxSeries {
		key := fmt.Sprint(labels)
		for _, s := range series[metric] {
			if fmt.Sprint(s.labels) == key {
				return s
			}
		}
		s := &fxSeries{labels: labels}
		series[metric] = append(series[metric], s)
		return s
	}
	counters := map[string]float64{}
	// slowCount[svc][le]: requests (operations) the slow spans put in le.
	slowCount := map[string]map[string]float64{}
	addSlow := func(svc, le string, n float64) {
		if slowCount[svc] == nil {
			slowCount[svc] = map[string]float64{}
		}
		slowCount[svc][le] += n
	}
	bucket := func(svc string, normal float64, le string, frac float64) float64 {
		v := math.Floor(normal * frac)
		for sle, n := range slowCount[svc] {
			if leValue(sle) <= leValue(le) {
				v += n
			}
		}
		return v
	}
	targetPod := func(ts float64) string {
		if f.podReplaced && ts > f.applied || f.earlyReplace > 0 && ts > f.earlyReplace {
			return fxPodNew
		}
		return fxPodTarget
	}
	scrapeAt := map[string][][2]any{}
	for ts := t0; ts <= t0+900; ts += 5 {
		if ts > f.gap[0] && ts < f.gap[1] {
			continue
		}
		inEffect := ts > f.applied+15 && ts <= f.cleared
		inErrors := inEffect || (f.errorUntil > 0 && ts > f.applied+15 && ts <= f.errorUntil)
		inPre := ts > f.applied-150 && ts <= f.applied
		type podRate struct {
			svc, pod string
			rps      float64
		}
		bg := 10.0
		if f.bgRPS > 0 {
			bg = f.bgRPS
		}
		pods := []podRate{{"svc-000", fxPod000, bg}, {fxTarget, targetPod(ts), 10}}
		if f.newPodAt > 0 && ts >= f.newPodAt {
			pods = append(pods, podRate{"svc-000", fxPod000New, 2})
		}
		for _, pr := range pods {
			svc, pod := pr.svc, pr.pod
			okRPS, errRPS := pr.rps, 0.0
			if svc == fxTarget && inErrors {
				okRPS, errRPS = 10-f.errorRPS, f.errorRPS
			}
			if svc == fxTarget && inPre {
				okRPS, errRPS = 10-f.preErrorRPS, f.preErrorRPS
			}
			if pod == fxPod000New && counters[pod+"200"] == 0 {
				counters[pod+"200"] = 50 - okRPS*5 // requests served before its first scrape
			}
			for status, rps := range map[string]float64{"200": okRPS, "500": errRPS} {
				k := pod + status
				counters[k] += rps * 5
				v := counters[k]
				if f.resetAt > 0 && ts >= f.resetAt && svc == fxTarget && status == "200" {
					v -= counters[pod+"200@reset"]
				}
				if f.resetAt > 0 && ts < f.resetAt && svc == fxTarget && status == "200" {
					counters[pod+"200@reset"] = counters[k]
				}
				s := get("http_requests_total", fxTargetLabels(pod, map[string]string{"service": svc, "status": status, "namespace": ns}))
				s.vals = append(s.vals, [2]any{ts, fmt.Sprint(v)})
			}
			if le := f.slowLE(svc, ts); le != "" {
				addSlow(pod, le, okRPS*5+errRPS*5)
				counters[pod+"slow"] += okRPS*5 + errRPS*5
			}
			total := counters[pod+"200"] + counters[pod+"500"] - counters[pod+"slow"]
			for le, frac := range map[string]float64{"0.1": 0.9, "0.5": 0.99, "1": 1, "2.5": 1, "5": 1, "10": 1, "+Inf": 1} {
				s := get("http_request_duration_seconds_bucket", fxTargetLabels(pod, map[string]string{"service": svc, "le": le}))
				s.vals = append(s.vals, [2]any{ts, fmt.Sprint(bucket(pod, total, le, frac))})
			}
		}
		if f.bornStatusAt > 0 && ts >= f.bornStatusAt {
			s := get("http_requests_total", fxTargetLabels(fxPod000, map[string]string{"service": "svc-000", "status": "503", "namespace": ns}))
			s.vals = append(s.vals, [2]any{ts, "1"})
		}
		tp := targetPod(ts)
		k := tp + "ds"
		counters[k] += 20 * 5
		s := get("datastore_ops_total", fxTargetLabels(tp, map[string]string{"service": fxTarget, "datastore_slot": fxSlot}))
		s.vals = append(s.vals, [2]any{ts, fmt.Sprint(counters[k])})
		if le := f.slowLE("ds", ts); le != "" {
			addSlow(tp+"ds", le, 100)
			counters[tp+"dsslow"] += 100
		}
		for le, frac := range map[string]float64{"0.01": 0.95, "0.1": 1, "0.25": 1, "0.5": 1, "1": 1, "2.5": 1, "+Inf": 1} {
			b := get("datastore_duration_seconds_bucket", fxTargetLabels(tp, map[string]string{"service": fxTarget, "datastore_slot": fxSlot, "le": le}))
			b.vals = append(b.vals, [2]any{ts, fmt.Sprint(bucket(tp+"ds", counters[k]-counters[tp+"dsslow"], le, frac))})
		}
		depth := 0.0
		if inEffect {
			depth = f.queueEffect
		}
		if ts >= f.recStart && ts <= f.recEnd && (f.queueRecoveryUntil == 0 || ts <= f.queueRecoveryUntil) {
			depth = f.queueRecovery
		}
		q := get("queue_depth", map[string]string{"service": fxTarget, "queue_slot": "q0"})
		q.vals = append(q.vals, [2]any{ts, fmt.Sprint(depth)})
		qk := get("queue_depth_known", map[string]string{"service": fxTarget, "queue_slot": "q0"})
		qk.vals = append(qk.vals, [2]any{ts, "1"})
		ups := append([]string{fxPod000, tp}, f.extraPods...)
		if f.newPodAt > 0 && ts >= f.newPodAt {
			ups = append(ups, fxPod000New)
		}
		for _, p := range ups {
			u := get("up", map[string]string{"pod": p})
			u.vals = append(u.vals, [2]any{ts, "1"})
			age := 1.0
			if ts > f.staleScrape[0] && ts <= f.staleScrape[1] {
				age = f.staleScrape[2]
			}
			key := p
			scrapeAt[key] = append(scrapeAt[key], [2]any{ts, fmt.Sprint(ts - age)})
		}
	}
	if !f.noScrapes {
		var res []map[string]any
		for p, vals := range scrapeAt {
			res = append(res, map[string]any{"metric": fxTargetLabels(p, map[string]string{"namespace": ns}), "values": vals})
		}
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
		_ = os.WriteFile(filepath.Join(dir, ScrapeTimestampsFile), raw, 0o600)
	}
	for metric, ss := range series {
		if f.dropMetrics[metric] {
			continue
		}
		if metric == f.metricGapName {
			for _, sr := range ss {
				if sr.labels["service"] != fxTarget {
					continue
				}
				kept := sr.vals[:0]
				for _, v := range sr.vals {
					if ts := v[0].(float64); ts > f.metricGap[0] && ts < f.metricGap[1] {
						continue
					}
					kept = append(kept, v)
				}
				sr.vals = kept
			}
		}
		var res []map[string]any
		for _, s := range ss {
			res = append(res, map[string]any{"metric": s.labels, "values": s.vals})
		}
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
		_ = os.WriteFile(filepath.Join(dir, metric+".json"), raw, 0o600)
	}
	raw, _ := json.Marshal(map[string]any{"namespace": ns, "start": t0, "end": t0 + 900, "step_s": 5})
	_ = os.WriteFile(filepath.Join(dir, "SUMMARY.json"), raw, 0o600)
	listExport(t, dir)
}

// tolerances is a complete, valid record (TEST values, not a proposal).
func tolerances() Tolerances {
	return Tolerances{Schema: TolerancesSchemaV1, Contract: ContractV1, Status: StatusPreregistered, PreregisteredBy: "Test Operator",
		PreregisteredAt: "2026-10-23T00:00:00Z", CampaignID: fxCampaign, ClusterUID: fxCluster, BaselineReference: BaselineReferenceEpisodeInternalV1,
		Telemetry: TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
		Timing: TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
			MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
		Baseline:     BaselineTolerances{MaxNon2xxRatio: 0.05, MaxQueueDepth: 5, RequireTargetsUp: true, MinRequestsPerSec: 0.5},
		PreInjection: Stationarity{Non2xxAbsDelta: 0.005, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		PostRecovery: Stationarity{Non2xxAbsDelta: 0.01, P95RelDelta: 0.25, QueueDepthFactor: 2, QueueDepthAdd: 5, RequireTargetsUp: true},
		Families: map[string]FamilyThresholds{
			fxActuator: {EffectWindow: Window{From: AnchorApplied, StartOffsetSeconds: 15, To: AnchorCleared},
				Effect:   []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtLeast, Value: 0.25}},
				Recovery: []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.05}}},
		}}
}

func input(dir string) Input {
	return Input{StageDir: dir, EpisodeID: fxEpisode, Seed: fxSeed, ActuatorID: fxActuator, TargetService: fxTarget, TargetSlot: fxSlot,
		QueuesDeclared: true, CampaignID: fxCampaign, ClusterUID: fxCluster, Tolerances: tolerances(), TolerancesSHA256: strings.Repeat("a", 64)}
}

func check(v Verdict, id string) Check {
	for _, c := range v.Checks {
		if c.ID == id {
			return c
		}
	}

	return Check{ID: id, Status: "ABSENT"}
}

func want(t *testing.T, v Verdict, outcome, id, status string) {
	t.Helper()
	if v.Outcome != outcome || check(v, id).Status != status || (outcome != OutcomePass && v.Established()) {
		raw, _ := json.MarshalIndent(v, "", " ")
		t.Fatalf("want %s with %s %s, got:\n%s", outcome, id, status, raw)
	}
}

// A valid fault with proven effect, recovery and quiescence: PASS.
func TestQ01ValidFaultEpisodePasses(t *testing.T) {
	v := Evaluate(input(newFixture().build(t)))
	want(t, v, OutcomePass, "Q01-EFFECT", StatusPass)
	if !v.Established() || len(v.Reasons) != 0 {
		t.Fatalf("%+v", v)
	}
	if got := check(v, "Q01-EFFECT").Values[MetricTargetNon2xxDelta]; math.Abs(got-0.3) > 0.01 {
		t.Fatalf("target non-2xx delta %v, want ~0.3", got)
	}
}

func TestQ01NoActualFault(t *testing.T) {
	f := newFixture()
	f.journal = map[string]any{"actuation": "NOT_APPLIED", "applied_at": "0001-01-01T00:00:00Z"}
	want(t, Evaluate(input(f.build(t))), OutcomeReject, "Q01-APPLY", StatusFail)
	g := newFixture()
	g.errorRPS = 0
	want(t, Evaluate(input(g.build(t))), OutcomeReject, "Q01-EFFECT", StatusFail)
}

func TestQ01MissingOrAmbiguousEffect(t *testing.T) {
	small := newFixture()
	small.errorRPS = 1 // 0.1 < 0.25
	want(t, Evaluate(input(small.build(t))), OutcomeReject, "Q01-EFFECT", StatusFail)
	harness := newFixture()
	harness.manifest = map[string]any{}
	dir := harness.build(t)
	editJSON(t, filepath.Join(dir, "run", "dataset", fxEpisode+".json"), func(m map[string]any) {
		m["phases"].(map[string]any)["faults"].([]any)[0].(map[string]any)["effect"].(map[string]any)["criterion"] = "NOT_OBSERVED"
	})
	want(t, Evaluate(input(dir)), OutcomeReject, "Q01-APPLY", StatusFail)
	// No pre-registered family threshold: never PASS on Affected > 0.
	in := input(newFixture().build(t))
	delete(in.Tolerances.Families, fxActuator)
	in.Tolerances.Families["F-OTHER"] = tolerances().Families[fxActuator]
	want(t, Evaluate(in), OutcomeInconclusive, "Q01-TOL", StatusMissing)
	// The effect metric cannot be measured (the target exports no series).
	in = input(newFixture().build(t))
	in.TargetService = "svc-404"
	v := Evaluate(in)
	if v.Established() || check(v, "Q01-EFFECT").Status == StatusPass {
		t.Fatalf("unmeasurable effect passed: %+v", v)
	}
}

func TestQ01RecoveryNeverReached(t *testing.T) {
	for name, edit := range map[string]func(*fixture){
		"recovery class incomplete": func(f *fixture) {
			f.manifest = map[string]any{"decision": map[string]any{"disposition": "TRAINABLE", "recovery_class": "RECOVERY_INCOMPLETE"}}
		},
		"journal not recovered": func(f *fixture) { f.journal = map[string]any{"recovery": "RECOVERY_NOT_OBSERVED"} },
		"journal state":         func(f *fixture) { f.journal = map[string]any{"state": "REMOVED"} },
		"never removed":         func(f *fixture) { f.journal = map[string]any{"removed_at": "0001-01-01T00:00:00Z"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			edit(f)
			v := Evaluate(input(f.build(t)))
			if v.Outcome != OutcomeReject {
				t.Fatalf("%s: %s %v", name, v.Outcome, v.Reasons)
			}
		})
	}
}

func TestQ01QueueBacklogAndQueueSeries(t *testing.T) {
	f := newFixture()
	f.queueRecovery = 40
	want(t, Evaluate(input(f.build(t))), OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
	g := newFixture()
	g.dropMetrics = map[string]bool{"queue_depth": true, "queue_depth_known": true}
	want(t, Evaluate(input(g.build(t))), OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
	// A world without queues does not need queue series.
	in := input(g.build(t))
	in.QueuesDeclared = false
	want(t, Evaluate(in), OutcomePass, "Q01-TELEMETRY", StatusPass)
	unknown := newFixture()
	dir := unknown.build(t)
	editSeries(t, filepath.Join(dir, "prometheus-export", "queue_depth_known.json"), func(ts float64) string {
		if ts > t0+300 && ts < t0+330 {
			return "0"
		}
		return ""
	})
	want(t, Evaluate(input(dir)), OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
}

func TestQ01MissingTelemetryAndLogs(t *testing.T) {
	f := newFixture()
	f.noExport = true
	want(t, Evaluate(input(f.build(t))), OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
	g := newFixture()
	g.dropMetrics = map[string]bool{"http_request_duration_seconds_bucket": true}
	want(t, Evaluate(input(g.build(t))), OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
	for name, edit := range map[string]func(*fixture){
		"streaming capture incomplete": func(f *fixture) { f.diag = map[string]any{"complete": false} },
		"uncovered container": func(f *fixture) {
			f.diag = map[string]any{"totals": map[string]any{"containers_uncovered": 1, "containers_tainted": 0, "read_errors": 0}}
		},
		"read error": func(f *fixture) {
			f.diag = map[string]any{"totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 1}}
		},
		"final logs incomplete without turnover": func(f *fixture) {
			f.logs = map[string]any{"capture_status": "logs_incomplete", "reason": "pod_identity_discontinuity"}
		},
		"telemetry capture incomplete": func(f *fixture) { f.tel = map[string]any{"capture_status": "telemetry_incomplete"} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture()
			edit(f)
			want(t, Evaluate(input(f.build(t))), OutcomeInconclusive, "Q01-CAPTURE", StatusMissing)
		})
	}
	// The reviewed exception: the legacy snapshot is incomplete across a
	// pod turnover the streaming capture proved.
	h := newFixture()
	h.logs = map[string]any{"capture_status": "logs_incomplete", "reason": "pod_identity_discontinuity"}
	h.diag = map[string]any{"totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 0, "pods_deleted": 1}}
	want(t, Evaluate(input(h.build(t))), OutcomePass, "Q01-CAPTURE", StatusPass)
}

func TestQ01Windows(t *testing.T) {
	inverted := newFixture()
	inverted.recStart, inverted.recEnd = inverted.cleared-30, inverted.cleared-10
	want(t, Evaluate(input(inverted.build(t))), OutcomeReject, "Q01-WINDOWS", StatusFail)
	order := newFixture()
	order.baselineEnd = order.obsStart + 10
	want(t, Evaluate(input(order.build(t))), OutcomeReject, "Q01-WINDOWS", StatusFail)
	short := newFixture()
	short.baselineStart = short.baselineEnd - 60
	want(t, Evaluate(input(short.build(t))), OutcomeInconclusive, "Q01-WINDOWS", StatusMissing)
	brief := newFixture()
	brief.cleared, brief.recStart, brief.recEnd = brief.applied+25, brief.applied+30, brief.applied+90
	want(t, Evaluate(input(brief.build(t))), OutcomeInconclusive, "Q01-WINDOWS", StatusMissing)
	skew := newFixture()
	skew.journal = map[string]any{"applied_at": iso(skew.applied + 5)}
	want(t, Evaluate(input(skew.build(t))), OutcomeReject, "Q01-APPLY", StatusFail)
	gate := newFixture()
	gate.gateAEnd = gate.baselineStart - 30
	want(t, Evaluate(input(gate.build(t))), OutcomeReject, "Q01-GATE-A-GAP", StatusFail)
	noGate := newFixture()
	noGate.noGateAEnd = true
	want(t, Evaluate(input(noGate.build(t))), OutcomeInconclusive, "Q01-GATE-A-GAP", StatusMissing)
}

func TestQ01IdentityMismatch(t *testing.T) {
	dir := newFixture().build(t)
	for name, edit := range map[string]func(*Input){
		"seed": func(in *Input) { in.Seed++ },
		"actuator": func(in *Input) {
			in.ActuatorID = "F-SERVICE-LATENCY"
			in.Tolerances.Families["F-SERVICE-LATENCY"] = tolerances().Families[fxActuator]
		},
		"campaign": func(in *Input) { in.CampaignID = "nf-case-99" },
		"cluster":  func(in *Input) { in.ClusterUID = "other-uid" },
	} {
		in := input(dir)
		edit(&in)
		if v := Evaluate(in); v.Outcome != OutcomeReject {
			t.Fatalf("%s mismatch: %s %v", name, v.Outcome, v.Reasons)
		}
	}
	// Another world's export (namespace) is never this episode's.
	f := newFixture()
	d := f.build(t)
	editJSON(t, filepath.Join(d, "prometheus-export", "SUMMARY.json"), func(m map[string]any) { m["namespace"] = "arena-ep-other" })
	want(t, Evaluate(input(d)), OutcomeReject, "Q01-TELEMETRY", StatusFail)
	// The scenario must be E2.
	g := newFixture()
	g.manifest = map[string]any{"scenario_shape": "E1"}
	want(t, Evaluate(input(g.build(t))), OutcomeReject, "Q01-ID", StatusFail)
}

func TestQ01CounterResetAndTelemetryGap(t *testing.T) {
	f := newFixture()
	f.resetAt = t0 + 160 // inside the baseline
	v := Evaluate(input(f.build(t)))
	if v.Established() || !strings.Contains(strings.Join(v.Reasons, " "), "counter reset") {
		t.Fatalf("a counter reset passed: %v", v.Reasons)
	}
	g := newFixture()
	g.gap = [2]float64{t0 + 520, t0 + 560} // inside the effect window
	want(t, Evaluate(input(g.build(t))), OutcomeInconclusive, "Q01-TELEMETRY", StatusMissing)
}

func TestQ01InterruptedOrUncleanedEpisode(t *testing.T) {
	for name, m := range map[string]map[string]any{
		"failed":        {"episode_state": "FAILED", "cleanup_state": "DESTROYED_NO_ENVELOPE", "archive_complete": false},
		"not cleaned":   {"cleanup_state": "PENDING"},
		"no archive":    {"archive_complete": false},
		"not trainable": {"decision": map[string]any{"disposition": "NOT_TRAINABLE", "recovery_class": "RECOVERED"}},
	} {
		f := newFixture()
		f.manifest = m
		v := Evaluate(input(f.build(t)))
		if v.Outcome != OutcomeReject || check(v, "Q01-DISPOSITION").Status != StatusFail {
			t.Fatalf("%s: %s %v", name, v.Outcome, v.Reasons)
		}
	}
	// No manifest or journal at all (an interrupted stage): never PASS.
	dir := newFixture().build(t)
	_ = os.RemoveAll(filepath.Join(dir, "run", "dataset"))
	want(t, Evaluate(input(dir)), OutcomeInconclusive, "Q01-ID", StatusMissing)
}

func TestQ01ContaminatedBaselineAndPreInjection(t *testing.T) {
	// A queue backlog in the baseline (Gate-A carry-over) is outside it.
	dir := newFixture().build(t)
	editSeries(t, filepath.Join(dir, "prometheus-export", "queue_depth.json"), func(ts float64) string {
		if ts >= t0+100 && ts <= t0+220 {
			return "30"
		}
		return ""
	})
	want(t, Evaluate(input(dir)), OutcomeReject, "Q01-BASELINE", StatusFail)
	// Errors before the injection: the pre-injection segment is not
	// stationary against the baseline.
	f := newFixture()
	f.preErrorRPS = 1
	want(t, Evaluate(input(f.build(t))), OutcomeReject, "Q01-PRE-INJECTION", StatusFail)
}

func TestQ01PodReplacedMetric(t *testing.T) {
	f := newFixture()
	f.podReplaced = true
	in := input(f.build(t))
	fam := in.Tolerances.Families[fxActuator]
	fam.Effect = append(fam.Effect, Criterion{Metric: MetricTargetPodReplaced, Op: OpAtLeast, Value: 1})
	in.Tolerances.Families[fxActuator] = fam
	want(t, Evaluate(in), OutcomePass, "Q01-EFFECT", StatusPass)
	g := newFixture()
	in = input(g.build(t))
	in.Tolerances.Families[fxActuator] = fam
	want(t, Evaluate(in), OutcomeReject, "Q01-EFFECT", StatusFail)
}

func TestQ01ToleranceRecordRefusals(t *testing.T) {
	if err := tolerances().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Tolerances){
		"unsigned":             func(x *Tolerances) { x.Status = "UNSIGNED_PROPOSAL" },
		"placeholder approver": func(x *Tolerances) { x.PreregisteredBy = "HUMAN" },
		"no approver":          func(x *Tolerances) { x.PreregisteredBy = "" },
		"no timestamp":         func(x *Tolerances) { x.PreregisteredAt = "" },
		"unbound":              func(x *Tolerances) { x.CampaignID = "" },
		"other contract":       func(x *Tolerances) { x.Contract = "arena.d9.q01.v0" },
		"gate-a reference":     func(x *Tolerances) { x.BaselineReference = "GATE_A_PRE_INJECTION" },
		"zero samples":         func(x *Tolerances) { x.Telemetry.MinSamples = 0 },
		"no family":            func(x *Tolerances) { x.Families = nil },
		"no effect criterion":  func(x *Tolerances) { f := x.Families[fxActuator]; f.Effect = nil; x.Families[fxActuator] = f },
		"unknown metric": func(x *Tolerances) {
			f := x.Families[fxActuator]
			f.Effect = []Criterion{{Metric: "affected_gt_0", Op: OpAtLeast, Value: 1}}
			x.Families[fxActuator] = f
		},
		"bad op": func(x *Tolerances) {
			f := x.Families[fxActuator]
			f.Effect = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: ">", Value: 1}}
			x.Families[fxActuator] = f
		},
		"inverted effect window": func(x *Tolerances) {
			f := x.Families[fxActuator]
			f.EffectWindow = Window{From: AnchorApplied, StartOffsetSeconds: 60, To: AnchorApplied, EndOffsetSeconds: 10}
			x.Families[fxActuator] = f
		},
		"queue factor below one": func(x *Tolerances) { x.PostRecovery.QueueDepthFactor = 0.5 },
		"negative tolerance":     func(x *Tolerances) { x.PreInjection.P95RelDelta = -1 },
		"min pre > pre":          func(x *Tolerances) { x.Timing.MinPreInjectionSeconds = 300 },
	} {
		x := tolerances()
		x.Families = map[string]FamilyThresholds{fxActuator: tolerances().Families[fxActuator]}
		edit(&x)
		if err := x.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
		in := input(newFixture().build(t))
		in.Tolerances = x
		if v := Evaluate(in); v.Established() {
			t.Fatalf("%s: evaluated PASS", name)
		}
	}
	// Unknown fields are refused, and the pin must match.
	raw, _ := json.Marshal(tolerances())
	if _, err := ParseTolerances(append(raw[:len(raw)-1], []byte(`,"extra":1}`)...)); err == nil {
		t.Fatal("unknown field accepted")
	}
	p := filepath.Join(t.TempDir(), "tol.json")
	_ = os.WriteFile(p, raw, 0o600)
	if _, err := LoadTolerances(p, strings.Repeat("0", 64)); err == nil {
		t.Fatal("a record that is not the pinned bytes was accepted")
	}
}

func TestQ01QuantileAndIncrease(t *testing.T) {
	s := series{t: []float64{0, 5, 10, 15}, v: []float64{10, 20, 30, 40}}
	if inc, ok, reset := increase(s, window{5, 15}); !ok || reset || inc != 20 {
		t.Fatalf("increase %v %v %v", inc, ok, reset)
	}
	born := series{t: []float64{10, 15}, v: []float64{3, 8}}
	if inc, ok, _ := increase(born, window{5, 15}); !ok || inc != 8 {
		t.Fatalf("born-in-window increase %v", inc)
	}
	reset := series{t: []float64{0, 5, 10}, v: []float64{10, 2, 4}}
	if _, _, r := increase(reset, window{0, 10}); !r {
		t.Fatal("reset not detected")
	}
	e := &export{metrics: map[string][]series{"h_bucket": {
		{labels: map[string]string{"le": "0.1"}, t: []float64{0, 10}, v: []float64{0, 50}},
		{labels: map[string]string{"le": "1"}, t: []float64{0, 10}, v: []float64{0, 100}},
		{labels: map[string]string{"le": "+Inf"}, t: []float64{0, 10}, v: []float64{0, 100}},
	}}}
	if q, why := e.quantile(0.95, "h_bucket", selector{}, window{0, 10}); why != "" || math.Abs(q-(0.1+0.9*(95-50)/50.0)) > 1e-9 {
		t.Fatalf("p95 %v %s", q, why)
	}
	e.metrics["h_bucket"][2].v[1] = 1000 // 90 % of the observations above 1 s
	if _, why := e.quantile(0.95, "h_bucket", selector{}, window{0, 10}); !strings.Contains(why, "+Inf") {
		t.Fatalf("a +Inf-bucket quantile was a measurement: %q", why)
	}
}

func editJSON(t *testing.T, path string, edit func(map[string]any)) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	raw, _ = json.Marshal(m)
	_ = os.WriteFile(path, raw, 0o600)
}

// editSeries replaces every sample value for which f returns a non-empty
// string.
func editSeries(t *testing.T, path string, f func(ts float64) string) {
	t.Helper()
	if f == nil {
		return
	}
	editJSON(t, path, func(m map[string]any) {
		for _, r := range m["data"].(map[string]any)["result"].([]any) {
			for _, p := range r.(map[string]any)["values"].([]any) {
				pv := p.([]any)
				if v := f(pv[0].(float64)); v != "" {
					pv[1] = v
				}
			}
		}
	})
}

// C10 review: a metric whose own target series is absent or stops in a
// window is MISSING, never a zero (an op-rate ratio of 0 is no evidence).
func TestQ01TargetSeriesGapIsMissingNotAnEffect(t *testing.T) {
	f := newFixture()
	f.metricGapName = "datastore_ops_total"
	f.metricGap = [2]float64{f.applied + 20, f.cleared + 1}
	in := input(f.build(t))
	fam := in.Tolerances.Families[fxActuator]
	fam.Effect = []Criterion{{Metric: MetricSlotOpRateRatio, Op: OpAtMost, Value: 0.765}}
	in.Tolerances.Families[fxActuator] = fam
	want(t, Evaluate(in), OutcomeInconclusive, "Q01-EFFECT", StatusMissing)
	// The same gap in the target's http series for the non-2xx metric.
	g := newFixture()
	g.metricGapName = "http_requests_total"
	g.metricGap = [2]float64{g.applied + 20, g.cleared + 1}
	want(t, Evaluate(input(g.build(t))), OutcomeInconclusive, "Q01-EFFECT", StatusMissing)
}

// C10 review MAJOR-2: a family whose effect criteria a zero effect
// satisfies is refused.
func TestQ01VacuousEffectCriteriaRefused(t *testing.T) {
	for _, c := range []Criterion{
		{Metric: MetricTargetP95DeltaS, Op: OpAtMost, Value: 5},
		{Metric: MetricSlotOpRateRatio, Op: OpAtLeast, Value: 0},
		{Metric: MetricSlotOpRateRatio, Op: OpAtMost, Value: 1},
		{Metric: MetricTargetPodReplaced, Op: OpAtLeast, Value: 0},
		{Metric: MetricNSNon2xxDelta, Op: OpAtLeast, Value: -1},
		{Metric: MetricSlotQueueDepthGrowth, Op: OpAtLeast, Value: 0},
	} {
		x := tolerances()
		fam := x.Families[fxActuator]
		fam.Effect = []Criterion{c}
		x.Families[fxActuator] = fam
		if err := x.Validate(); err == nil {
			t.Fatalf("vacuous criterion %+v accepted", c)
		}
	}
	for _, c := range []Criterion{
		{Metric: MetricTargetP95DeltaS, Op: OpAtLeast, Value: 0.24}, {Metric: MetricSlotOpRateRatio, Op: OpAtMost, Value: 0.765},
		{Metric: MetricTargetPodReplaced, Op: OpAtLeast, Value: 1}, {Metric: MetricSlotQueueDepthGrowth, Op: OpAtLeast, Value: 14},
	} {
		if !ExcludesNoChange(c) {
			t.Fatalf("%+v should exclude no change", c)
		}
	}
}

// C10 review: the effect window must overlap the fault.
func TestQ01EffectWindowMustOverlapTheFault(t *testing.T) {
	in := input(newFixture().build(t))
	fam := in.Tolerances.Families[fxActuator]
	fam.EffectWindow = Window{From: AnchorCleared, StartOffsetSeconds: 25, To: AnchorCleared, EndOffsetSeconds: 70}
	in.Tolerances.Families[fxActuator] = fam
	want(t, Evaluate(in), OutcomeReject, "Q01-WINDOWS", StatusFail)
}

// C10 review: a pod replaced before the application is not the fault's
// effect; another service sharing the name prefix never counts.
func TestQ01PodReplacementAttribution(t *testing.T) {
	pod := func(f *fixture) Input {
		in := input(f.build(t))
		fam := in.Tolerances.Families[fxActuator]
		fam.Effect = append(fam.Effect, Criterion{Metric: MetricTargetPodReplaced, Op: OpAtLeast, Value: 1})
		in.Tolerances.Families[fxActuator] = fam
		return in
	}
	early := newFixture()
	early.earlyReplace = early.applied - 60
	want(t, Evaluate(pod(early)), OutcomeInconclusive, "Q01-EFFECT", StatusMissing)
	// A pod of "svc-001-db" (another service) never stands in for the
	// target's: with the target not replaced, the metric is 0.
	other := newFixture()
	other.extraPods = []string{fxTarget + "-db-6c7d8f9z2-zzzzz"}
	v := Evaluate(pod(other))
	if v.Established() || check(v, "Q01-EFFECT").Values[MetricTargetPodReplaced] != 0 {
		t.Fatalf("a prefix-sharing service counted: %+v", v.Checks)
	}
}

// C10 review: a non-finite bucket bound is refused (never a NaN p95 that
// silently passes a comparison).
func TestQ01NonFiniteBucketBoundRefused(t *testing.T) {
	e := &export{metrics: map[string][]series{"h_bucket": {
		{labels: map[string]string{"le": "NaN"}, t: []float64{0, 10}, v: []float64{0, 50}},
		{labels: map[string]string{"le": "+Inf"}, t: []float64{0, 10}, v: []float64{0, 100}},
	}}}
	if _, why := e.quantile(0.95, "h_bucket", selector{}, window{0, 10}); !strings.Contains(why, "not a finite") {
		t.Fatalf("NaN le accepted: %q", why)
	}
}

// C10 review: tolerance values that would make a check vacuous are refused.
func TestQ01VacuousTolerancesRefused(t *testing.T) {
	for name, edit := range map[string]func(*Tolerances){
		"gap as long as a window":   func(x *Tolerances) { x.Telemetry.MaxGapSeconds = 20 },
		"skew as long as an effect": func(x *Tolerances) { x.Timing.MaxClockSkewSeconds = 20 },
		"no gate-a gap":             func(x *Tolerances) { x.Timing.MinGateAGapSeconds = 0 },
		"no traffic floor":          func(x *Tolerances) { x.Baseline.MinRequestsPerSec = 0 },
		"error ratio 100%":          func(x *Tolerances) { x.Baseline.MaxNon2xxRatio = 1 },
		"p95 change 100%":           func(x *Tolerances) { x.PostRecovery.P95RelDelta = 1 },
		"non-2xx change 100%":       func(x *Tolerances) { x.PreInjection.Non2xxAbsDelta = 1 },
	} {
		x := tolerances()
		edit(&x)
		if err := x.Validate(); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

// Deployment pod names only (pod-template-hash and suffix alphabet).
func TestQ01PodNamesOfAService(t *testing.T) {
	e := &export{metrics: map[string][]series{"up": {}}}
	for _, p := range []string{"svc-005-69ff84d49f-5krzg", "svc-005-db-0", "svc-005-0", "svc-0050-69ff84d49f-5krzg", "svc-005-db-69ff84d49f-5krzg", "svc-005-69ff84d49f-5krza"} {
		e.metrics["up"] = append(e.metrics["up"], series{labels: map[string]string{"pod": p}, t: []float64{1}, v: []float64{1}})
	}
	got := e.podsOf("svc-005")
	if len(got) != 1 || got[0].labels["pod"] != "svc-005-69ff84d49f-5krzg" {
		t.Fatalf("pods of svc-005: %v", got)
	}
}
