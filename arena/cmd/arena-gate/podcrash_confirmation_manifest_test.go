package main

import (
	"context"
	"os"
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

// Anchored confirmation: the sealed E3 F-POD-CRASH timeline through the real runner,
// controller and admission path writes the harness's anchored confirmation
// record into the dataset manifest (recovery_confirmation), where Q01 v3
// reads it, and the manifest reads back valid.
func TestC13ReplayedSealedE3ManifestCarriesTheConfirmation(t *testing.T) {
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
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-c13-def033-manifest", EpisodeSeed: 91000001})
	if err != nil || !res.Finalized() {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 1, ObservedBaselineRPS: 1.01}
	var o, e strings.Builder
	path, code := admitRecorded(admission{label: label{catalogueID: string(episodeharness.E2)}, scenario: sc, result: res,
		archive: store, cleanupState: string(episode.EnvelopeComplete), seed: 91000001}, t.TempDir(), &o, &e)
	if code != exitOK {
		t.Fatalf("admission refused: %d %s", code, e.String())
	}
	m, err := dataset.Read(path)
	if err != nil {
		t.Fatalf("manifest does not read back valid: %v", err)
	}
	f := m.Phases.Faults[0]
	c, h := f.RecoveryConfirmation, res.Phases.Faults[0].RecoveryConfirmation
	if c == nil || h == nil {
		t.Fatalf("manifest confirmation %+v, harness %+v", c, h)
	}
	j := res.Faults[0].Journal
	if !c.Confirmed || !c.WindowStart.Equal(f.Recovery.Start) || !c.AfterVerdictAt.Equal(j.LastProgressAt.UTC()) || !c.TargetClearedAt.Equal(f.ClearedAt) ||
		c.Attribution == nil || !c.Attribution.WindowStart.Equal(f.ClearedAt) || !c.Attribution.WindowEnd.Equal(f.Recovery.Start) ||
		c.Attribution.Observations["crashed_path_ops"] != 16 || c.Observations["crashed_path_ops"] != 0 || c.Observations["exercised_ops"] <= 0 {
		t.Fatalf("manifest confirmation %+v attribution %+v", c, c.Attribution)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"recovery_confirmation"`, `"attribution"`, `"target_cleared_at"`, `"after_verdict_at"`} {
		if !strings.Contains(string(raw), k) {
			t.Fatalf("manifest lacks %s", k)
		}
	}
}
