package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// Pod-crash recovery anchoring (DIAGNOSTIC/UNQUALIFIED): the sealed E3-attempt-1 F-POD-CRASH
// timeline replayed through the real runner, the real fault controller and
// the real admission path (assemble -> Decide -> Write) yields a valid
// manifest. Live, the same episode's admission failed with "invalid
// manifest: F-POD-CRASH effect overlaps recovery".
func TestDEF033ReplayedSealedE3YieldsAValidManifest(t *testing.T) {
	clock := harnesstest.SteppedClockFor(t)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		if d.ID == actuator.ActuatorPodCrash {
			d.Qualification = fault.Qualified // test-only qualification
			a = &harnesstest.PodCrashReplay{Inner: a.(harnesstest.Inner), Timeline: harnesstest.E3PodCrashTimeline(), Now: clock.Now}
		}
		if err := reg.Register(d, a); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewE2(harnesstest.Choice(actuator.ActuatorPodCrash))
	if err != nil {
		t.Fatal(err)
	}
	r := episodeharness.Runner{Registry: reg, Journal: journal, Store: store, Env: env, Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const id = "ep-def033-e3-admission"
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: 91000001})
	if err != nil || !res.Finalized() {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	// The fake world reports no traffic realization; the live E3 did.
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 1, ObservedBaselineRPS: 1.01}
	dir := t.TempDir()
	var o, e strings.Builder
	path, code := admitRecorded(admission{label: label{catalogueID: string(episodeharness.E2)}, scenario: sc, result: res,
		archive: store, cleanupState: string(episode.EnvelopeComplete), seed: 91000001}, dir, &o, &e)
	if code != exitOK {
		t.Fatalf("admission refused: %d %s", code, e.String())
	}
	m, err := dataset.Read(path)
	if err != nil {
		t.Fatalf("manifest does not read back valid: %v", err)
	}
	if m.Decision.Disposition != dataset.Trainable || m.Decision.RecoveryClass != dataset.RecoveryComplete {
		t.Fatalf("decision %+v diagnostics %v", m.Decision, m.Diagnostics)
	}
	f := m.Phases.Faults[0]
	if f.RecoveryAnchor != dataset.RecoveryAnchorEffectEnd || f.RecoveryMode != dataset.RecoveryModeControllerReconcile ||
		!f.Recovery.Start.Equal(f.Effect.End) || !f.ClearedAt.Equal(res.Faults[0].Journal.RemovedAt.UTC()) ||
		!f.ClearedAt.Before(f.Effect.End) || f.Effect.StopReason != string(episodeharness.StopEffectEstablished) ||
		f.Recovery.StopReason != string(episodeharness.StopRecoveryEstablished) {
		t.Fatalf("fault phases %+v effect %+v recovery %+v", f, f.Effect, f.Recovery)
	}
}

// phaseReportOf is the runner record a sealed manifest's phase block was
// converted from.
func phaseReportOf(p *dataset.Phases) episodeharness.PhaseReport {
	rec := func(r *dataset.PhaseRecord) *episodeharness.PhaseRecord {
		if r == nil {
			return nil
		}

		return &episodeharness.PhaseRecord{Phase: r.Phase, Start: r.Start, End: r.End, DurationNS: r.DurationNS,
			StopReason: episodeharness.PhaseStopReason(r.StopReason), Criterion: r.Criterion, Samples: r.Samples, Consecutive: r.Consecutive}
	}
	out := episodeharness.PhaseReport{PolicyVersion: p.PolicyVersion, PolicyDigest: p.PolicyDigest,
		Baseline: rec(p.Baseline), Observation: rec(p.Observation)}
	for _, f := range p.Faults {
		out.Faults = append(out.Faults, episodeharness.FaultPhases{FaultID: f.FaultID, AppliedAt: f.AppliedAt, ClearedAt: f.ClearedAt,
			Effect: rec(f.Effect), Recovery: rec(f.Recovery)})
	}

	return out
}

// The arena-gate conversion is unchanged for every sealed v3 manifest: the
// runner record behind each one converts back to byte-identical manifest
// bytes (no recovery-anchor field appears for a fault that was not anchored).
func TestDEF033PhaseManifestIsByteIdenticalForSealedManifests(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "dataset", "testdata", "podcrash-replay", "sealed")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, ent := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var m dataset.Manifest
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		if m.Phases == nil {
			continue
		}
		m.Phases = phaseManifestForAdmission(phaseReportOf(m.Phases), phasePolicyOf(*m.Phases), m.Phases.EpisodeStart, m.Phases.EpisodeEnd)
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(m); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buf.Bytes(), raw) {
			t.Fatalf("%s: arena-gate phase conversion is not byte-identical", ent.Name())
		}
		n++
	}
	if n < 6 {
		t.Fatalf("only %d sealed manifests carried phases", n)
	}
}
