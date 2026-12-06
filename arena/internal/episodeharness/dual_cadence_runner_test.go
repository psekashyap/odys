package episodeharness_test

// DUAL-CADENCE CANDIDATE, E2 at the runner: the same healthy episode on the
// deterministic stepped clock, once on an environment without a Brain plane
// and once on one that read it. Every Factory archive entry (the BrainView,
// the raw observation planes, truth, outcome, meta) must be byte-identical;
// the Brain plane only adds its two entries, which verify against each
// other and carry no privileged value.

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
)

// dcBrainEnv is the harness environment that also read a BRAIN_5S metric
// plane for the observation window.
type dcBrainEnv struct {
	*harnesstest.Environment
	tamper bool
}

func (e dcBrainEnv) BrainPlane5s(w brainview.Window) (brainview.MetricInput, time.Time, bool) {
	from := w.Start.Add(-15 * time.Second)
	attempts := brainview.RawSeries{Labels: map[string]string{"__name__": "downstream_attempts_total", "service": "svc-front",
		"call_slot": "c0", "attempt": "retry", "pod": "svc-front-7d9f"}}
	calls := brainview.RawSeries{Labels: map[string]string{"__name__": "downstream_calls_total", "service": "svc-front",
		"call_slot": "r0", "outcome": "ok"}}
	for i := 0; !from.Add(time.Duration(i) * 5 * time.Second).After(w.End); i++ {
		at := from.Add(time.Duration(i) * 5 * time.Second)
		attempts.Samples = append(attempts.Samples, brainview.RawSample{At: at, Value: strconv.Itoa(i)})
		calls.Samples = append(calls.Samples, brainview.RawSample{At: at, Value: strconv.Itoa(3 * i)})
	}
	if e.tamper {
		from = from.Add(-time.Hour)
	}

	return brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete},
		Series: []brainview.RawSeries{attempts, calls}}, from, true
}

func dcRun(t *testing.T, brain bool, tamper bool) (*rig, episodeharness.Result) {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	r, _ := recordingRigOn(t, clock)
	var env episodeharness.Environment = r.env
	if brain {
		env = dcBrainEnv{Environment: r.env, tamper: tamper}
	}
	runner := episodeharness.Runner{Registry: r.reg, Journal: r.journal, Store: r.store, Env: env, Clock: r.clock, Phases: r.phases}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	sc := e1(t)
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-0dc1", EpisodeSeed: episodeSeed})
	if forced := clock.ForcedSteps(); forced != 0 {
		t.Fatalf("stepped clock forced %d steps; the run is not deterministic", forced)
	}
	clock.Stop()
	archived(t, r, sc, res, err)

	return r, res
}

func TestDCRunnerFactoryArchiveIsUnchangedByTheBrainPlane(t *testing.T) {
	plain, pres := dcRun(t, false, false)
	dual, dres := dcRun(t, true, false)
	if !pres.Window.Start.Equal(dres.Window.Start) || !pres.Window.End.Equal(dres.Window.End) {
		t.Fatalf("windows differ: %+v vs %+v", pres.Window, dres.Window)
	}
	pev, err := plain.store.OpenEvaluator(pres.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	dev, err := dual.store.OpenEvaluator(dres.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]episodestore.ManifestEntry{}
	for _, e := range pev.Manifest().Entries {
		want[e.Path] = e
	}
	added := map[string]bool{}
	for _, e := range dev.Manifest().Entries {
		if w, ok := want[e.Path]; ok {
			if w != e {
				t.Fatalf("Factory archive entry %s differs with a Brain plane:\n%+v\n%+v", e.Path, w, e)
			}
			delete(want, e.Path)

			continue
		}
		added[e.Path] = true
	}
	if len(want) != 0 || len(added) != 2 || !added[episodestore.EntryBrainView5s] || !added[episodestore.EntryObsBrainMetrics5s] {
		t.Fatalf("Factory entries missing %v, added %v", want, added)
	}
	if _, ok := pev.BrainView5sJSON(); ok {
		t.Fatal("an episode without a Brain plane archived one")
	}
	present, err := episodeharness.VerifyBrainView5s(dev)
	if !present || err != nil {
		t.Fatalf("archived Brain plane does not verify: %v", err)
	}
	// The Brain view's logs, traces and Kubernetes planes are the Factory
	// view's own; only the metric plane is the 5 s one.
	var f, b map[string]json.RawMessage
	_ = json.Unmarshal(dev.BrainViewJSON(), &f)
	raw5, _ := dev.BrainView5sJSON()
	_ = json.Unmarshal(raw5, &b)
	for _, k := range []string{"logs", "traces", "kubernetes"} {
		if !bytes.Equal(f[k], b[k]) {
			t.Fatalf("Brain view %s plane differs from the Factory view's", k)
		}
	}
	if bytes.Equal(f["metrics"], b["metrics"]) {
		t.Fatal("the Brain view's metric plane is the Factory one")
	}
	// Leakage (E5): the 5 s view carries no privileged value.
	sc := e1(t)
	_, present, leaked, err := episodeharness.ArchivedBrainView5s(dual.store, sc, dres)
	if !present || err != nil || len(leaked) != 0 {
		t.Fatalf("5 s view leakage scan: present=%v err=%v leaked=%v", present, err, leaked)
	}
}

// A Brain plane that cannot be built (here a pre-roll beyond the bound) is
// simply absent; the Factory episode archives exactly as without one.
func TestDCRunnerUnbuildableBrainPlaneIsOmitted(t *testing.T) {
	dual, res := dcRun(t, true, true)
	ev, err := dual.store.OpenEvaluator(res.EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	if present, err := episodeharness.VerifyBrainView5s(ev); present || err != nil {
		t.Fatalf("an unbuildable Brain plane was archived: present=%v err=%v", present, err)
	}
}
