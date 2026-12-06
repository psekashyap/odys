package main

// DUAL-CADENCE CANDIDATE: the dataset record says what became of the Brain
// plane (brainview_5s_status) beside brainview_5s_sha256; with the Brain
// plane disabled the record is the 72427b7 record (no such key). The bundle
// verifier refuses a record whose status and digest disagree.

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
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

type dcFailedEnv struct{ *harnesstest.Environment }

func (dcFailedEnv) BrainPlane5s(brainview.Window) (brainview.MetricInput, time.Time, bool) {
	return brainview.MetricInput{}, time.Time{}, false
}

func (dcFailedEnv) BrainPlane5sStatus(brainview.Window) brainview.Plane5sStatus {
	return brainview.Plane5sReadFailed
}

type dcAdmittedRun struct {
	m     dataset.Manifest
	raw   []byte
	res   episodeharness.Result
	sc    episodeharness.Scenario
	store *episodestore.LocalStore
}

func dcAdmitOn(t *testing.T, wrap func(*harnesstest.Environment) episodeharness.Environment) dcAdmittedRun {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	store, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: wrap(harnesstest.NewEnvironment(clock)), Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-0dc2", EpisodeSeed: 7})
	if err != nil || !res.Finalized() || clock.ForcedSteps() != 0 {
		t.Fatalf("run: %v forced=%d", err, clock.ForcedSteps())
	}
	clock.Stop()
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 10, ObservedBaselineRPS: 10}
	entry, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	dir := t.TempDir()
	var o, e strings.Builder
	if code := admit(admission{label: entryLabel(entry), scenario: sc, result: res, archive: store,
		cleanupState: string(episode.EnvelopeComplete), seed: 7}, dir, &o, &e); code != exitOK {
		t.Fatalf("admit: %d %s", code, e.String())
	}
	path := filepath.Join(dir, "ep-0dc2.json")
	m, err := dataset.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return dcAdmittedRun{m: m, raw: raw, res: res, sc: sc, store: store}
}

func TestDCDatasetRecordBrainPlaneStatus(t *testing.T) {
	plain := dcAdmitOn(t, func(e *harnesstest.Environment) episodeharness.Environment { return e })
	if bytes.Contains(plain.raw, []byte("brainview_5s")) {
		t.Fatal("a record without a Brain plane names one (it must stay the 72427b7 record)")
	}
	failed := dcAdmitOn(t, func(e *harnesstest.Environment) episodeharness.Environment { return dcFailedEnv{e} })
	if failed.m.BrainView5sStatus != string(brainview.Plane5sReadFailed) || failed.m.BrainView5sSHA256 != "" {
		t.Fatalf("a failed Brain read: status %q sha %q", failed.m.BrainView5sStatus, failed.m.BrainView5sSHA256)
	}
	// Apart from the status the record is the plain one (same archive: no Brain plane was archived).
	strip := failed.m
	strip.BrainView5sStatus = ""
	if a, b := mustJSON(t, strip), mustJSON(t, plain.m); !bytes.Equal(a, b) {
		t.Fatalf("a failed Brain read changed the Factory record:\n%s\n%s", a, b)
	}
	if err := bundleVerifier(failed.store)(failed.m); err != nil {
		t.Fatalf("bundle verifier refuses a READ_FAILED record: %v", err)
	}

	dual := dcAdmitOn(t, func(e *harnesstest.Environment) episodeharness.Environment { return dcBrainEnv{e} })
	if dual.m.BrainView5sStatus != string(brainview.Plane5sArchived) || dual.m.BrainView5sSHA256 == "" {
		t.Fatalf("an archived Brain plane: status %q sha %q", dual.m.BrainView5sStatus, dual.m.BrainView5sSHA256)
	}

	// A view the admission withholds (here: a label-side token only the 5 s
	// view carries, the r0 call slot) is WITHHELD, never named.
	var w dataset.Manifest
	diags := brainView5sDigest(admission{archive: dual.store, scenario: dual.sc}, dual.res, []string{"r0"}, &w)
	if w.BrainView5sStatus != string(brainview.Plane5sWithheld) || w.BrainView5sSHA256 != "" || len(diags) != 1 ||
		!strings.HasPrefix(diags[0], "brainview-5s withheld:") {
		t.Fatalf("withheld view: status %q sha %q diags %q", w.BrainView5sStatus, w.BrainView5sSHA256, diags)
	}
	// A run that says ARCHIVED for an archive without the plane is WITHHELD.
	lying := plain.res
	lying.BrainPlane5s = brainview.Plane5sArchived
	var l dataset.Manifest
	brainView5sDigest(admission{archive: plain.store, scenario: plain.sc}, lying, nil, &l)
	if l.BrainView5sStatus != string(brainview.Plane5sWithheld) || l.BrainView5sSHA256 != "" {
		t.Fatalf("ARCHIVED without a plane: status %q", l.BrainView5sStatus)
	}

	verify := bundleVerifier(dual.store)
	for name, mut := range map[string]func(*dataset.Manifest){
		"named without a status": func(m *dataset.Manifest) { m.BrainView5sStatus = "" },
		"named but not ARCHIVED": func(m *dataset.Manifest) { m.BrainView5sStatus = string(brainview.Plane5sDroppedArchiveContract) },
		"ARCHIVED but not named": func(m *dataset.Manifest) { m.BrainView5sSHA256 = "" },
		"unknown status":         func(m *dataset.Manifest) { m.BrainView5sStatus = "SOMETHING" },
	} {
		m := dual.m
		mut(&m)
		if err := verify(m); err == nil {
			t.Fatalf("bundle verifier accepts a record %s", name)
		}
	}
	if err := verify(dual.m); err != nil {
		t.Fatalf("bundle verifier refuses the ARCHIVED record: %v", err)
	}
}

func mustJSON(t *testing.T, m dataset.Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	return b
}
