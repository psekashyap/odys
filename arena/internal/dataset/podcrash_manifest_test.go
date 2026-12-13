package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// DIAGNOSTIC/UNQUALIFIED: the manifest contract for self-clearing
// CONTROLLER_RECONCILE faults, and a byte-identical regression over every
// recorded sealed v3 dataset manifest (testdata/podcrash-replay/sealed, byte
// copies; their sources and sha256 are recorded outside this repository).

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}

	return v.UTC()
}

func sealedManifests(t *testing.T) map[string][]byte {
	t.Helper()
	dir := filepath.Join("testdata", "podcrash-replay", "sealed")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = b
	}
	if len(out) != 9 {
		t.Fatalf("sealed regression set has %d manifests, want 9", len(out))
	}

	return out
}

func strictDecode(t *testing.T, b []byte) Manifest {
	t.Helper()
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}

	return m
}

// Every sealed v3 manifest (E1, E2, E4, E5, E6, E7, H0, BSD-H0, BSD35-H0)
// still decodes strictly, validates under the self-clearing fault rules, and re-encodes
// byte-identically: the new fields are absent from all of them and the
// clearance-anchored invariants hold for every other actuator.
func TestDEF033SealedManifestsAreByteIdentical(t *testing.T) {
	for name, b := range sealedManifests(t) {
		m := strictDecode(t, b)
		if err := m.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, err := encode(m)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, b) {
			t.Fatalf("%s: re-encoded manifest differs from the sealed bytes", name)
		}
		if bytes.Contains(b, []byte("recovery_anchor")) || bytes.Contains(b, []byte("recovery_mode")) {
			t.Fatalf("%s carries a DEF-033 field", name)
		}
		if m.Phases != nil {
			for _, f := range m.Phases.Faults {
				if f.Recovery != nil && !f.Recovery.Start.Equal(f.ClearedAt) {
					t.Fatalf("%s: %s recovery is not clearance-anchored", name, f.FaultID)
				}
			}
		}
	}
}

// e3Manifest is the sealed E3-attempt-1 episode (d8lv3-7d3ecd4992ee) as a
// manifest. Identity, window, application and controller clearance are the
// sealed values (archive manifest, evaluator outcome, journal). The phase
// records were never written live (the manifest was refused), so they are
// RECONSTRUCTED from the policy and the journal: baseline/observation with
// the sealed E2 run's shape, effect established on its 2nd poll (+75 s),
// and, as run, recovery started at the clearance and timed out on one
// sample at the effect end.
func e3Manifest(t *testing.T, sealedE2 []byte) Manifest {
	t.Helper()
	m := strictDecode(t, sealedE2)
	m.EpisodeID = "d8lv3-7d3ecd4992ee"
	m.ArchiveSHA256 = "7fbe43eb06d2ee4c2c226b1122ac8b1d2954dd7adc8efcf69ed3d239b465f91e"
	m.TruthSeal = "sha256:101af24c24a10f06fd5cac48c5e6c326af16c87dea770125e88a9fe83e990655"
	m.BrainViewSHA256 = "021e2f8bf24b3dbe92625aae68d5588b06babfb55b1b0199380e0c0b43c64a5c"
	m.WindowStart = mustTime(t, "2026-10-13T11:48:28.689208583Z")
	m.WindowEnd = mustTime(t, "2026-10-13T12:00:28.689208583Z")
	m.EpisodeSeed = 91000001
	m.Provenance.WorldSeed = 91000001

	p := *m.Phases
	base := *p.Baseline
	shift := m.WindowStart.Sub(p.Observation.Start)
	base.Start, base.End = base.Start.Add(shift), base.End.Add(shift)
	p.Baseline = &base
	p.EpisodeStart = base.Start

	applied := mustTime(t, "2026-10-13T11:53:20.136809823Z") // evaluator outcome applied_at
	cleared := mustTime(t, "2026-10-13T11:53:22Z")           // journal removed_at
	effEnd := applied.Add(75 * time.Second)
	effect := &PhaseRecord{Phase: "EFFECT", Start: applied, End: effEnd, DurationNS: int64(effEnd.Sub(applied)),
		StopReason: "EFFECT_ESTABLISHED", Criterion: "OBSERVED", Samples: 2, Consecutive: 2}
	recEnd := effEnd.Add(4 * time.Second)
	asRun := &PhaseRecord{Phase: "RECOVERY", Start: cleared, End: recEnd, DurationNS: int64(recEnd.Sub(cleared)),
		StopReason: "PHASE_TIMEOUT", Criterion: "RECOVERY_NOT_OBSERVED", Samples: 1, Consecutive: 0}
	p.Faults = []FaultPhases{{FaultID: "F-POD-CRASH", AppliedAt: applied, ClearedAt: cleared, Effect: effect, Recovery: asRun}}
	obs := *p.Observation
	obs.Start = m.WindowStart
	obs.End = recEnd
	obs.DurationNS = int64(obs.End.Sub(obs.Start))
	p.Observation = &obs
	p.EpisodeEnd = obs.End
	p.EpisodeDurationNS = int64(p.EpisodeEnd.Sub(p.EpisodeStart))
	m.Phases = &p
	m.Decision = Decision{Disposition: Trainable, Reasons: []Reason{}, RecoveryClass: RecoveryIncomplete}

	return m
}

// fixed is the same episode under the self-clearing fault runner: recovery starts at the
// effect end, with its full observation, and the controller clearance is
// kept as the ground-truth cleared_at.
func fixed(m Manifest) Manifest {
	p := *m.Phases
	f := p.Faults[0]
	f.RecoveryAnchor, f.RecoveryMode = RecoveryAnchorEffectEnd, RecoveryModeControllerReconcile
	end := f.Effect.End.Add(40 * time.Second)
	f.Recovery = &PhaseRecord{Phase: "RECOVERY", Start: f.Effect.End, End: end, DurationNS: int64(40 * time.Second),
		StopReason: "RECOVERY_ESTABLISHED", Criterion: "RECOVERED", Samples: 3, Consecutive: 3}
	p.Faults = []FaultPhases{f}
	obs := *p.Observation
	obs.End = end
	obs.DurationNS = int64(obs.End.Sub(obs.Start))
	p.Observation = &obs
	p.EpisodeEnd = end
	p.EpisodeDurationNS = int64(p.EpisodeEnd.Sub(p.EpisodeStart))
	m.Phases = &p
	m.Decision.RecoveryClass = RecoveryComplete

	return m
}

func e2Sealed(t *testing.T) []byte {
	t.Helper()
	b, ok := sealedManifests(t)["E2-attempt-1.json"]
	if !ok {
		t.Fatal("sealed E2 manifest missing")
	}

	return b
}

// The sealed E3 phase layout is refused exactly as it was live; the same
// episode with the recovery anchored at the effect end is valid, writes,
// reads back identically, and keeps the controller clearance.
func TestDEF033SealedE3LayoutRefusedAndAnchoredLayoutValid(t *testing.T) {
	asRun := e3Manifest(t, e2Sealed(t))
	err := asRun.Validate()
	if !errors.Is(err, ErrInvalidManifest) || !strings.Contains(err.Error(), "F-POD-CRASH effect overlaps recovery") {
		t.Fatalf("sealed E3 layout: %v, want the live refusal", err)
	}
	m := fixed(asRun)
	if err := m.Validate(); err != nil {
		t.Fatalf("anchored E3 layout: %v", err)
	}
	path, err := Write(t.TempDir(), m)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Phases, m.Phases) {
		t.Fatalf("round trip\n got %+v\nwant %+v", back.Phases, m.Phases)
	}
	f := back.Phases.Faults[0]
	if !f.ClearedAt.Equal(mustTime(t, "2026-10-13T11:53:22Z")) || !f.Recovery.Start.Equal(f.Effect.End) {
		t.Fatalf("fault %+v", f)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{`"recovery_anchor": "EFFECT_END"`, `"recovery_mode": "CONTROLLER_RECONCILE"`, `"cleared_at": "2026-10-13T11:53:22Z"`} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatalf("manifest lacks %s", want)
		}
	}
}

// Negative paths: the anchor never relaxes anything but the clearance
// boundary of an established, self-cleared CONTROLLER_RECONCILE effect.
func TestDEF033AnchorNegativePaths(t *testing.T) {
	good := fixed(e3Manifest(t, e2Sealed(t)))
	mutate := func(fn func(f *FaultPhases)) Manifest {
		m := good
		p := *m.Phases
		f := p.Faults[0]
		e, r := *f.Effect, *f.Recovery
		f.Effect, f.Recovery = &e, &r
		fn(&f)
		p.Faults = []FaultPhases{f}
		m.Phases = &p

		return m
	}
	cases := map[string]struct {
		m    Manifest
		want string
	}{
		"no effect (timed out, not observed)": {mutate(func(f *FaultPhases) {
			f.Effect.StopReason, f.Effect.Criterion, f.Effect.Consecutive = "PHASE_TIMEOUT", "NOT_OBSERVED", 0
		}), "without an established effect"},
		"no effect (target cleared)": {mutate(func(f *FaultPhases) {
			f.Effect.StopReason, f.Effect.Criterion, f.Effect.Consecutive = "TARGET_CLEARED", "UNVERIFIABLE", 0
		}), "without an established effect"},
		"no effect record": {mutate(func(f *FaultPhases) { f.Effect = nil }), "without an established effect"},
		"effect evidence < 60 s": {mutate(func(f *FaultPhases) {
			f.Effect.End = f.Effect.Start.Add(45 * time.Second)
			f.Effect.DurationNS = int64(45 * time.Second)
			f.Recovery.Start = f.Effect.End
			f.Recovery.DurationNS = int64(f.Recovery.End.Sub(f.Recovery.Start))
		}), "less than the minimum evidence"},
		"non-self-clearing mode (TTL)": {mutate(func(f *FaultPhases) { f.RecoveryMode = "TARGET_NATIVE_TTL" }), "only for a self-clearing"},
		"anchor without a mode":        {mutate(func(f *FaultPhases) { f.RecoveryMode = "" }), "only for a self-clearing"},
		"mode without an anchor":       {mutate(func(f *FaultPhases) { f.RecoveryAnchor = "" }), "recovery mode recorded without a recovery anchor"},
		"non-self-clearing overlap": {mutate(func(f *FaultPhases) {
			f.RecoveryAnchor, f.RecoveryMode = "", ""
			f.Recovery.Start = f.ClearedAt
			f.Recovery.DurationNS = int64(f.Recovery.End.Sub(f.Recovery.Start))
		}), "effect overlaps recovery"},
		"unknown anchor": {mutate(func(f *FaultPhases) { f.RecoveryAnchor = "CLEARANCE_PLUS" }), "unknown"},
		"cleared after the effect phase": {mutate(func(f *FaultPhases) {
			f.ClearedAt = f.Effect.End.Add(time.Second)
		}), "not cleared by its controller during its effect phase"},
		"never cleared": {mutate(func(f *FaultPhases) { f.ClearedAt = time.Time{} }), "not cleared by its controller during its effect phase"},
		"recovery overlaps the effect": {mutate(func(f *FaultPhases) {
			f.Recovery.Start = f.Effect.End.Add(-time.Second)
			f.Recovery.DurationNS = int64(f.Recovery.End.Sub(f.Recovery.Start))
		}), "does not start at the end of its effect phase"},
		"recovery leaves a gap after the effect": {mutate(func(f *FaultPhases) {
			f.Recovery.Start = f.Effect.End.Add(time.Second)
			f.Recovery.DurationNS = int64(f.Recovery.End.Sub(f.Recovery.Start))
		}), "does not start at the end of its effect phase"},
	}
	for name, c := range cases {
		err := c.m.Validate()
		if !errors.Is(err, ErrInvalidManifest) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want refusal containing %q", name, err, c.want)
		}
		if _, werr := Write(t.TempDir(), c.m); werr == nil {
			t.Errorf("%s: written", name)
		}
	}
}
