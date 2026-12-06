package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// r1Archived runs one real healthy episode over the fake world under a
// (possibly reduced) required-telemetry policy and a fake environment
// configured by env, archives it, and records its manifest through the real
// admission path. Admission reads the scenario's own policy, so a plane the
// reduced policy does not require can be MISSING or INCOMPLETE in a
// manifest that still says TRAINABLE: exactly the R1 hole.
func r1Archived(t *testing.T, store *episodestore.LocalStore, datasetDir, id string,
	required []episodeharness.Plane, env func(*harnesstest.Environment)) dataset.Manifest {
	t.Helper()
	clock := harnesstest.NewScaledClock(250)
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	if required != nil {
		p := episodeharness.GateBTelemetry()
		p.Required = required
		if sc, err = sc.WithTelemetry(p); err != nil {
			t.Fatal(err)
		}
	}
	e := harnesstest.NewEnvironment(clock)
	if env != nil {
		env(e)
	}
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: e, Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: 7})
	if err != nil || !res.Finalized() {
		t.Fatalf("run %s: %v", id, err)
	}
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 10, ObservedBaselineRPS: 10}
	entry, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	var o, se strings.Builder
	if code := admit(admission{label: entryLabel(entry), scenario: sc, result: res, archive: store,
		cleanupState: string(episode.EnvelopeComplete), seed: 7}, datasetDir, &o, &se); code != exitOK {
		t.Fatalf("admit %s: %d %s", id, code, se.String())
	}
	m, err := dataset.Read(filepath.Join(datasetDir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}

	return m
}

// R1 end to end: an archived episode whose BrainView has a MISSING or
// INCOMPLETE plane, admitted TRAINABLE under a reduced scenario policy with
// every bundle identity genuine, must NOT enter the corpus. Before the fix
// bundleVerifier checked identities only and listed it as trainable.
func TestDay9A4R1CorpusRechecksPlaneCompleteness(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: rechecks the plane completeness of a whole corpus")
	}
	all := []episodeharness.Plane{episodeharness.PlaneKubernetes, episodeharness.PlaneLogs, episodeharness.PlaneMetrics, episodeharness.PlaneTraces}
	without := func(p episodeharness.Plane) []episodeharness.Plane {
		var out []episodeharness.Plane
		for _, q := range all {
			if q != p {
				out = append(out, q)
			}
		}

		return out
	}
	cases := map[string]struct {
		required []episodeharness.Plane
		env      func(*harnesstest.Environment)
	}{
		"logs MISSING": {without(episodeharness.PlaneLogs), func(e *harnesstest.Environment) {
			e.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneLogs: true}
		}},
		"logs INCOMPLETE": {without(episodeharness.PlaneLogs), func(e *harnesstest.Environment) {
			e.Incomplete = map[harnesstest.Plane]time.Duration{harnesstest.PlaneLogs: 30 * time.Second}
		}},
		"traces MISSING": {without(episodeharness.PlaneTraces), func(e *harnesstest.Environment) {
			e.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneTraces: true}
		}},
		"traces INCOMPLETE": {without(episodeharness.PlaneTraces), func(e *harnesstest.Environment) {
			e.Incomplete = map[harnesstest.Plane]time.Duration{harnesstest.PlaneTraces: 30 * time.Second}
		}},
		"kubernetes MISSING": {without(episodeharness.PlaneKubernetes), func(e *harnesstest.Environment) {
			e.Unavailable = map[harnesstest.Plane]bool{harnesstest.PlaneKubernetes: true}
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			archiveDir, datasetDir := t.TempDir(), t.TempDir()
			store, err := episodestore.NewLocalStore(archiveDir, nil)
			if err != nil {
				t.Fatal(err)
			}
			m := r1Archived(t, store, datasetDir, "ep-r1-neg", c.required, c.env)
			if m.Decision.Disposition != dataset.Trainable {
				t.Skipf("precondition not reached: admission under the reduced policy said %+v (case covered at unit level)", m.Decision)
			}
			var o, e strings.Builder
			if code := corpus(datasetDir, archiveDir, &o, &e); code != exitOK || !strings.Contains(o.String(), "corpus\ttrainable=0\texcluded=1") ||
				!strings.Contains(o.String(), errCorpusPlanes.Error()) {
				t.Fatalf("R1_INCOMPLETE_PLANE_IN_CORPUS: %d %q %q", code, o.String(), e.String())
			}
			trainable, excluded, err := dataset.Corpus(datasetDir, bundleVerifier(store))
			if err != nil || len(trainable) != 0 || len(excluded) != 1 || !errors.Is(excluded[0].Err, dataset.ErrUnverifiedBundle) {
				t.Fatalf("corpus: %v %d %+v", err, len(trainable), excluded)
			}
		})
	}
}

// Positive control: complete planes under the full Gate-B policy still
// enter the corpus (the existing F1-06 test covers two such episodes too).
func TestDay9A4R1PositiveControlCompletePlanesAdmitted(t *testing.T) {
	archiveDir, datasetDir := t.TempDir(), t.TempDir()
	store, err := episodestore.NewLocalStore(archiveDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ep-r1-pos-a", "ep-r1-pos-b"} {
		if m := r1Archived(t, store, datasetDir, id, nil, nil); m.Decision.Disposition != dataset.Trainable {
			t.Fatalf("control %s: %+v %v", id, m.Decision, m.Diagnostics)
		}
	}
	var o, e strings.Builder
	if code := corpus(datasetDir, archiveDir, &o, &e); code != exitOK || !strings.Contains(o.String(), "corpus\ttrainable=2\texcluded=0") {
		t.Fatalf("controls: %d %q %q", code, o.String(), e.String())
	}
}

// realView returns the canonical archived BrainView of one real complete
// healthy episode.
func realView(t *testing.T) brainview.BrainView {
	t.Helper()
	store, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r1Archived(t, store, t.TempDir(), "ep-r1-view", nil, nil)
	ev, err := store.OpenEvaluator("ep-r1-view")
	if err != nil {
		t.Fatal(err)
	}
	raw := ev.BrainViewJSON()
	if err := corpusPlanesComplete(raw); err != nil {
		t.Fatalf("control view refused: %v", err)
	}
	var v brainview.BrainView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}

	return v
}

// Unit level: every plane missing, incomplete or empty, and contradictory
// complete flags, are refused by the corpus re-check; the untouched view is
// accepted (positive control inside realView).
func TestDay9A4R1PlaneCheckNegatives(t *testing.T) {
	base := realView(t)
	w := base.Window
	covered := w
	half := brainview.Window{Start: w.Start, End: w.Start.Add(w.End.Sub(w.Start) / 2)}
	missing := brainview.PlaneCompleteness{Status: brainview.PlaneMissing}
	incomplete := brainview.PlaneCompleteness{Status: brainview.PlaneIncomplete, Covered: &half}
	completeFlag := brainview.PlaneCompleteness{Status: brainview.PlaneComplete, Covered: &covered}

	valid := map[string]func(v *brainview.BrainView){
		"logs MISSING":           func(v *brainview.BrainView) { v.Logs = nil; v.Completeness.Logs = missing },
		"logs INCOMPLETE":        func(v *brainview.BrainView) { v.Completeness.Logs = incomplete },
		"logs COMPLETE empty":    func(v *brainview.BrainView) { v.Logs = nil; v.Completeness.Logs = completeFlag },
		"metrics MISSING":        func(v *brainview.BrainView) { v.Metrics = nil; v.Completeness.Metrics = missing },
		"metrics INCOMPLETE":     func(v *brainview.BrainView) { v.Completeness.Metrics = incomplete },
		"metrics COMPLETE empty": func(v *brainview.BrainView) { v.Metrics = nil; v.Completeness.Metrics = completeFlag },
		"traces MISSING":         func(v *brainview.BrainView) { v.Traces = nil; v.Completeness.Traces = missing },
		"traces INCOMPLETE":      func(v *brainview.BrainView) { v.Completeness.Traces = incomplete },
		"traces COMPLETE empty":  func(v *brainview.BrainView) { v.Traces = nil; v.Completeness.Traces = completeFlag },
		"kubernetes MISSING": func(v *brainview.BrainView) {
			v.Kubernetes = brainview.KubernetesView{}
			v.Completeness.Kubernetes = missing
		},
		"kubernetes no pods": func(v *brainview.BrainView) { v.Kubernetes.Pods = nil },
	}
	for name, mut := range valid {
		t.Run(name, func(t *testing.T) {
			v := base
			mut(&v)
			raw, err := brainview.Marshal(v)
			if err != nil {
				t.Fatalf("mutated view no longer marshals: %v", err)
			}
			if err := corpusPlanesComplete(raw); !errors.Is(err, errCorpusPlanes) {
				t.Fatalf("R1: %s accepted (%v)", name, err)
			}
		})
	}
	// Contradictory flags cannot be marshalled canonically; a forger writes
	// raw JSON instead. Validate refuses each.
	contradictory := map[string]func(v *brainview.BrainView){
		"COMPLETE flag without coverage": func(v *brainview.BrainView) {
			v.Completeness.Logs = brainview.PlaneCompleteness{Status: brainview.PlaneComplete}
		},
		"COMPLETE flag covering half a window": func(v *brainview.BrainView) {
			v.Completeness.Traces = brainview.PlaneCompleteness{Status: brainview.PlaneComplete, Covered: &half}
		},
		"MISSING flag carrying records": func(v *brainview.BrainView) { v.Completeness.Metrics = missing },
		"unknown completeness status":   func(v *brainview.BrainView) { v.Completeness.Logs = brainview.PlaneCompleteness{Status: "PARTIAL"} },
	}
	for name, mut := range contradictory {
		t.Run(name, func(t *testing.T) {
			v := base
			mut(&v)
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := corpusPlanesComplete(raw); !errors.Is(err, errCorpusPlanes) {
				t.Fatalf("R1: %s accepted (%v)", name, err)
			}
		})
	}
	for name, raw := range map[string][]byte{"empty": nil, "not json": []byte("{"), "unknown field": []byte(`{"schema_version":"x","surprise":1}`)} {
		if err := corpusPlanesComplete(raw); !errors.Is(err, errCorpusPlanes) {
			t.Fatalf("R1: %s view accepted", name)
		}
	}
}
