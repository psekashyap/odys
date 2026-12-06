package main

// DUAL-CADENCE CANDIDATE, E2 at dataset admission: the same healthy episode
// (deterministic stepped clock) admitted with and without a Brain plane
// gives the same dataset manifest, Factory facts and decision; the only
// difference is brainview_5s_sha256, which names the archived 5 s view and
// is re-verified by the corpus bundle verifier, with its brainview_5s_status.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strconv"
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

type dcBrainEnv struct{ *harnesstest.Environment }

func (dcBrainEnv) BrainPlane5s(w brainview.Window) (brainview.MetricInput, time.Time, bool) {
	from := w.Start.Add(-15 * time.Second)
	s := brainview.RawSeries{Labels: map[string]string{"__name__": "downstream_attempts_total", "service": "svc-front", "call_slot": "r0", "attempt": "first"}}
	for i := 0; !from.Add(time.Duration(i) * 5 * time.Second).After(w.End); i++ {
		s.Samples = append(s.Samples, brainview.RawSample{At: from.Add(time.Duration(i) * 5 * time.Second), Value: strconv.Itoa(i)})
	}

	return brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: []brainview.RawSeries{s}}, from, true
}

func dcAdmitted(t *testing.T, brain bool) (dataset.Manifest, *episodestore.LocalStore) {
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
	var env episodeharness.Environment = harnesstest.NewEnvironment(clock)
	if brain {
		env = dcBrainEnv{env.(*harnesstest.Environment)}
	}
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: env, Clock: clock}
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
	m, err := dataset.Read(filepath.Join(dir, "ep-0dc2.json"))
	if err != nil {
		t.Fatal(err)
	}

	return m, store
}

func TestDCDatasetManifestIsUnchangedButForTheBrainViewDigest(t *testing.T) {
	plain, _ := dcAdmitted(t, false)
	dual, store := dcAdmitted(t, true)
	if plain.BrainView5sSHA256 != "" || dual.BrainView5sSHA256 == "" {
		t.Fatalf("brainview_5s_sha256: plain %q dual %q", plain.BrainView5sSHA256, dual.BrainView5sSHA256)
	}
	if plain.BrainView5sStatus != "" || dual.BrainView5sStatus != string(brainview.Plane5sArchived) {
		t.Fatalf("brainview_5s_status: plain %q dual %q", plain.BrainView5sStatus, dual.BrainView5sStatus)
	}
	ev, err := store.OpenEvaluator("ep-0dc2")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := ev.BrainView5sJSON()
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != dual.BrainView5sSHA256 {
		t.Fatal("brainview_5s_sha256 does not name the archived 5 s view")
	}
	// Everything but the new field and the archive digest (the archive has
	// two more members) is identical, including the Factory view digest,
	// the decision and the diagnostics.
	strip := func(m dataset.Manifest) []byte {
		m.BrainView5sSHA256, m.BrainView5sStatus, m.ArchiveSHA256 = "", "", ""
		out, _ := json.Marshal(m)

		return out
	}
	if a, c := strip(plain), strip(dual); string(a) != string(c) {
		t.Fatalf("dataset manifest differs beyond brainview_5s_sha256:\n%s\n%s", a, c)
	}
	if !reflect.DeepEqual(plain.Decision, dual.Decision) || plain.BrainViewSHA256 != dual.BrainViewSHA256 {
		t.Fatal("Factory decision or Factory view digest changed")
	}
	verify := bundleVerifier(store)
	if err := verify(dual); err != nil {
		t.Fatalf("bundle verifier refuses the dual-cadence manifest: %v", err)
	}
	forged := dual
	forged.BrainView5sSHA256 = strings.Repeat("0", 64)
	if err := verify(forged); err == nil {
		t.Fatal("a forged brainview_5s_sha256 verified")
	}
}
