package compound

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// C14 release, focused q01c re-review MAJOR-R1 (test-only): isolating
// negative controls on four correct refuse-only lines that no test pinned
// (re-review mutants N03, N08, N10, N12b). No production code changes.

// nocascadeOn is NoCascadeIndex on the fixture world after edit, for X =
// fxX at latencyMs (the inputs Q01C-NOCASCADE and the gate's part (iv) use).
func nocascadeOn(t *testing.T, edit func(w map[string]any, c map[string]string), latencyMs float64) NoCascadeResult {
	t.Helper()
	f := newFixture(t)
	f.editWorld = edit
	dir := f.build()
	e := &evaluation{in: f.inputs(dir)}
	e.topology(filepath.Join(dir, "run"))
	if e.topo == nil {
		t.Fatalf("the fixture world was not read: %+v", e.checks)
	}

	return NoCascadeIndex(e.topo.cfgs, e.topo.trafficEntry, e.topo.asyncProvider, fxX, latencyMs)
}

func hopOf(t *testing.T, r NoCascadeResult, caller, target string) NoCascadeHop {
	t.Helper()
	for _, h := range r.Hops {
		if h.Caller == caller && h.Target == target {
			return h
		}
	}
	t.Fatalf("no hop %s -> %s in %+v (%s)", caller, target, r.Hops, r.Reason)

	return NoCascadeHop{}
}

// fxCallWith is fxCall with an explicit timeout and parallel flag.
func fxCallWith(target string, timeoutMs int, parallel bool) string {
	s := strings.Replace(fxCall(target, true), "timeout_ms: 1000", fmt.Sprintf("timeout_ms: %d", timeoutMs), 1)
	return strings.Replace(s, "parallel: false", fmt.Sprintf("parallel: %t", parallel), 1)
}

// N03: worst + A's added latency exactly equal to the call's timeout is a
// timeout (the runtime deadline fires at the timeout): FAIL, never PASS.
// One millisecond more of timeout is PASS, so the boundary is exactly here.
func TestQ01CNoCascadeEqualityIsTimeout(t *testing.T) {
	const lat = 600.0
	ctl := nocascadeOn(t, nil, lat)
	if ctl.Verdict != StatusPass {
		t.Fatalf("control %s %s", ctl.Verdict, ctl.Reason)
	}
	wc := hopOf(t, ctl, fxEntry, fxX).WorstLatencyMs
	timeout := int(wc + lat)
	if float64(timeout) != wc+lat {
		t.Fatalf("the fixture's worst %v ms + %v ms is not an integer timeout", wc, lat)
	}
	at := func(ms int) func(w map[string]any, c map[string]string) {
		return func(w map[string]any, c map[string]string) {
			c[fxEntry] = fxYAML(fxEntry, "entry", []string{fxCallWith(fxX, ms, false)})
		}
	}
	r := nocascadeOn(t, at(timeout), lat)
	h := hopOf(t, r, fxEntry, fxX)
	if h.WorstLatencyMs+h.AddedLatencyMs != float64(h.TimeoutMs) || h.MarginMs != 0 {
		t.Fatalf("hop %+v: not the equality boundary", h)
	}
	if r.Verdict != StatusFail || !h.TimedOut || r.WorstMarginMs != 0 {
		t.Errorf("worst + added == timeout: %s %+v (%s), want FAIL with the hop timed out", r.Verdict, h, r.Reason)
	}
	if r := nocascadeOn(t, at(timeout+1), lat); r.Verdict != StatusPass {
		t.Errorf("timeout one ms above worst + added: %s (%s), want PASS", r.Verdict, r.Reason)
	}
	// The same boundary through Evaluate: Q01C-NOCASCADE FAIL is REJECT.
	runCases(t, []tcase{
		{name: "X's caller's timeout equals worst + A's latency", fix: func(f *fixture) { f.editWorld = at(timeout) },
			outcome: OutcomeReject, id: "Q01C-NOCASCADE", status: StatusFail},
		{name: "X's caller's timeout one ms above worst + A's latency", fix: func(f *fixture) { f.editWorld = at(timeout + 1) },
			outcome: OutcomePass, id: "Q01C-NOCASCADE", status: StatusPass},
	})
}

// N08: an ancestor whose only path to X is a parallel run still carries A's
// latency (waves x the run's largest added latency). The entry service
// svc-001 reaches X only through a parallel call; its own call to X has a
// generous timeout, so only the front door's route to svc-001 can time out.
// With more than RuntimeParallelCallLimit (16) parallel calls the run takes
// two waves and carries A's latency twice.
func TestQ01CNoCascadeParallelRun(t *testing.T) {
	calls := func(n int) func(w map[string]any, c map[string]string) {
		return func(w map[string]any, c map[string]string) {
			cs := []string{fxCallWith(fxX, 5000, true)}
			for i := 1; i < n; i++ {
				cs = append(cs, fxCallWith("svc-004", 5000, true))
			}
			c[fxEntry] = fxYAML(fxEntry, "entry", cs)
		}
	}
	// One parallel call: the route's worst + A's latency reaches 1000 ms.
	probe := nocascadeOn(t, calls(1), 1)
	wr := hopOf(t, probe, fxFD, fxEntry).WorstLatencyMs
	lat := 1000 - wr + 1
	r := nocascadeOn(t, calls(1), lat)
	route := hopOf(t, r, fxFD, fxEntry)
	if call := hopOf(t, r, fxEntry, fxX); call.TimedOut {
		t.Fatalf("control broken: the call into X itself times out %+v", call)
	}
	if r.Verdict != StatusFail || !route.Route || !route.TimedOut || route.AddedLatencyMs != lat {
		t.Errorf("X reached only through a parallel run: %s route %+v (%s), want FAIL with A's latency %v added on the route", r.Verdict, route, r.Reason, lat)
	}
	if r := nocascadeOn(t, calls(1), lat-2); r.Verdict != StatusPass {
		t.Errorf("one parallel call below the route timeout: %s (%s), want PASS", r.Verdict, r.Reason)
	}

	// 16 parallel calls are one wave, 17 are two: A's latency counts twice.
	w16 := hopOf(t, nocascadeOn(t, calls(16), 1), fxFD, fxEntry).WorstLatencyMs
	w17 := hopOf(t, nocascadeOn(t, calls(17), 1), fxFD, fxEntry).WorstLatencyMs
	if !(w16 < w17) {
		t.Fatalf("the frozen model's worst route latency %v (16 calls) vs %v (17 calls): not two waves", w16, w17)
	}
	lat2 := 0.75 * (1000 - w17) // one wave fits, two waves do not
	one := nocascadeOn(t, calls(16), lat2)
	if h := hopOf(t, one, fxFD, fxEntry); one.Verdict != StatusPass || h.AddedLatencyMs != lat2 {
		t.Errorf("16 parallel calls (one wave) at %v ms: %s route %+v (%s), want PASS with A's latency added once", lat2, one.Verdict, h, one.Reason)
	}
	two := nocascadeOn(t, calls(17), lat2)
	if h := hopOf(t, two, fxFD, fxEntry); two.Verdict != StatusFail || !h.TimedOut || h.AddedLatencyMs != 2*lat2 {
		t.Errorf("17 parallel calls (two waves) at %v ms: %s route %+v (%s), want FAIL with A's latency added twice", lat2, two.Verdict, h, two.Reason)
	}
}

// N10: X configured in the world but without an executable caller (its only
// caller svc-005 is reached by no entry, route or queue) gives no hop into X:
// MISSING, never PASS.
func TestQ01CNoCascadeNoExecutableCallerIsMissing(t *testing.T) {
	r := nocascadeOn(t, func(w map[string]any, c map[string]string) {
		c[fxEntry] = fxYAML(fxEntry, "entry", []string{fxCall("svc-004", true)})
		c["svc-005"] = fxYAML("svc-005", "mid", []string{fxCall(fxX, true)})
	}, 600)
	if r.Verdict != StatusMissing || len(r.Hops) != 0 {
		t.Errorf("X without an executable caller: %s hops %+v (%s), want MISSING with no hop", r.Verdict, r.Hops, r.Reason)
	}
}

// N12b: X reachable from the front door only through a queue (the front
// door routes to svc-004, which publishes to queue-000; svc-005 consumes it
// and calls X synchronously) is not on a synchronous path from the front
// door: Q01C-TOPOLOGY FAIL for exactly that reason, every other clause holds.
func TestQ01CTopologyQueueOnlyPathFromFrontDoor(t *testing.T) {
	const consumer = "svc-005"
	edit := func(w map[string]any, c map[string]string) {
		w["queues"] = []any{map[string]any{"name": "queue-000"}}
		svcs := []any{}
		for _, sv := range w["services"].([]any) {
			sm := sv.(map[string]any)
			switch sm["name"] {
			case fxFD:
				sm["slots"].(map[string]any)["routes"] = []any{map[string]any{"slot": "r0", "targets": []any{fxEntry, "svc-004"}}}
			case fxEntry:
				sm["slots"].(map[string]any)["calls"] = []any{}
			case "svc-004":
				sm["slots"].(map[string]any)["calls"] = []any{map[string]any{"slot": "c0", "target": "queue:queue-000"}}
			}
			svcs = append(svcs, sm)
		}
		svcs = append(svcs, map[string]any{"name": consumer, "role": "worker", "slots": map[string]any{
			"calls": []any{map[string]any{"slot": "c0", "target": fxX}}, "routes": []any{}, "queues": []any{}, "datastores": []any{}}})
		w["services"] = svcs
		c[fxEntry] = fxYAML(fxEntry, "entry", nil)
		c["svc-004"] = strings.Replace(fxYAML("svc-004", "leaf", nil), "      work:\n        cpu_ms:\n            dist: fixed\n            value: 5\n        alloc_kb:\n            dist: fixed\n            value: 8\n",
			"      work:\n        cpu_ms:\n            dist: fixed\n            value: 5\n        alloc_kb:\n            dist: fixed\n            value: 8\n      calls:\n        - target: queue:queue-000\n          kind: async_publish\n          payload_bytes: 128\n", 1)
		c[consumer] = strings.Replace(fxYAML(consumer, "worker", []string{fxCall(fxX, true)}), "consumers: []\n",
			"consumers:\n    - queue: queue-000\n      concurrency: 1\n      work:\n        cpu_ms:\n            dist: fixed\n            value: 1\n        alloc_kb:\n            dist: fixed\n            value: 1\n      on_error:\n        retry: 1\n        dlq: true\n", 1)
	}
	f := newFixture(t)
	f.editWorld = edit
	dir := f.build()
	in := f.inputs(dir)
	in.Dependency.XCallers = []Edge{{consumer, "c0"}}
	e := &evaluation{in: in}
	e.topology(filepath.Join(dir, "run"))
	var c Check
	for _, ch := range e.checks {
		if ch.ID == "Q01C-TOPOLOGY" {
			c = ch
		}
	}
	wantDetail := "X " + fxX + " is not on a synchronous path from the front door " + fxFD
	if c.Status != StatusFail || !strings.Contains(c.Detail, wantDetail) {
		t.Fatalf("X reachable from the front door only through a queue: %s (%s), want FAIL: %s", c.Status, c.Detail, wantDetail)
	}
	if strings.Contains(c.Detail, ";") {
		t.Errorf("not isolating: TOPOLOGY fails for other reasons too: %s", c.Detail)
	}
	// Through Evaluate: REJECT on Q01C-TOPOLOGY.
	runCases(t, []tcase{{name: "X reachable from the front door only through a queue", fix: func(f *fixture) { f.editWorld = edit },
		in: func(in *Inputs) { in.Dependency.XCallers = []Edge{{consumer, "c0"}} }, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail}})
}
