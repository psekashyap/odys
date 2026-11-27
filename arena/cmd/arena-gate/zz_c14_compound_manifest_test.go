package main

import (
	"context"
	"errors"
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
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// C14-COMPOUND: a DC-1 episode through the real runner and admission path
// writes a version-6 manifest whose compound record (proof, windows, per-
// fault reads, drain checks) reads back valid; the F01 member carries its
// C13 anchored confirmation.
func TestC14DC1ManifestCarriesTheSealedCompoundEvidence(t *testing.T) {
	clock := harnesstest.NewScaledClock(250)
	env := harnesstest.NewEnvironment(clock)
	world := harnesstest.DependentWorld()
	env.World = &world
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		a := r.New(aenv)
		switch d.ID {
		case actuator.ActuatorPodCrash:
			d.Qualification = fault.Qualified // test-only qualification
			a = &harnesstest.PodCrashReplay{Inner: a.(harnesstest.Inner), Timeline: harnesstest.E3PodCrashTimeline(), Now: clock.Now}
		case actuator.ActuatorServiceLatency:
			d.Qualification = fault.Qualified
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
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 5000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewDC1Factory(harnesstest.Choice(actuator.ActuatorServiceLatency), harnesstest.Choice(actuator.ActuatorPodCrash), plan)
	if err != nil {
		t.Fatal(err)
	}
	r := episodeharness.Runner{Registry: reg, Journal: journal, Store: store, Env: env, Clock: clock,
		Drain: func(context.Context, time.Time, time.Time, time.Time) (bool, error) { return true, nil }}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-c14-dc1-manifest", EpisodeSeed: 2037906291})
	if err != nil || !res.Finalized() {
		t.Fatalf("run: %v (state %s)", err, res.State)
	}
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 1, EffectiveRPS: 1, ObservedBaselineRPS: 1.01}
	var o, e strings.Builder
	path, code := admitRecorded(admission{label: label{catalogueID: string(episodeharness.E4)}, scenario: sc, result: res,
		archive: store, cleanupState: string(episode.EnvelopeComplete), seed: 2037906291}, t.TempDir(), &o, &e)
	if code != exitOK {
		t.Fatalf("admission refused: %d %s", code, e.String())
	}
	m, err := dataset.Read(path)
	if err != nil {
		t.Fatalf("manifest does not read back valid: %v", err)
	}
	if m.ScenarioShape != "E4" || m.ScenarioVersion != episodeharness.FactoryCompoundVersion || m.CatalogueID != "E4" {
		t.Fatalf("manifest identity %s v%d %s", m.ScenarioShape, m.ScenarioVersion, m.CatalogueID)
	}
	c := m.Phases.Compound
	if c == nil || c.Proof.CallerX != "svc-cart" || c.Proof.CalleeY != "svc-orders" || len(c.Windows) != 4 || len(m.Phases.CompoundEdges) != 4 {
		t.Fatalf("compound record %+v", c)
	}
	a, b := m.Phases.Faults[0], m.Phases.Faults[1]
	if len(a.CompoundReads) != 4 || len(b.CompoundReads) != 4 || len(b.DrainChecks) == 0 {
		t.Fatalf("per-fault compound fields: A %d reads, B %d reads, %d drain checks", len(a.CompoundReads), len(b.CompoundReads), len(b.DrainChecks))
	}
	if b.RecoveryAnchor != dataset.RecoveryAnchorEffectEnd || b.RecoveryConfirmation == nil || !b.RecoveryConfirmation.Confirmed {
		t.Fatalf("F01 member manifest %+v", b)
	}
	// Adversarial: the compound fields in a manifest of another version, a
	// read of an unrecorded window, or a deferral naming no member are
	// refused.
	tamper := func(name string, edit func(*dataset.Manifest)) {
		t.Helper()
		x, err := dataset.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		edit(&x)
		if err := x.Validate(); !errors.Is(err, dataset.ErrInvalidManifest) {
			t.Errorf("%s validated: %v", name, err)
		}
	}
	tamper("version 5", func(x *dataset.Manifest) { x.ScenarioVersion = 5 })
	tamper("read of another window", func(x *dataset.Manifest) {
		x.Phases.Faults[0].CompoundReads[0].End = x.Phases.Faults[0].CompoundReads[0].End.Add(time.Second)
	})
	tamper("deferral without member", func(x *dataset.Manifest) {
		for i := range x.Phases.Faults[1].DrainChecks {
			if x.Phases.Faults[1].DrainChecks[i].Deferred {
				x.Phases.Faults[1].DrainChecks[i].OtherFault = ""
			}
		}
	})
	tamper("no proof", func(x *dataset.Manifest) { x.Phases.Compound.Proof.EdgeSlots = nil })
	tamper("reads without record", func(x *dataset.Manifest) { x.Phases.Compound = nil })
	tamper("two reads of one window", func(x *dataset.Manifest) {
		x.Phases.Faults[0].CompoundReads = append(x.Phases.Faults[0].CompoundReads, x.Phases.Faults[0].CompoundReads[0])
	})
}

// The compound claim carries member A in the single fields and member B in
// FaultB, in schedule order; a single-fault claim is unchanged.
func TestC14ProductionClaimCarriesBothMembers(t *testing.T) {
	a, b := harnesstest.Choice(actuator.ActuatorServiceLatency), harnesstest.Choice(actuator.ActuatorPodCrash)
	cfg := live.Config{Episode: &live.EpisodeConfig{}}
	ctx := factory.CampaignContext{ControlledFaultB: &factory.ControlledFaultPlan{ActuatorID: b.FaultID}}
	sc := episodeharness.Scenario{ID: episodeharness.E4, Faults: []episodeharness.FaultChoice{a, b}}
	c := productionClaim(ctx, sc, cfg, gateRun{episodeID: "ep-x", seed: 7})
	if c.ScenarioID != "E4" || len(c.FaultIDs) != 2 || c.FaultIDs[0] != a.FaultID || c.FaultIDs[1] != b.FaultID ||
		c.FaultService != a.Target.Service || c.FaultB == nil || c.FaultB.Service != b.Target.Service || c.FaultB.Ref != string(b.Target.ProviderRef) {
		t.Fatalf("compound claim %+v", c)
	}
	single := productionClaim(factory.CampaignContext{}, episodeharness.Scenario{ID: episodeharness.E2, Faults: []episodeharness.FaultChoice{a}}, cfg, gateRun{})
	if single.FaultB != nil || len(single.FaultIDs) != 1 {
		t.Fatalf("single claim %+v", single)
	}
}

// The registry store pins both members' admitted receipt bytes; member B
// is never admitted without member A or on A's receipt file.
func TestC14PinnedReceiptStoreServesBothMembers(t *testing.T) {
	dir := t.TempDir()
	pa, pb := filepath.Join(dir, "F-SERVICE-LATENCY.json"), filepath.Join(dir, "F-POD-CRASH.json")
	for _, p := range []string{pa, pb} {
		if err := os.WriteFile(p, []byte("swapped"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fs := pinnedReceiptFS{path: pa, raw: []byte("A"), pathB: pb, rawB: []byte("B")}
	if raw, _ := fs.ReadFile(pa); string(raw) != "A" {
		t.Fatalf("A served %q", raw)
	}
	if raw, _ := fs.ReadFile(pb); string(raw) != "B" {
		t.Fatalf("B served %q", raw)
	}
	single := pinnedReceiptFS{path: pa, raw: []byte("A")}
	if raw, _ := single.ReadFile(pb); string(raw) != "swapped" {
		t.Fatalf("single store pinned B: %q", raw)
	}
	var o, e strings.Builder
	run := &factoryRun{pilotGateAB: nil}
	if code := admitPilotGateABObserved(run, qualification.EnvironmentIdentity{}, qualification.BuildIdentity{}, pb, &o, &e); code != exitOK {
		t.Fatal("no member B must be a no-op")
	}
}
