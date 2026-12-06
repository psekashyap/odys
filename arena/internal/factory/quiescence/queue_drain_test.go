package quiescence

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fxWorldConfig is a sealed service configuration (the shape of the real
// lr-d2-p02 svc-006 worker) whose one consumer has queue slot q0.
func fxWorldConfig(svc string, concurrency int, dlq bool) string {
	return fmt.Sprintf(`service:
    name: %s
    role: worker
    version: v1
    deploy_sha: 970428482ea627741b65b9580209f74c3f7f5b51
server:
    port: 8080
    max_concurrent: 47
endpoints:
    - path: /work
      weight: 100
      work:
        cpu_ms:
            dist: fixed
            value: 4
        alloc_kb:
            dist: fixed
            value: 2
      calls:
        - target: svc-008
          path: /work
          kind: sync
          timeout_ms: 1000
          retries:
            count: 1
            backoff_ms: 10
          parallel: false
          required: true
          payload_bytes: 128
consumers:
    - queue: queue-%s
      concurrency: %d
      continue_path: /work
      work:
        cpu_ms:
            dist: fixed
            value: 4
        alloc_kb:
            dist: fixed
            value: 2
      on_error:
        retry: 1
        dlq: %t
telemetry:
    otel_endpoint_env: OTEL_EXPORTER_OTLP_ENDPOINT
    metric_dialect: canonical
    log_format: json
    sample_ratio: 1
behaviour:
    queue_depth_metric: true
    shed_load_above: 0.85
    graceful_degrade: true
`, svc, strings.TrimPrefix(svc, "svc-"), concurrency, dlq)
}

// writeWorld writes the stage's sealed materialized world with the given
// service configurations (configs/<svc>.yaml).
func writeWorld(t *testing.T, dir, episode string, configs map[string]string) {
	t.Helper()
	files := map[string][]byte{}
	for svc, c := range configs {
		files["configs/"+svc+".yaml"] = []byte(c)
	}
	raw, err := json.Marshal(map[string]any{"EpisodeID": episode, "Namespace": "arena-" + episode, "WorldFiles": files})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "run", "world-artifacts", "worlds", "materialized-0000.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// listExport rewrites the export's SUMMARY.json "metrics" from the metric
// files present (name -> series and samples), as export_prometheus.py
// enumerates the metrics that have series.
func listExport(t *testing.T, dir string) {
	t.Helper()
	sp := filepath.Join(dir, "SUMMARY.json")
	var sum map[string]any
	raw, err := os.ReadFile(sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	ms := map[string]any{}
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, p := range files {
		b := filepath.Base(p)
		if b == "SUMMARY.json" || b == ScrapeTimestampsFile || b == "DERIVED.json" {
			continue
		}
		var doc struct {
			Data struct {
				Result []struct {
					Values []any `json:"values"`
				} `json:"result"`
			} `json:"data"`
		}
		r, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(r, &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Data.Result) == 0 {
			continue // no series: the exporter does not list it
		}
		n := 0
		for _, x := range doc.Data.Result {
			n += len(x.Values)
		}
		ms[strings.TrimSuffix(b, ".json")] = map[string]any{"series": len(doc.Data.Result), "samples": n}
	}
	sum["metrics"] = ms
	out, _ := json.Marshal(sum)
	if err := os.WriteFile(sp, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// C13: contract v3 queue drain (Q01-QUEUE-DRAIN). The fixture's removal is at
// t0+620, the harness recovery window R = [t0+620, t0+660.002] (it starts at
// the removal, as the real TTL harness's does), every export step's sample is
// scraped 1 s before the step, so the step at the removal carries a
// pre-removal scrape (the observation artefact of DAY9-FINAL-BUNDLE-REVIEW
// BLOCKER-1). The baseline queue is empty: the limit is max(2 x 0, 0 + 5) = 5.
// QJ = [t0+640, R end] with drain_seconds 20.

type queueSeries struct {
	svc, pod string
	depth    func(ts float64) float64 // NaN: no sample at ts
}

// queueOpts are the consumption-evidence knobs of a queue stage.
type queueOpts struct {
	// consumed / dead: per-step increase of every queue's
	// queue_consume_duration_seconds_count and queue_dlq_publish_total at
	// step ts (consumed nil: 20 per step; dead nil: no series, and the
	// metric is then absent from the export's SUMMARY.json).
	consumed, dead func(ts float64) float64
	// noConsume: no consume-count series at all.
	noConsume bool
	// deadOnly: dead-letter series only for these services (nil: every
	// queue's).
	deadOnly map[string]bool
	// world: the sealed world's consumer of each queue (default
	// concurrency 1, on_error.dlq true); noWorld writes none.
	concurrency int
	noDLQ       bool
	noWorld     bool
	// unlabelled: the queue series carry no scrape-target labels.
	unlabelled bool
	// scrapeAt: overrides the scrape instant of the target pod at a step.
	scrapeAt map[float64]float64
}

func depthAt(m map[[2]float64]float64, def float64) func(float64) float64 {
	return func(ts float64) float64 {
		for k, v := range m {
			if ts > k[0] && ts <= k[1] {
				return v
			}
		}
		return def
	}
}

// queueStage builds the stage of family (whose target is fxTarget / q0) with
// the given queue series replacing the fixture's.
func queueStage(t *testing.T, family string, f *fixture, qs []queueSeries, o queueOpts) string {
	t.Helper()
	dir := familyBuild(t, f, family)
	ns := "arena-" + fxEpisode
	write := func(metric string, res []map[string]any) {
		raw, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": res}})
		if err := os.WriteFile(filepath.Join(dir, "prometheus-export", metric+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	labels := func(svc, pod string, extra map[string]string) map[string]string {
		l := map[string]string{"service": svc, "queue_slot": "q0", "namespace": ns}
		for k, v := range extra {
			l[k] = v
		}
		if o.unlabelled {
			return l
		}
		return fxTargetLabels(pod, l)
	}
	consumed := o.consumed
	if consumed == nil {
		consumed = func(float64) float64 { return 20 }
	}
	var depth, known, count, dlq []map[string]any
	configs := map[string]string{}
	for _, q := range qs {
		conc := o.concurrency
		if conc == 0 {
			conc = 1
		}
		configs[q.svc] = fxWorldConfig(q.svc, conc, !o.noDLQ)
		var dv, kv, cv, ddv [][2]any
		c, d := 0.0, 0.0
		for ts := t0; ts <= t0+900; ts += 5 {
			if !o.noConsume {
				c += consumed(ts)
				cv = append(cv, [2]any{ts, fmt.Sprint(c)})
			}
			if o.dead != nil && (o.deadOnly == nil || o.deadOnly[q.svc]) {
				d += o.dead(ts)
				ddv = append(ddv, [2]any{ts, fmt.Sprint(d)})
			}
			v := q.depth(ts)
			if math.IsNaN(v) {
				continue
			}
			dv = append(dv, [2]any{ts, fmt.Sprint(v)})
			kv = append(kv, [2]any{ts, "1"})
		}
		depth = append(depth, map[string]any{"metric": labels(q.svc, q.pod, nil), "values": dv})
		known = append(known, map[string]any{"metric": labels(q.svc, q.pod, nil), "values": kv})
		if cv != nil {
			count = append(count, map[string]any{"metric": labels(q.svc, q.pod, nil), "values": cv})
		}
		if ddv != nil {
			dlq = append(dlq, map[string]any{"metric": labels(q.svc, q.pod, map[string]string{"outcome": "success"}), "values": ddv})
		}
	}
	write("queue_depth", depth)
	write("queue_depth_known", known)
	if count != nil {
		write("queue_consume_duration_seconds_count", count)
	}
	if dlq != nil {
		write("queue_dlq_publish_total", dlq)
	}
	if !o.noWorld {
		writeWorld(t, dir, fxEpisode, configs)
	}
	if len(o.scrapeAt) > 0 {
		editJSON(t, filepath.Join(dir, "prometheus-export", ScrapeTimestampsFile), func(m map[string]any) {
			for _, r := range m["data"].(map[string]any)["result"].([]any) {
				rm := r.(map[string]any)
				if rm["metric"].(map[string]any)["pod"] != fxPodTarget {
					continue
				}
				for _, pv := range rm["values"].([]any) {
					p := pv.([]any)
					if at, ok := o.scrapeAt[p[0].(float64)]; ok {
						p[1] = fmt.Sprint(at)
					}
				}
			}
		})
	}
	listExport(t, filepath.Join(dir, "prometheus-export"))

	return dir
}

// queueCase is the queue family's base fixture: the effect backlog 40 in
// (applied+15, removal], recovery R = [removal, removal + 40.002].
func queueCase() *fixture {
	f := newFixture()
	f.errorRPS, f.queueEffect = 0, 0
	f.recStart, f.recEnd = f.cleared, f.cleared+40.002
	return f
}

// drain is the P1 timeline: 40 through the removal step, 30 at +5 s, then 0.
func drain(f *fixture) func(float64) float64 {
	return depthAt(map[[2]float64]float64{{f.applied + 15, f.cleared}: 40, {f.cleared, f.cleared + 5}: 30}, 0)
}

var queueFamilies = []string{"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN"}

// queueTol is the v3 record (require_consumption true, the only value
// Validate accepts).
func queueTol() Tolerances { return v3Tolerances() }

// P1: a monotone drain within the allowance PASSes under v3 (both queue
// clauses, with their markers), and the same stage REJECTs under v1 and v2
// with v2's unchanged details.
func TestQ01V3QueueDrainPasses(t *testing.T) {
	for _, family := range queueFamilies {
		t.Run(family, func(t *testing.T) {
			f := queueCase()
			dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}}, queueOpts{})
			v := Evaluate(v3Input(dir, family, queueTol()))
			want(t, v, OutcomePass, "Q01-QUEUE-DRAIN", StatusPass)
			pr := check(v, "Q01-POST-RECOVERY")
			if pr.Status != StatusPass || pr.Detail != QueueDrainPassDetail || pr.Values["queue_depth_max"] != 40 || pr.Values["queue_depth_max_drained"] != 0 {
				t.Fatalf("POST-RECOVERY %+v", pr)
			}
			fr := check(v, "Q01-FAMILY-RECOVERY")
			if fr.Status != StatusPass || fr.Values[MetricSlotQueueDepthGrowth] != 40 || fr.Values[MetricSlotQueueDepthGrowth+"_drained"] != 0 {
				t.Fatalf("FAMILY-RECOVERY %+v", fr)
			}
			qd := check(v, "Q01-QUEUE-DRAIN").Values
			if qd["limit"] != 5 || qd["qj_offset_s"] != 20 || qd["max_post_removal_in_drain_interval"] != 30 {
				t.Fatalf("QUEUE-DRAIN values %v", qd)
			}
			// Exactly one Q01-QUEUE-DRAIN check, before the clauses it serves.
			n := 0
			for _, c := range v.Checks {
				if c.ID == "Q01-QUEUE-DRAIN" {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%d Q01-QUEUE-DRAIN checks", n)
			}
			for _, tol := range []Tolerances{tolerances(), v2Tolerances(20)} {
				v := Evaluate(v3Input(dir, family, tol))
				want(t, v, OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
				want(t, v, OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
				if d := check(v, "Q01-POST-RECOVERY").Detail; d != "queue depth max 40 > 5.0" {
					t.Fatalf("%s detail %q", tol.Contract, d)
				}
				if check(v, "Q01-QUEUE-DRAIN").Status != "ABSENT" {
					t.Fatalf("%s judged Q01-QUEUE-DRAIN", tol.Contract)
				}
			}
			// A v3 record without queue_drain is v2 for queues.
			a := v3Tolerances()
			a.QueueDrain = nil
			want(t, Evaluate(v3Input(dir, family, a)), OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
		})
	}
}

// The rule is generic: an upstream cascade (F09-type) whose backlog lands on
// another service's queue drains the same way.
func TestQ01V3QueueDrainCascade(t *testing.T) {
	f := queueCase()
	f.slow = []slowSpan{{svc: "ds", from: f.applied, to: f.cleared, le: "1"}}
	cascade := depthAt(map[[2]float64]float64{{f.applied + 30, f.cleared}: 80, {f.cleared, f.cleared + 5}: 74, {f.cleared + 5, f.cleared + 10}: 31}, 0)
	qs := []queueSeries{{fxTarget, fxPodTarget, func(float64) float64 { return 0 }}, {"svc-000", fxPod000, cascade}}
	dir := queueStage(t, "F-MINIO-LATENCY", f, qs, queueOpts{})
	v := Evaluate(v3Input(dir, "F-MINIO-LATENCY", queueTol()))
	if c := check(v, "Q01-POST-RECOVERY"); c.Status != StatusPass || c.Detail != QueueDrainPassDetail {
		t.Fatalf("%+v", c)
	}
	want(t, Evaluate(v3Input(dir, "F-MINIO-LATENCY", v2Tolerances(20))), OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
}

// Every non-drain is REJECTed (never PASS, never only INCONCLUSIVE): the v2
// FAIL stands whenever Q01-QUEUE-DRAIN is FAIL or MISSING or the bound still
// fails over QJ.
func TestQ01V3QueueNegatives(t *testing.T) {
	f := queueCase()
	r, a := f.cleared, f.applied
	eff := [2]float64{a + 15, r}
	type tc struct {
		qs      []queueSeries
		o       queueOpts
		drain   string // required Q01-QUEUE-DRAIN status ("" any)
		detail  string // required substring of its detail
		post    string // required Q01-POST-RECOVERY status
		tol     func(*Tolerances)
		edit    func(t *testing.T, dir string)
		outcome string // default REJECT
	}
	one := func(m map[[2]float64]float64) []queueSeries {
		m[eff] = 40
		return []queueSeries{{fxTarget, fxPodTarget, depthAt(m, 0)}}
	}
	// rising: 40 in the effect, 45 at the removal step, then after.
	rising := func(after float64) []queueSeries {
		return []queueSeries{{fxTarget, fxPodTarget, depthAt(map[[2]float64]float64{{a + 15, r - 5}: 40, {r - 5, r}: 45, {r, r + 5}: after}, 0)}}
	}
	cases := map[string]tc{
		// The proof holds vacuously but nothing drained to the bound: the
		// check is NOT_APPLICABLE, never PASS (review MINOR-2).
		"N1 backlog over all of R": {qs: one(map[[2]float64]float64{{r, r + 41}: 40}), drain: StatusNotApplicable, post: StatusFail},
		"N2 monotone but too slow": {qs: one(map[[2]float64]float64{{r, r + 5}: 35, {r + 5, r + 10}: 30, {r + 10, r + 15}: 25, {r + 15, r + 20}: 20,
			{r + 20, r + 25}: 15, {r + 25, r + 41}: 10}), drain: StatusNotApplicable, post: StatusFail},
		"N3 relapse in the drain interval": {qs: one(map[[2]float64]float64{{r, r + 5}: 10, {r + 5, r + 10}: 35}),
			drain: StatusFail, detail: "rose to 35 from 10", post: StatusFail},
		"N4 post-removal surge from below the limit": {qs: one(map[[2]float64]float64{{r, r + 5}: 0, {r + 5, r + 10}: 30}),
			drain: StatusFail, detail: "rose to 30 from 0", post: StatusFail},
		"N5 queue series without scrape-target labels": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), o: queueOpts{unlabelled: true},
			drain: StatusMissing, detail: "no scrape timestamps", post: StatusFail},
		"N6 no pre-removal reference": {qs: []queueSeries{
			{fxTarget, fxPodTarget, func(ts float64) float64 {
				if ts <= r {
					return math.NaN()
				}
				return depthAt(map[[2]float64]float64{{r, r + 5}: 30}, 0)(ts)
			}},
			{"svc-000", fxPod000, func(ts float64) float64 { return 0 }}},
			drain: StatusMissing, detail: "no pre-removal reference", post: StatusFail},
		"N7 a queue does not cover QJ": {qs: []queueSeries{
			{fxTarget, fxPodTarget, func(ts float64) float64 {
				if ts > r+21 && ts < r+40 {
					return math.NaN()
				}
				return depthAt(map[[2]float64]float64{eff: 40, {r, r + 5}: 30}, 0)(ts)
			}},
			{"svc-000", fxPod000, func(ts float64) float64 { return 0 }}},
			drain: StatusMissing, detail: "QJ", post: StatusFail},
		"N7b a gap across the drain interval": {qs: []queueSeries{
			{fxTarget, fxPodTarget, func(ts float64) float64 {
				if ts > r && ts < r+19 {
					return math.NaN()
				}
				return depthAt(map[[2]float64]float64{eff: 40}, 0)(ts)
			}},
			{"svc-000", fxPod000, func(ts float64) float64 { return 0 }}},
			drain: StatusMissing, detail: "does not cover the drain interval", post: StatusFail},
		"N7c a drain step without a valid scrape instant": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), o: queueOpts{scrapeAt: map[float64]float64{r + 5: r + 7}},
			drain: StatusMissing, detail: "no valid scrape instant", post: StatusFail},
		"N8 a target down inside the drain interval": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), drain: StatusPass, post: StatusFail,
			edit: func(t *testing.T, dir string) {
				editJSON(t, filepath.Join(dir, "prometheus-export", "up.json"), func(m map[string]any) {
					for _, x := range m["data"].(map[string]any)["result"].([]any) {
						xm := x.(map[string]any)
						if xm["metric"].(map[string]any)["pod"] != fxPod000 {
							continue
						}
						for _, pv := range xm["values"].([]any) {
							if pv.([]any)[0].(float64) == r+5 {
								pv.([]any)[1] = "0"
							}
						}
					}
				})
			}},
		"N10 a rise scraped within the skew before the removal": {qs: rising(30),
			o: queueOpts{scrapeAt: map[float64]float64{r: r - 0.5}}, drain: StatusFail, detail: "rose to 45 from 40", post: StatusFail},
		// No in-flight tail is exempted: a rise scraped right after the
		// removal (the faulted message still being handled) is judged.
		"N10b a rise scraped right after the removal": {qs: one(map[[2]float64]float64{{r, r + 5}: 45}), o: queueOpts{scrapeAt: map[float64]float64{r + 5: r + 0.5}},
			drain: StatusFail, detail: "rose to 45 from 40", post: StatusFail},
		"D5 drained by loss (too few consumed)": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}),
			o:     queueOpts{consumed: func(ts float64) float64 { return 2 }},
			drain: StatusFail, detail: "not a drain by consumption", post: StatusFail},
		"D5 drained by dead-lettering": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}),
			o:     queueOpts{consumed: func(ts float64) float64 { return 20 }, dead: func(ts float64) float64 { return 15 }},
			drain: StatusFail, detail: "dead-lettered", post: StatusFail},
		"D5 no consumption evidence": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), o: queueOpts{noConsume: true},
			drain: StatusMissing, detail: "no consumption evidence", post: StatusFail},
		"D5 consumption series reset": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}),
			o: queueOpts{consumed: func(ts float64) float64 {
				if ts == r+10 {
					return -1000
				}
				return 20
			}}, drain: StatusMissing, detail: "counter reset", post: StatusFail},
		// D6 (review MAJOR-2): dead-lettering bounded by the consumer's
		// concurrency over [reference step, R end].
		"D6 two dead letters with concurrency 1": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}),
			o: queueOpts{dead: func(ts float64) float64 {
				if ts == r+5 || ts == r+30 {
					return 1
				}
				return 0
			}}, drain: StatusFail, detail: "more than its consumer's concurrency 1", post: StatusFail},
		"D6 dead letters after QJ start count (through the R end)": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}),
			o: queueOpts{dead: func(ts float64) float64 {
				if ts == r+15 || ts == r+40 {
					return 1
				}
				return 0
			}}, drain: StatusFail, detail: "dead-lettered 2 messages", post: StatusFail},
		// D7 (review MINOR-6): the sealed world's consumers must dead-letter.
		"D7 a consumer without a DLQ": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), o: queueOpts{noDLQ: true},
			drain: StatusMissing, detail: "on_error.dlq false", post: StatusFail},
		"D7 no sealed world": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), o: queueOpts{noWorld: true},
			drain: StatusMissing, detail: "0 sealed materialized worlds", post: StatusFail},
		"D7 a world of another episode": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), drain: StatusMissing, detail: "is of episode", post: StatusFail,
			edit: func(t *testing.T, dir string) {
				writeWorld(t, dir, "ep-ffffffffffffffffffff", map[string]string{fxTarget: fxWorldConfig(fxTarget, 1, true)})
			}},
		"D7 an unreadable world configuration": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), drain: StatusMissing, detail: "sealed world configs/", post: StatusFail,
			edit: func(t *testing.T, dir string) {
				writeWorld(t, dir, fxEpisode, map[string]string{fxTarget: fxWorldConfig(fxTarget, 1, true) + "unknown_field: 1\n"})
			}},
		"D7 no consumer of the drained queue in the world": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), drain: StatusMissing, detail: "has no consumer", post: StatusFail,
			edit: func(t *testing.T, dir string) {
				writeWorld(t, dir, fxEpisode, map[string]string{"svc-000": fxWorldConfig("svc-000", 1, true)})
			}},
		// v2's own recovery-window proof is MISSING first: INCONCLUSIVE,
		// as under v2 (never PASS).
		"no scrape timestamps at all": {qs: one(map[[2]float64]float64{{r, r + 5}: 30}), outcome: OutcomeInconclusive, post: StatusMissing,
			edit: func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "prometheus-export", ScrapeTimestampsFile)); err != nil {
					t.Fatal(err)
				}
			}},
		"a shorter pre-registered allowance (10 s) still sees the slow tail": {qs: one(map[[2]float64]float64{{r, r + 5}: 30, {r + 5, r + 12}: 20}),
			tol: func(x *Tolerances) { x.QueueDrain.DrainSeconds = 10 }, drain: StatusNotApplicable, post: StatusFail},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for _, family := range queueFamilies {
				f := queueCase()
				dir := queueStage(t, family, f, c.qs, c.o)
				if c.edit != nil {
					c.edit(t, dir)
				}
				tol := queueTol()
				if c.tol != nil {
					c.tol(&tol)
				}
				v := Evaluate(v3Input(dir, family, tol))
				wantOutcome := OutcomeReject
				if c.outcome != "" {
					wantOutcome = c.outcome
				}
				if v.Outcome != wantOutcome {
					raw, _ := json.MarshalIndent(v, "", " ")
					t.Fatalf("%s: outcome %s (want %s):\n%s", family, v.Outcome, wantOutcome, raw)
				}
				qd := check(v, "Q01-QUEUE-DRAIN")
				if c.drain != "" && qd.Status != c.drain {
					t.Fatalf("%s: Q01-QUEUE-DRAIN %s %q (want %s)", family, qd.Status, qd.Detail, c.drain)
				}
				if c.detail != "" && !strings.Contains(qd.Detail, c.detail) {
					t.Fatalf("%s: Q01-QUEUE-DRAIN detail %q lacks %q", family, qd.Detail, c.detail)
				}
				if c.post != "" && check(v, "Q01-POST-RECOVERY").Status != c.post {
					t.Fatalf("%s: POST-RECOVERY %+v", family, check(v, "Q01-POST-RECOVERY"))
				}
			}
		})
	}
}

// D5 admits a drain by consumption: the excess above the limit was
// consumed (net of dead-letter publications) before QJ, and D6 admits the
// one message in handling at the removal being dead-lettered (concurrency 1).
func TestQ01V3QueueDrainByConsumption(t *testing.T) {
	f := queueCase()
	o := queueOpts{consumed: func(ts float64) float64 { return 20 }, dead: func(ts float64) float64 {
		if ts == f.cleared+5 {
			return 1
		}
		return 0
	}}
	for _, family := range queueFamilies {
		dir := queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}}, o)
		v := Evaluate(v3Input(dir, family, queueTol()))
		want(t, v, OutcomePass, "Q01-QUEUE-DRAIN", StatusPass)
		// 4 steps of 20 consumed and 1 dead-lettered after the reference
		// step: 79 against the excess 40 - 5 = 35; 1 dead letter against the
		// concurrency 1.
		qd := check(v, "Q01-QUEUE-DRAIN").Values
		if qd["consumption_margin_min"] != 44 || qd["dead_letter_margin_min"] != 0 {
			t.Fatalf("%s: values %v", family, qd)
		}
		// A higher consumer concurrency (sealed world) admits more in-flight
		// dead letters, never fewer.
		o2 := o
		o2.concurrency, o2.dead = 2, func(ts float64) float64 {
			if ts == f.cleared+5 || ts == f.cleared+10 {
				return 1
			}
			return 0
		}
		v = Evaluate(v3Input(queueStage(t, family, f, []queueSeries{{fxTarget, fxPodTarget, drain(f)}}, o2), family, queueTol()))
		want(t, v, OutcomePass, "Q01-QUEUE-DRAIN", StatusPass)
	}
}

// An anchored F01 recovery starts 73 s after the removal: QJ = R and the
// drain interval is empty, so the queue rule can never relax an anchored
// stage's gauges.
func TestQ01V3AnchoredRecoveryHasNoDrainInterval(t *testing.T) {
	f := def033()
	f.queueRecovery = 30
	v := Evaluate(v3Input(def033Build(t, f, nil), f01, v3Tolerances()))
	want(t, v, OutcomeReject, "Q01-POST-RECOVERY", StatusFail)
	qd := check(v, "Q01-QUEUE-DRAIN")
	if qd.Status != StatusNotApplicable || math.Abs(qd.Values["qj_offset_s"]-73) > 0.01 || qd.Values["qj_s"] != check(v, "Q01-WINDOWS").Values["recovery_s"] {
		t.Fatalf("QUEUE-DRAIN %+v", qd)
	}
}
