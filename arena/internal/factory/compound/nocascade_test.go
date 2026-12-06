package compound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// C14 integration (contract review MAJOR-1 (iii)): Q01C-NOCASCADE.

func TestQ01CNoCascade(t *testing.T) {
	// P: the fixture world's hops into X (front-door route, svc-001 -> X)
	// keep worst + 600 ms below their 1000 ms timeouts.
	f := newFixture(t)
	v := Evaluate(f.inputs(f.build()))
	if c := check(v, "Q01C-NOCASCADE"); c.Status != StatusPass || c.Values["upstream_hops_checked"] < 2 {
		t.Fatalf("NOCASCADE %s %v (%s)", c.Status, c.Values, c.Detail)
	}
	runCases(t, []tcase{
		{name: "A's latency alone reaches the front door's route timeout", in: func(in *Inputs) { in.A.Params["latency_ms"] = 980 },
			outcome: OutcomeReject, id: "Q01C-NOCASCADE", status: StatusFail},
		{name: "X's caller times out its call to X under A alone", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				c[fxEntry] = fxYAML(fxEntry, "entry", []string{strings.Replace(fxCall(fxX, true), "timeout_ms: 1000", "timeout_ms: 610", 1)})
			}
		}, outcome: OutcomeReject, id: "Q01C-NOCASCADE", status: StatusFail},
		{name: "a hop below X (X -> Y) is not upstream: a tight X->Y timeout is not judged here", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				c[fxX] = fxYAML(fxX, "mid", []string{strings.Replace(fxCall(fxY, true), "timeout_ms: 1000", "timeout_ms: 400", 1)})
			}
		}, outcome: OutcomePass, id: "Q01C-NOCASCADE", status: StatusPass},
		{name: "an ancestor executing X twice on its worst branch: a single addition fits, the worst branch does not", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				c[fxEntry] = fxYAML(fxEntry, "entry", []string{fxCall(fxX, true), fxCall(fxX, true)})
			}
		}, in: func(in *Inputs) { in.A.Params["latency_ms"] = 490 }, outcome: OutcomeReject, id: "Q01C-NOCASCADE", status: StatusFail},
		{name: "no traffic entry in the sealed world", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) { delete(w, "traffic") }
		}, outcome: OutcomeInconclusive, id: "Q01C-NOCASCADE", status: StatusMissing},
	})
}

// The sealed F02 E2 stages of lr-case-p22 (X svc-011) and lr-case-p24 (X
// svc-016), both at 600 ms, are exactly the worlds in which A alone failed
// upstream calls (contract REPORT R1, review MAJOR-1): the static index
// refuses both. And on every sealed episode world the model q01c evaluates
// from the sealed configurations equals the frozen generator's own
// EvaluateWorldRequestAmplification of the sealed world spec (the model the
// C14 lr-plan reports to the pre-seed gate), so the two never disagree.
func TestQ01CNoCascadeSealedWorlds(t *testing.T) {
	roots := os.Getenv("Q01C_ROOTS")
	if roots == "" {
		roots = "/roots"
	}
	if _, err := os.Stat(roots); err != nil {
		releaseSkip(t, "the sealed roots are not mounted (%v)", err)
	}
	worlds, _ := filepath.Glob(filepath.Join(roots, "*", "episodes", "P*", "run", "world-artifacts", "worlds", "*.json"))
	sort.Strings(worlds)
	if len(worlds) < 20 {
		t.Fatalf("%d sealed episode worlds", len(worlds))
	}
	for _, p := range worlds {
		var wb struct {
			WorldFiles map[string][]byte `json:"WorldFiles"`
		}
		raw, err := os.ReadFile(p)
		if err != nil || json.Unmarshal(raw, &wb) != nil {
			t.Fatalf("%s: %v", p, err)
		}
		var spec worldgen.WorldSpec
		if err := json.Unmarshal(wb.WorldFiles["world.json"], &spec); err != nil {
			t.Fatalf("%s world.json: %v", p, err)
		}
		want, err := worldgen.EvaluateWorldRequestAmplification(spec)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		top := sealedTopology(t, wb.WorldFiles)
		got, err := worldgen.EvaluateRequestAmplification(top.cfgs, top.trafficEntry, worldgen.RuntimeOverheadForProvider(top.asyncProvider))
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !reflect.DeepEqual(got.Calls, want.Calls) || !reflect.DeepEqual(got.HTTPWorstLatencyMs, want.HTTPWorstLatencyMs) {
			t.Errorf("%s: the model from the sealed configs differs from the world spec's", p)
		}
	}
	for _, c := range []struct{ root, x string }{{"lr-case-p22", "svc-011"}, {"lr-case-p24", "svc-016"}} {
		ws, _ := filepath.Glob(filepath.Join(roots, c.root, "episodes", "P000002", "run", "world-artifacts", "worlds", "*.json"))
		if len(ws) != 1 {
			t.Fatalf("%s: %d worlds", c.root, len(ws))
		}
		var wb struct {
			WorldFiles map[string][]byte `json:"WorldFiles"`
		}
		raw, _ := os.ReadFile(ws[0])
		_ = json.Unmarshal(raw, &wb)
		top := sealedTopology(t, wb.WorldFiles)
		top.x = c.x
		e := &evaluation{in: Inputs{A: Root{TargetService: c.x, Params: map[string]float64{"latency_ms": 600}}}, topo: top}
		e.noCascade()
		r := NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, c.x, 600)
		single := NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, c.x, 200)
		if single.Verdict != StatusPass {
			t.Errorf("%s X %s at 200 ms: %s %s (the gate's cascade model passes it)", c.root, c.x, single.Verdict, single.Reason)
		}
		for _, h := range r.Hops {
			if h.Target == c.x && h.AddedLatencyMs != 600 || h.AddedLatencyMs < 600 {
				t.Errorf("%s hop %+v: the added latency is at least A's latency, exactly it into X", c.root, h)
			}
		}
		if len(e.checks) != 1 || e.checks[0].Status != StatusFail {
			t.Errorf("%s X %s at 600 ms: NOCASCADE %+v, want FAIL (A alone failed upstream calls there)", c.root, c.x, e.checks)
		} else {
			t.Logf("%s X %s: %s", c.root, c.x, e.checks[0].Detail)
		}
	}
}

// sealedTopology is the part of Q01C-TOPOLOGY's world read NOCASCADE uses,
// on a sealed world's files.
func sealedTopology(t *testing.T, files map[string][]byte) *topology {
	t.Helper()
	dir := t.TempDir()
	f := newFixture(t)
	f.put(dir, "run/world-artifacts/worlds/materialized-"+strings.Repeat("d", 64)+".json",
		map[string]any{"EpisodeID": fxEpisode, "Namespace": "arena-" + fxEpisode, "WorldFiles": files})
	var w struct {
		Services []struct {
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"services"`
	}
	_ = json.Unmarshal(files["world.json"], &w)
	var x, y string
	for _, s := range w.Services {
		if s.Role != "front_door" {
			if x == "" {
				x = s.Name
			} else if y == "" {
				y = s.Name
			}
		}
	}
	e := &evaluation{in: Inputs{EpisodeID: fxEpisode, A: Root{TargetService: x}, B: Root{TargetService: y}}}
	e.topology(filepath.Join(dir, "run"))
	if e.topo == nil {
		t.Fatalf("the sealed world was not read: %+v", e.checks)
	}

	return e.topo
}

// NoCascadeIndex fails closed: no positive latency, no entry, an unknown X
// or a cyclic call graph is MISSING, never PASS.
func TestQ01CNoCascadeIndexFailClosed(t *testing.T) {
	f := newFixture(t)
	dir := f.build()
	e := &evaluation{in: f.inputs(dir)}
	e.topology(filepath.Join(dir, "run"))
	top := e.topo
	if r := NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, fxX, 600); r.Verdict != StatusPass {
		t.Fatalf("control %s %s", r.Verdict, r.Reason)
	}
	for name, r := range map[string]NoCascadeResult{
		"zero latency":     NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, fxX, 0),
		"negative latency": NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, fxX, -5),
		"no entries":       NoCascadeIndex(top.cfgs, nil, top.asyncProvider, fxX, 600),
		"unknown X":        NoCascadeIndex(top.cfgs, top.trafficEntry, top.asyncProvider, "svc-099", 600),
		"no configs":       NoCascadeIndex(nil, top.trafficEntry, top.asyncProvider, fxX, 600),
	} {
		if r.Verdict != StatusMissing {
			t.Errorf("%s: %s %s, want MISSING", name, r.Verdict, r.Reason)
		}
	}
}
