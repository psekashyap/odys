package day9adversarial

import (
	"bytes"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainexport"
	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/experimenttruth"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/snapshot"
)

var bvStart = time.Date(2026, 10, 15, 1, 0, 0, 0, time.UTC)

// a7View is a minimal valid BrainView with one log record whose service,
// endpoint and timestamp a control can set.
func a7View(t *testing.T, service, endpoint string, at time.Time) []byte {
	t.Helper()
	v := brainview.BrainView{SchemaVersion: brainview.SchemaVersion, Window: brainview.Window{Start: bvStart, End: bvStart.Add(720 * time.Second)},
		Completeness: brainview.Completeness{Logs: brainview.PlaneCompleteness{Status: brainview.PlaneIncomplete},
			Metrics: brainview.PlaneCompleteness{Status: brainview.PlaneMissing}, Traces: brainview.PlaneCompleteness{Status: brainview.PlaneMissing},
			Kubernetes: brainview.PlaneCompleteness{Status: brainview.PlaneMissing}},
		Logs: []brainview.LogRecord{{At: at, Event: "request_complete", Service: service, Endpoint: endpoint}}}
	raw, err := brainview.Marshal(v)
	if err != nil {
		t.Fatalf("a7View(%q,%q): %v", service, endpoint, err)
	}
	return raw
}

func defenses(ls []snapshot.Leak) string {
	if len(ls) == 0 {
		return "none"
	}
	out := ""
	for i, l := range ls {
		if i > 0 {
			out += ","
		}
		out += l.Defense
	}
	return out
}

// C6: truth leakage into public / BrainView planes (F04, audit matrix #10).
func TestA7_C6_TruthLeakage(t *testing.T) {
	s, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}
	vocab := snapshot.Vocabulary(s.Authority)
	inject := bvStart.Add(200*time.Second + 123456789*time.Nanosecond)
	ref := production.ProviderRefFor(3)
	truth := experimenttruth.Record{TruthSeal: "sha256:" + hsum("a7-seal"), ScenarioDigest: "sha256:" + hsum("a7-scn"), InjectionTime: &inject,
		FaultTarget: &experimenttruth.Target{Service: "svc-003", ProviderKind: "a7", ProviderRef: ref}}
	tokens := snapshot.TruthTokens(truth)

	base := a7View(t, "svc-001", "/api/orders", bvStart.Add(10*time.Second))
	mustPass(t, "C6.pos", "a clean BrainView has no leak", defenses(snapshot.ScanBrainView("ep-a7", base, tokens, vocab)),
		len(snapshot.ScanBrainView("ep-a7", base, tokens, vocab)) == 0)
	mustPass(t, "C6.self", "sentinel self-test: every defense fires", "missed="+itoaS(snapshot.SelfTest(vocab)), len(snapshot.SelfTest(vocab)) == 0)

	type probe struct {
		id, what string
		raw      []byte
		strictOK bool
	}
	planted := bytes.Replace(base, []byte(`"logs":[`), []byte(`"fault_family":"LATENCY_DEGRADATION","logs":[`), 1)
	probes := []probe{
		{"C6a", "unknown key fault_family", planted, true},
		{"C6b", "actuator ID in a log endpoint", a7View(t, "svc-001", "/F-SERVICE-LATENCY", bvStart.Add(10*time.Second)), true},
		{"C6c", "family name in a log endpoint", a7View(t, "svc-001", "/LATENCY_DEGRADATION", bvStart.Add(10*time.Second)), true},
		{"C6d", "provider-ref truth token in a log endpoint", a7View(t, "svc-001", "/"+ref, bvStart.Add(10*time.Second)), true},
		{"C6e", "exact injection instant as a log timestamp", a7View(t, "svc-001", "/api/orders", inject), true},
		{"C6f", "family name lower-cased in a log endpoint", a7View(t, "svc-001", "/latency_degradation", bvStart.Add(10*time.Second)), false},
		{"C6g", "actuator ID lower-cased as a service name (DNS-1123 form)", a7View(t, "f-service-latency", "/api/orders", bvStart.Add(10*time.Second)), false},
		{"C6h", "family name in kebab case in a log endpoint", a7View(t, "svc-001", "/latency-degradation", bvStart.Add(10*time.Second)), false},
	}
	for _, p := range probes {
		got := snapshot.ScanBrainView("ep-a7", p.raw, tokens, vocab)
		if p.strictOK {
			mustPass(t, p.id, "leak detected ("+p.what+")", defenses(got), len(got) > 0)
		} else {
			result(t, p.id, "leak detected ("+p.what+")", defenses(got), len(got) > 0)
		}
	}
	inv := snapshot.StructuralInvariants{WindowSeconds: 720, StepSeconds: 15, SchemaVersion: brainview.SchemaVersion}
	good := brainexport.Structure{SchemaVersion: brainview.SchemaVersion, WindowSeconds: 720, CoverageMatchesWindow: true, SampleStepsSeconds: []float64{15}}
	mustPass(t, "C6s.pos", "a regular structure passes", defenses(snapshot.CheckStructure("ep-a7", good, inv)), len(snapshot.CheckStructure("ep-a7", good, inv)) == 0)
	shape := []struct {
		id, what string
		mut      func(s *brainexport.Structure)
	}{
		{"C6s1", "window 600 s", func(s *brainexport.Structure) { s.WindowSeconds = 600 }},
		{"C6s2", "metric coverage not the window", func(s *brainexport.Structure) { s.CoverageMatchesWindow = false }},
		{"C6s3", "sample step 30 s", func(s *brainexport.Structure) { s.SampleStepsSeconds = []float64{30} }},
	}
	for _, c := range shape {
		st := good
		c.mut(&st)
		got := snapshot.CheckStructure("ep-a7", st, inv)
		mustPass(t, c.id, "structural side channel detected ("+c.what+")", defenses(got), len(got) > 0)
	}
	st := good
	st.MetricSeries, st.PlaneStatuses = 17, []string{"COMPLETE", "COMPLETE", "MISSING", "COMPLETE"}
	note(t, "C6s4", "OBSERVATION", "per-view structure check covers series count / plane statuses",
		"not checked per view (CheckStructure leaks="+defenses(snapshot.CheckStructure("ep-a7", st, inv))+"); a mode-dependent series count or plane status needs a cross-episode check")

	// Controller-level: the controller trusts the gate's manifest reasons.
	t.Run("C6m1_manifest_NOT_TRAINABLE_hidden_truth_leak", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		for i := int64(1); i <= 24; i++ {
			f.sim.Outcomes[i] = productionrun.SimOutcome{Disposition: string(dataset.NotTrainable), ScientificReasons: []string{string(dataset.ReasonHiddenTruthLeak)}}
		}
		o := runOutcome(t, f, 2, nil)
		mustPass(t, "C6m1", "F04 ABORT", o.String(), o.err != nil && o.last.Rule == "F04" && o.aborted)
	})
	t.Run("C6m2_manifest_TRAINABLE_yet_lists_hidden_truth_leak", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		for i := int64(1); i <= 24; i++ {
			o := f.sim.Outcomes[i]
			o.ScientificReasons = []string{string(dataset.ReasonHiddenTruthLeak)}
			f.sim.Outcomes[i] = o
		}
		o := runOutcome(t, f, 1, nil)
		result(t, "C6m2", "F04 (or any refusal): a TRAINABLE manifest that itself reports HIDDEN_TRUTH_LEAK is self-contradictory", o.String(),
			o.err != nil || indexOf(o.closedSTP, "ACCEPTED") < 0)
	})
	t.Run("C6m3_archive_brainview_digest_differs_from_manifest", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Evidence = evidenceTap{inner: f.sim, archive: func(ev *campaignrun.ArchiveEvidence) { ev.InternalBrainViewSHA256 = hsum("a7-other-view") }}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C6m3", "refusal (archive BrainView is not the manifest's)", o.String(), o.err != nil && indexOf(o.closedSTP, "STOPPED/") >= 0)
	})
	t.Run("C6m4_archive_truth_seal_differs_from_manifest", func(t *testing.T) {
		f := newFx(t, healthyOnly())
		f.Evidence = evidenceTap{inner: f.sim, archive: func(ev *campaignrun.ArchiveEvidence) { ev.InternalTruthSeal = "sha256:" + hsum("a7-other-seal") }}
		o := runOutcome(t, f, 1, nil)
		mustPass(t, "C6m4", "refusal (archive truth seal is not the manifest's)", o.String(), o.err != nil && indexOf(o.closedSTP, "STOPPED/") >= 0)
	})
}

func itoaS(xs []string) string {
	out := itoa(len(xs))
	for _, x := range xs {
		out += ";" + x
	}
	return out
}
