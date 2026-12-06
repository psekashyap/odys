package compound

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// The synthetic sealed DC-1 stage. World: svc-000 (front door, route r0 ->
// svc-001), svc-001 (entry, c0 -> X), X = svc-002 (c0 -> Y, required sync),
// Y = svc-003 (leaf). 4 rps flow through every hop. Times are unix seconds.
const (
	fxT0       = 1_900_000_000.0
	fxEpisode  = "ep-0123456789abcdef0123"
	fxSeed     = 7_654_321
	fxCampaign = "D9_MULTISEED_PILOT_V1"
	fxCluster  = "5e5e0004-0000-4000-8000-5e5e00000004"
	fxFD       = "svc-000"
	fxEntry    = "svc-001"
	fxX        = "svc-002"
	fxY        = "svc-003"
	fxYOld     = "svc-003-5f6d7c8b9-kxzqp"
	fxYNew     = "svc-003-5f6d7c8b9-wvnmr"
	fxYOldUID  = "4d3c832e-c7c6-43f1-a809-09146680e1b7"
	fxStep     = 5.0
	fxRate     = 4.0 // requests per second through every hop
)

var fxPods = map[string]string{fxFD: "svc-000-7b8b9c2d4-bcdfg", fxEntry: "svc-001-7b8b9c2d4-bcdfh", fxX: "svc-002-7b8b9c2d4-bcdfj"}

func fxInstance(pod string) string { return pod + ":8080" }

func fxLabels(pod string, l map[string]string) map[string]string {
	l["job"], l["instance"], l["pod"] = "arena-node", fxInstance(pod), pod
	return l
}

// fixture is every knob a test turns.
type fixture struct {
	t *testing.T
	// Sealed instants.
	bl0, bl1, w0, obs1, epEnd float64
	aA, rA, aB, rB, eBEnd     float64
	rA0, rA1, rB0, rB1, vB    float64
	gateA, gateAB             time.Time

	// Model knobs.
	latencyOn      bool    // A's latency on X while active
	latencyUntil   float64 // A's latency ends here (default rA)
	latencyFrom    float64 // A's latency starts here (default aA)
	fdSlow         bool    // the front door's requests carry X's latency (default true)
	bFailures      int     // failed X->Y calls just after aB
	propagate      bool    // X answers 502 and X's callers fail on them
	fdErrors       bool    // the front door answers the propagated errors non-2xx
	refFailureAt   float64 // a failed X->Y call (and its propagation) at this instant
	callerRefAt    float64 // a failed caller->X call only (A-induced timeout) at this instant
	yErrorsInRec   float64 // Y non-2xx rate during [rA, rA1]
	blErrors       bool    // 40 % of every hop's responses fail in the baseline
	podReplaced    bool
	yReplaceEarly  float64 // Y's pod replaced at this instant (before aB)
	dropMetric     map[string]bool
	jRecoveryB     string // B journal recovery (RECOVERY_NOT_OBSERVED: anchored path)
	noConfirmation bool
	// Isolating knobs (C14 integration, contract review MAJOR-2): each turns
	// off exactly one signal the default fixture carries.
	xNotSlow       bool    // X's own http duration histogram carries no latency (its callers' call slots still do)
	callersNotSlow bool    // X's callers' call-slot duration histograms carry no latency (X's own still does)
	noX502         bool    // X answers no 502 although X->Y calls fail and X's callers' calls fail
	longRequestAt  float64 // one request of X takes (10 s, 30 s] and completes in the scrape step ending here (le "30" bucket)

	// Hooks on the sealed documents.
	editManifest func(m map[string]any)
	editJournalA func(j map[string]any)
	editJournalB func(j map[string]any)
	editWorld    func(w map[string]any, cfgs map[string]string)
	editDiag     func(d map[string]any)
	reads        map[string]map[string]map[string]int64 // fault -> window -> observations
	edges        map[string]map[string][2]int64         // window -> "svc/slot" -> {exercised, failed}
	skipRead     map[string]bool                        // "fault/window" or "edges/window"
	readShift    float64                                // shift every read window start by this
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, bl0: fxT0 + 20, bl1: fxT0 + 140, w0: fxT0 + 160, latencyOn: true, bFailures: 6, propagate: true, fdErrors: true,
		podReplaced: true, dropMetric: map[string]bool{}, jRecoveryB: "RECOVERY_NOT_OBSERVED", skipRead: map[string]bool{}}
	f.aA, f.aB, f.rA = f.w0+180.5, f.w0+300.4, f.w0+420.2
	f.rB = f.aB + 1.8
	f.eBEnd = f.aB + 75
	f.rA0, f.rA1 = f.rA, f.rA+40
	f.rB0, f.rB1 = f.eBEnd, f.rA+40.5
	f.vB = f.rB1 + 0.8
	f.obs1 = f.w0 + 560
	f.epEnd = f.obs1 + 1
	f.gateA, f.gateAB = fxTime(fxT0-500), fxTime(fxT0-300)
	f.latencyUntil, f.latencyFrom, f.fdSlow = f.rA, f.aA, true
	f.reads = map[string]map[string]map[string]int64{
		ActuatorA: {WindowAOnly: {"exercised_ops": 480, SignalA: 480, "mutation_present": 0}, WindowBEffect: {"exercised_ops": 240, SignalA: 240, "mutation_present": 0},
			WindowOverlap: {"exercised_ops": 480, SignalA: 480, "mutation_present": 0}, WindowPost: {"exercised_ops": 1100, SignalA: 0, "mutation_present": 0}},
		ActuatorB: {WindowAOnly: {"exercised_ops": 480, SignalB: 0, "mutation_present": 0}, WindowBEffect: {"exercised_ops": 240, SignalB: 6, "mutation_present": 0},
			WindowOverlap: {"exercised_ops": 480, SignalB: 6, "mutation_present": 0}, WindowPost: {"exercised_ops": 1100, SignalB: 0, "mutation_present": 0}},
	}
	f.edges = map[string]map[string][2]int64{
		WindowAOnly:   {fxEntry + "/c0": {480, 0}, fxX + "/c0": {480, 0}},
		WindowBEffect: {fxEntry + "/c0": {240, 6}, fxX + "/c0": {240, 6}},
		WindowOverlap: {fxEntry + "/c0": {480, 6}, fxX + "/c0": {480, 6}},
		WindowPost:    {fxEntry + "/c0": {1100, 0}, fxX + "/c0": {1100, 0}},
	}

	return f
}

func fxTime(s float64) time.Time {
	sec, frac := math.Modf(s)
	return time.Unix(int64(sec), int64(math.Round(frac*1e9))).UTC()
}

func iso(s float64) string { return fxTime(s).Format(time.RFC3339Nano) }

// testRecord is a complete record built from the signed values (TEST
// signer, never a signature).
func testRecord(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ops", "factory", "compound", "q01c", "Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["status"], m["preregistered_by"], m["preregistered_at"] = StatusPreregistered, "Test Fixture Signer", "2026-10-25T13:00:00Z"
	m["campaign_id"], m["cluster_uid"] = fxCampaign, fxCluster
	out, _ := json.Marshal(m)

	return out
}

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// inputs are the Inputs of the fixture's stage dir.
func (f *fixture) inputs(dir string) Inputs {
	rec := testRecord(f.t)
	return Inputs{StageDir: dir, EpisodeID: fxEpisode, Seed: fxSeed, CampaignID: fxCampaign, ClusterUID: fxCluster, Scenario: Scenario,
		A: Root{ActuatorID: ActuatorA, TargetService: fxX, Params: map[string]float64{"latency_ms": 600}},
		B: Root{ActuatorID: ActuatorB, TargetService: fxY, Params: map[string]float64{"pod_count": 1}},
		Dependency: Dependency{Rule: DependencyRule, CallerX: fxX, CalleeY: fxY, EdgeSlots: []string{"c0"}, XCallers: []Edge{{fxEntry, "c0"}},
			YCallers: []Edge{{fxX, "c0"}}, EntryServices: []string{fxEntry}, PairsEvaluated: 1, RecordSHA256: strings.Repeat("ab", 32)},
		GateA:            GateAVerdict{State: "QUALIFIED", At: f.gateA, ReceiptSHA256: strings.Repeat("1", 64), SealSHA256: strings.Repeat("2", 64), ActuatorID: ActuatorA, TargetService: fxX},
		GateAB:           GateAVerdict{State: "QUALIFIED", At: f.gateAB, ReceiptSHA256: strings.Repeat("3", 64), SealSHA256: strings.Repeat("4", 64), ActuatorID: ActuatorB, TargetService: fxY},
		TolerancesRecord: rec, TolerancesSHA256: shaHex(rec)}
}

func (f *fixture) put(dir, rel string, v any) {
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		f.t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func fxYAML(name, role string, calls []string, routes ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "service:\n    name: %s\n    role: %s\n    version: v1\n    deploy_sha: 54093e77443e215721fbcd473af2ca41f6f51cff\nserver:\n    port: 8080\n    max_concurrent: 27\n", name, role)
	b.WriteString("endpoints:\n    - path: /work\n      weight: 100\n      work:\n        cpu_ms:\n            dist: fixed\n            value: 5\n        alloc_kb:\n            dist: fixed\n            value: 8\n")
	if len(calls) > 0 {
		b.WriteString("      calls:\n")
		for _, c := range calls {
			b.WriteString(c)
		}
	}
	if len(routes) > 0 {
		b.WriteString("      routing:\n        policy: round_robin\n        targets:\n")
		for _, r := range routes {
			b.WriteString("            - " + r + "\n")
		}
	}
	b.WriteString("consumers: []\ndatastores: {}\ntelemetry:\n    otel_endpoint_env: OTEL_EXPORTER_OTLP_ENDPOINT\n    metric_dialect: canonical\n    log_format: json\n    sample_ratio: 1\n")
	b.WriteString("behaviour:\n    queue_depth_metric: true\n    shed_load_above: 0.85\n    graceful_degrade: true\n")

	return b.String()
}

func fxCall(target string, required bool) string {
	return fmt.Sprintf("        - target: %s\n          path: /work\n          kind: sync\n          timeout_ms: 1000\n          retries:\n            count: 1\n            backoff_ms: 10\n          parallel: false\n          required: %t\n          payload_bytes: 128\n", target, required)
}

func (f *fixture) world(dir string) {
	svc := func(name, role string, calls [][2]string, routes []any) map[string]any {
		cs := []any{}
		for _, c := range calls {
			cs = append(cs, map[string]any{"slot": c[0], "target": c[1]})
		}
		if routes == nil {
			routes = []any{}
		}
		return map[string]any{"name": name, "role": role, "slots": map[string]any{"calls": cs, "routes": routes, "queues": []any{}, "datastores": []any{}}}
	}
	w := map[string]any{"seed": fxSeed, "regime": "small_sparse", "entry_services": []any{fxEntry}, "queues": []any{},
		"traffic": map[string]any{"entry_services": []any{fxFD}},
		"services": []any{
			svc(fxFD, "front_door", nil, []any{map[string]any{"slot": "r0", "targets": []any{fxEntry, "svc-004"}}}),
			svc(fxEntry, "entry", [][2]string{{"c0", fxX}}, nil),
			svc(fxX, "mid", [][2]string{{"c0", fxY}}, nil),
			svc(fxY, "leaf", nil, nil),
			svc("svc-004", "leaf", nil, nil),
		}}
	cfgs := map[string]string{
		fxFD:      fxYAML(fxFD, "front_door", nil, fxEntry, "svc-004"),
		"svc-004": fxYAML("svc-004", "leaf", nil),
		fxEntry:   fxYAML(fxEntry, "entry", []string{fxCall(fxX, true)}),
		fxX:       fxYAML(fxX, "mid", []string{fxCall(fxY, true)}),
		fxY:       fxYAML(fxY, "leaf", nil),
	}
	if f.editWorld != nil {
		f.editWorld(w, cfgs)
	}
	wj, _ := json.Marshal(w)
	files := map[string][]byte{"world.json": wj}
	for name, y := range cfgs {
		files["configs/"+name+".yaml"] = []byte(y)
	}
	f.put(dir, "run/world-artifacts/worlds/materialized-"+strings.Repeat("c", 64)+".json",
		map[string]any{"EpisodeID": fxEpisode, "Namespace": "arena-" + fxEpisode, "WorldFiles": files})
}

func (f *fixture) build() string {
	t := f.t
	t.Helper()
	dir := t.TempDir()
	readsOf := func(fault string) []any {
		var out []any
		wins := f.readWindows()
		for _, name := range ReadWindows {
			if f.skipRead[fault+"/"+name] {
				continue
			}
			obs := map[string]any{}
			for k, v := range f.reads[fault][name] {
				obs[k] = v
			}
			out = append(out, map[string]any{"window": name, "start": iso(wins[name][0]), "end": iso(wins[name][1]), "natural_evidence": true, "reason": "", "observations": obs})
		}
		return out
	}
	var edges []any
	for _, name := range ReadWindows {
		if f.skipRead["edges/"+name] {
			continue
		}
		var counts []any
		keys := make([]string, 0, len(f.edges[name]))
		for k := range f.edges[name] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := strings.SplitN(k, "/", 2)
			v := f.edges[name][k]
			counts = append(counts, map[string]any{"service": p[0], "slot": p[1], "exercised": v[0], "failed": v[1]})
		}
		wins := f.readWindows()
		edges = append(edges, map[string]any{"window": name, "start": iso(wins[name][0]), "end": iso(wins[name][1]), "reason": "", "counts": counts})
	}
	bConf := map[string]any{"window_start": iso(f.rB0), "window_end": iso(f.vB + 0.5), "outcome": "RECOVERED", "natural_evidence": true, "target_replaced": false,
		"observations": map[string]any{SignalB: 0, "exercised_ops": 51, "mutation_present": 0}, "after_verdict_at": iso(f.vB), "target_cleared_at": iso(f.rB),
		"confirmed": true, "reason": "",
		"attribution": map[string]any{"window_start": iso(f.rB), "window_end": iso(f.rB0), "outcome": "RECOVERY_NOT_OBSERVED", "natural_evidence": true,
			"target_replaced": false, "observations": map[string]any{SignalB: 5, "exercised_ops": 106, "mutation_present": 0}, "reason": ""}}
	fB := map[string]any{"fault_id": ActuatorB, "applied_at": iso(f.aB + 0.002), "cleared_at": iso(f.rB),
		"effect": map[string]any{"start": iso(f.aB), "end": iso(f.eBEnd), "criterion": "OBSERVED", "stop_reason": "EFFECT_ESTABLISHED", "consecutive": 2,
			"duration_ns": int64((f.eBEnd - f.aB) * 1e9)},
		"recovery":        map[string]any{"start": iso(f.rB0), "end": iso(f.rB1), "criterion": "RECOVERED", "stop_reason": "RECOVERY_ESTABLISHED", "consecutive": 3},
		"recovery_anchor": "EFFECT_END", "recovery_mode": "CONTROLLER_RECONCILE", "compound_reads": readsOf(ActuatorB),
		"drain_checks": []any{map[string]any{"at": iso(f.eBEnd + 10), "drained": true, "deferred": true}, map[string]any{"at": iso(f.rA + 10), "drained": true, "deferred": false}}}
	if !f.noConfirmation {
		fB["recovery_confirmation"] = bConf
	}
	m := map[string]any{"schema": "arena.dataset.manifest.v1", "episode_id": fxEpisode, "episode_seed": fxSeed, "catalogue_id": "E4", "scenario_shape": "E4",
		"scenario_version": 6, "window_start": iso(f.w0), "window_end": iso(f.w0 + 720), "episode_state": "ARCHIVED", "cleanup_state": "COMPLETE", "archive_complete": true,
		"phases": map[string]any{
			"policy":      map[string]any{"effect_min_evidence_ns": int64(60e9), "effect_consecutive": 2, "recovery_consecutive": 3},
			"episode_end": iso(f.epEnd),
			"baseline":    map[string]any{"start": iso(f.bl0), "end": iso(f.bl1), "criterion": "ADMITTED"},
			"observation": map[string]any{"start": iso(f.w0), "end": iso(f.obs1)},
			"faults": []any{
				map[string]any{"fault_id": ActuatorA, "applied_at": iso(f.aA + 0.003), "cleared_at": iso(f.rA),
					"effect":         map[string]any{"start": iso(f.aA), "end": iso(f.rA), "criterion": "OBSERVED", "stop_reason": "TARGET_CLEARED", "consecutive": 2},
					"recovery":       map[string]any{"start": iso(f.rA0), "end": iso(f.rA1), "criterion": "RECOVERED", "stop_reason": "RECOVERY_ESTABLISHED", "consecutive": 3},
					"compound_reads": readsOf(ActuatorA), "drain_checks": []any{map[string]any{"at": iso(f.rA + 10), "drained": true, "deferred": false}}},
				fB,
			},
			"compound_edges": edges,
		},
		"decision": map[string]any{"disposition": "TRAINABLE", "reasons": []any{}, "recovery_class": "RECOVERED"}}
	if f.editManifest != nil {
		f.editManifest(m)
	}
	f.put(dir, "run/dataset/"+fxEpisode+".json", m)
	jA := map[string]any{"episode_id": fxEpisode, "fault_id": ActuatorA, "state": "RECOVERY_VERIFIED", "actuation": "APPLIED", "recovery": "RECOVERED",
		"recovery_mode": "TARGET_NATIVE_TTL", "applied_at": iso(f.aA), "removed_at": iso(f.rA), "deadline": iso(f.aA + 240), "recovery_deadline": iso(f.aA + 540),
		"last_progress_at": iso(f.rA1 + 1), "target_identity": "svc-002-pod", "target_identity_known": true}
	if f.editJournalA != nil {
		f.editJournalA(jA)
	}
	f.put(dir, "run/journal/"+fxEpisode+"/"+ActuatorA+".json", jA)
	jB := map[string]any{"episode_id": fxEpisode, "fault_id": ActuatorB, "state": "RECOVERY_VERIFIED", "actuation": "APPLIED", "recovery": f.jRecoveryB,
		"recovery_mode": "CONTROLLER_RECONCILE", "applied_at": iso(f.aB), "removed_at": iso(f.rB), "deadline": iso(f.aB + 240), "recovery_deadline": iso(f.aB + 540),
		"last_progress_at": iso(f.vB), "target_identity": fxYOldUID, "target_identity_known": true}
	if f.editJournalB != nil {
		f.editJournalB(jB)
	}
	f.put(dir, "run/journal/"+fxEpisode+"/"+ActuatorB+".json", jB)
	f.put(dir, "run/telemetry/episodes/episode-x-phase-final-telemetry.json", map[string]any{"capture_status": "telemetry_complete", "identity": map[string]any{"episode_id": fxEpisode}})
	pods := []any{map[string]any{"name": fxYOld, "uid": fxYOldUID, "deleted": true, "restarts": 0}, map[string]any{"name": fxYNew, "uid": "new-uid", "deleted": false, "restarts": 0}}
	for _, p := range fxPods {
		pods = append(pods, map[string]any{"name": p, "uid": p, "deleted": false, "restarts": 0})
	}
	diag := map[string]any{"complete": true, "totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 0, "pods_deleted": 1},
		"watch": map[string]any{"decode_errors": 0}, "pods": pods}
	if f.editDiag != nil {
		f.editDiag(diag)
	}
	f.put(dir, "run/logs/episodes/episode-x-phase-final-log-capture-diagnostics.json", diag)
	f.put(dir, "run/logs/episodes/episode-x-phase-final-logs.json", map[string]any{"capture_status": "logs_incomplete", "reason": "pod_identity_discontinuity"})
	f.put(dir, "gate-a-CONTROLLER-GATE-A-VERDICT.json", map[string]any{"state": "QUALIFIED", "receipt_sha256": strings.Repeat("1", 64), "seal_sha256": strings.Repeat("2", 64)})
	f.put(dir, "gate-a-b-CONTROLLER-GATE-A-VERDICT.json", map[string]any{"state": "QUALIFIED", "receipt_sha256": strings.Repeat("3", 64), "seal_sha256": strings.Repeat("4", 64)})
	f.world(dir)
	f.export(filepath.Join(dir, "prometheus-export"))

	return dir
}

// readWindows are the fixed read windows the fixture writes.
func (f *fixture) readWindows() map[string][2]float64 {
	s := f.readShift
	return map[string][2]float64{WindowAOnly: {f.aA + s, f.aB}, WindowBEffect: {f.aB, f.aB + 60}, WindowOverlap: {f.aB, f.rA},
		WindowPost: {math.Max(f.rA, f.rB) + 20, f.obs1}}
}

type fxSeries struct {
	labels map[string]string
	vals   [][2]any
}

// export writes a 5 s grid over [fxT0, fxT0 + 1000].
func (f *fixture) export(dir string) {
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
	cnt := map[string]float64{}
	add := func(metric string, labels map[string]string, ts, inc float64) {
		k := metric + fmt.Sprint(labels)
		cnt[k] += inc
		s := get(metric, labels)
		s.vals = append(s.vals, [2]any{ts, fmt.Sprint(cnt[k])})
	}
	// failures in (ts - step, ts]: B's failures right after aB, the
	// reference failure knobs.
	failIn := func(ts float64, at float64, n float64) float64 {
		if at > 0 && at > ts-fxStep && at <= ts {
			return n
		}
		return 0
	}
	scrapes := map[string][][2]any{}
	les := []string{"0.1", "0.5", "1", "2.5", "5", "10", "+Inf"}
	if f.longRequestAt > 0 {
		les = []string{"0.1", "0.5", "1", "2.5", "5", "10", "30", "+Inf"}
	}
	for ts := fxT0; ts <= fxT0+1000; ts += fxStep {
		n := fxRate * fxStep
		slow := f.latencyOn && ts > f.latencyFrom && ts <= f.latencyUntil
		bFail := 0.0
		if ts > f.aB && ts <= f.aB+10 {
			bFail = float64(f.bFailures) / 2
		}
		edgeFail := bFail + failIn(ts, f.refFailureAt, 1)
		callerFail := failIn(ts, f.callerRefAt, 1)
		if f.propagate {
			callerFail += edgeFail
		}
		xFail := 0.0
		if f.propagate && !f.noX502 {
			xFail = edgeFail
		}
		fdFail := 0.0
		if f.fdErrors {
			fdFail = callerFail
		}
		yPod := fxYOld
		yUp := true
		replaceAt := f.aB
		if f.yReplaceEarly > 0 {
			replaceAt = f.yReplaceEarly
		}
		if f.podReplaced && ts > replaceAt {
			yPod = fxYNew
			if ts <= replaceAt+fxStep {
				yUp = false // the replacement is first scraped one step later
			}
		}
		type hop struct {
			svc, pod   string
			ok, bad    float64
			badStatus  string
			slow       bool
			downstream string // call slot of its call
			callBad    float64
		}
		yErr := 0.0
		if ts > f.rA && ts <= f.rA1 {
			yErr = f.yErrorsInRec * fxStep
		}
		hops := []hop{
			{fxFD, fxPods[fxFD], n - fdFail, fdFail, "502", slow && f.fdSlow, "", 0},
			{fxEntry, fxPods[fxEntry], n - callerFail, callerFail, "502", slow, "c0", callerFail},
			{fxX, fxPods[fxX], n - xFail, xFail, "502", slow && !f.xNotSlow, "c0", edgeFail},
		}
		if yUp {
			hops = append(hops, hop{fxY, yPod, n - edgeFail - yErr, yErr, "500", false, "", 0})
		}
		for i := range hops {
			if f.blErrors && ts > f.bl0 && ts <= f.bl1 {
				hops[i].ok, hops[i].bad = hops[i].ok-8, hops[i].bad+8
			}
		}
		for _, h := range hops {
			add("http_requests_total", fxLabels(h.pod, map[string]string{"service": h.svc, "endpoint": "/work", "status": "200", "namespace": ns}), ts, h.ok)
			if h.bad > 0 || cnt["http_requests_total"+fmt.Sprint(fxLabels(h.pod, map[string]string{"service": h.svc, "endpoint": "/work", "status": h.badStatus, "namespace": ns}))] > 0 {
				add("http_requests_total", fxLabels(h.pod, map[string]string{"service": h.svc, "endpoint": "/work", "status": h.badStatus, "namespace": ns}), ts, h.bad)
			}
			total := h.ok + h.bad
			long := h.svc == fxX && failIn(ts, f.longRequestAt, 1) > 0
			for _, le := range les {
				frac := 1.0
				switch {
				case h.slow && (le == "0.1" || le == "0.5"):
					frac = 0
				case !h.slow && le == "0.1":
					frac = 0.9
				}
				inc := total * frac
				if long && le != "30" && le != "+Inf" && inc >= 1 {
					inc-- // the long request is above every bucket below 30 s
				}
				add("http_request_duration_seconds_bucket", fxLabels(h.pod, map[string]string{"service": h.svc, "endpoint": "/work", "le": le}), ts, inc)
			}
			if h.downstream != "" {
				add("downstream_calls_total", fxLabels(h.pod, map[string]string{"service": h.svc, "call_slot": h.downstream, "outcome": "ok"}), ts, n-h.callBad)
				ek := "downstream_calls_total" + fmt.Sprint(fxLabels(h.pod, map[string]string{"service": h.svc, "call_slot": h.downstream, "outcome": "error"}))
				if h.callBad > 0 || cnt[ek] > 0 {
					add("downstream_calls_total", fxLabels(h.pod, map[string]string{"service": h.svc, "call_slot": h.downstream, "outcome": "error"}), ts, h.callBad)
				}
				callerSlow := h.svc == fxEntry && slow && !f.callersNotSlow // svc-001's calls to X carry X's latency
				for _, le := range les {
					frac := 1.0
					switch {
					case callerSlow && (le == "0.1" || le == "0.5"):
						frac = 0
					case !callerSlow && le == "0.1":
						frac = 0.9
					}
					add("downstream_duration_seconds_bucket", fxLabels(h.pod, map[string]string{"service": h.svc, "call_slot": h.downstream, "le": le}), ts, n*frac)
				}
			}
		}
		ups := []string{fxPods[fxFD], fxPods[fxEntry], fxPods[fxX]}
		if yUp {
			ups = append(ups, yPod)
		}
		for _, p := range ups {
			s := get("up", fxLabels(p, map[string]string{"namespace": ns}))
			s.vals = append(s.vals, [2]any{ts, "1"})
			scrapes[p] = append(scrapes[p], [2]any{ts, fmt.Sprint(ts - 1)})
		}
	}
	var res []map[string]any
	keys := make([]string, 0, len(scrapes))
	for p := range scrapes {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		res = append(res, map[string]any{"metric": fxLabels(p, map[string]string{"namespace": ns}), "values": scrapes[p]})
	}
	raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
	_ = os.WriteFile(filepath.Join(dir, ScrapeTimestampsFile), raw, 0o600)
	listed := map[string]any{}
	for metric, ss := range series {
		if f.dropMetric[metric] {
			continue
		}
		var out []map[string]any
		for _, s := range ss {
			out = append(out, map[string]any{"metric": s.labels, "values": s.vals})
		}
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": out}})
		_ = os.WriteFile(filepath.Join(dir, metric+".json"), raw, 0o600)
		listed[metric] = map[string]any{"series": len(ss)}
	}
	raw, _ = json.Marshal(map[string]any{"namespace": ns, "start": fxT0, "end": fxT0 + 1000, "step_s": fxStep, "metrics": listed})
	_ = os.WriteFile(filepath.Join(dir, "SUMMARY.json"), raw, 0o600)
}

func check(v Verdict, id string) Check {
	for _, c := range v.Checks {
		if c.ID == id {
			return c
		}
	}

	return Check{ID: id, Status: "ABSENT"}
}

// want asserts the outcome and, when id is set, that check's status.
func want(t *testing.T, v Verdict, outcome, id, status string) {
	t.Helper()
	if v.Outcome != outcome {
		t.Errorf("outcome %s, want %s; reasons %v", v.Outcome, outcome, v.Reasons)
	}
	if id != "" {
		if c := check(v, id); c.Status != status {
			t.Errorf("%s %s (%s), want %s", id, c.Status, c.Detail, status)
		}
	}
	if outcome != OutcomePass && v.Established() {
		t.Error("a non-PASS verdict is established")
	}
}
