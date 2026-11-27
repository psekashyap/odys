package main

// R2 review R2-2: dataset.ReadBrainView5sForRecord serves the BRAIN_5S view
// only for a real, strictly decoded and valid dataset record whose four
// authorization fields both decoders read the same way. Real records: the
// healthy episode with a Brain plane, admitted through the real admission.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

const r2EpisodeID = "ep-0dc20000000000000001"

func r2AdmittedDual(t *testing.T) (archiveRoot string, record []byte, view []byte) {
	t.Helper()
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	archiveRoot = t.TempDir()
	store, err := episodestore.NewLocalStore(archiveRoot, nil)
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
	env := dcBrainEnv{harnesstest.NewEnvironment(clock)}
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: env, Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: r2EpisodeID, EpisodeSeed: 7})
	if err != nil || !res.Finalized() {
		t.Fatalf("run: %v", err)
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
	if record, err = os.ReadFile(filepath.Join(dir, r2EpisodeID+".json")); err != nil {
		t.Fatal(err)
	}
	ev, err := store.OpenEvaluator(r2EpisodeID)
	if err != nil {
		t.Fatal(err)
	}
	view, _ = ev.BrainView5sJSON()

	return archiveRoot, record, view
}

func r2Put(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	return p
}

// r2Inject puts extra top-level members before the record's closing brace.
func r2Inject(t *testing.T, record []byte, extra string) []byte {
	t.Helper()
	i := bytes.LastIndexByte(record, '}')
	if i < 0 {
		t.Fatal("record is not an object")
	}

	return append(append(append([]byte(nil), record[:i]...), []byte(","+extra)...), record[i:]...)
}

func TestR2ReviewStrictRecordReader(t *testing.T) {
	root, record, view := r2AdmittedDual(t)
	var m dataset.Manifest
	if err := json.Unmarshal(record, &m); err != nil || m.BrainView5sStatus != string(brainview.Plane5sArchived) || len(view) == 0 {
		t.Fatalf("premise: an ARCHIVED record with a 5 s view (%v %q)", err, m.BrainView5sStatus)
	}
	e, err := dataset.ReadBrainView5sForRecord(root, r2Put(t, r2EpisodeID+".json", record))
	if err != nil || !bytes.Equal(e.Raw, view) {
		t.Fatalf("the admitted record: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(record, &fields); err != nil {
		t.Fatal(err)
	}
	fields["brainview_5s_status"] = json.RawMessage(`"WITHHELD"`)
	delete(fields, "brainview_5s_sha256")
	withheld, _ := json.Marshal(fields)
	minimal, _ := json.Marshal(map[string]string{"schema_version": "x", "episode_id": m.EpisodeID, "archive_sha256": m.ArchiveSHA256,
		"brainview_5s_status": m.BrainView5sStatus, "brainview_5s_sha256": m.BrainView5sSHA256})
	for name, c := range map[string]struct {
		file string
		raw  []byte
	}{
		// RV-P1b: encoding/json folds the long-s keys onto the real fields
		// (last wins: WITHHELD); the token reader refuses the non-ASCII key.
		"long-s status/digest after": {r2EpisodeID + ".json", r2Inject(t, record, `"brainview_5ſ_status":"WITHHELD","brainview_5ſ_sha256":""`)},
		"long-s escaped":             {r2EpisodeID + ".json", r2Inject(t, record, `"brainview_5ſ_status":"WITHHELD"`)},
		"long-s episode id":          {r2EpisodeID + ".json", r2Inject(t, record, `"epiſode_id":"ep-other"`)},
		"upper-case duplicate":       {r2EpisodeID + ".json", r2Inject(t, record, `"BRAINVIEW_5S_STATUS":"WITHHELD"`)},
		"exact duplicate":            {r2EpisodeID + ".json", r2Inject(t, record, `"brainview_5s_status":"ARCHIVED"`)},
		// Not a dataset record: any JSON object with the four fields
		// authorized before R2-2.
		"not a dataset record": {r2EpisodeID + ".json", minimal},
		"withheld record":      {r2EpisodeID + ".json", withheld},
		"wrong file name":      {"ep-0dc20000000000000002.json", record},
		"trailing data":        {r2EpisodeID + ".json", append(append([]byte(nil), record...), []byte(`{}`)...)},
	} {
		e, err := dataset.ReadBrainView5sForRecord(root, r2Put(t, c.file, c.raw))
		if !errors.Is(err, dataset.ErrBrainView5sRecord) || e.Raw != nil {
			t.Errorf("%s: err %v, %d bytes served", name, err, len(e.Raw))
		}
	}
	if _, err := dataset.ReadBrainView5sForRecord(root, filepath.Join(t.TempDir(), r2EpisodeID+".json")); err == nil {
		t.Error("a missing record authorized the view")
	}
}
