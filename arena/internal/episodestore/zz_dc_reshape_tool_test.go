package episodestore

// TestDCReshapeArchiveWithBrainPlane is a gated E3 tool, not a check
// (DC_ARCHIVE_DIR=<a finalized episode archive dir, read-only>,
// DC_ARCHIVE_OUT=<new dir>): it writes a copy of a real sealed archive
// shaped as a dual-cadence archive would be (the 9 Factory members
// unchanged plus brain/brainview-5s.json and observation/brain-metrics-5s.json)
// so the Python Factory evaluators can be run on it. The Brain plane content
// is SYNTHETIC in cadence: it is the episode's own archived 15 s raw metric
// records projected through BRAIN_5S (no 5 s capture exists for a 72427b7
// episode); only the archive shape is under test.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

func TestDCReshapeArchiveWithBrainPlane(t *testing.T) {
	in, out := os.Getenv("DC_ARCHIVE_DIR"), os.Getenv("DC_ARCHIVE_OUT")
	if in == "" || out == "" {
		t.Skip("DC_ARCHIVE_DIR / DC_ARCHIVE_OUT not set")
	}
	raw, err := os.ReadFile(filepath.Join(in, archiveFile))
	if err != nil {
		t.Fatal(err)
	}
	members, _, err := scanArchive(raw, EpisodeArchiveContract, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := strictDecode(members[EntryManifest], &m); err != nil {
		t.Fatal(err)
	}
	entries := map[string][]byte{}
	for k, v := range members {
		if k != EntryManifest {
			entries[k] = v
		}
	}
	var fv brainview.BrainView
	if err := strictDecode(entries[EntryBrainView], &fv); err != nil {
		t.Fatal(err)
	}
	var obs struct {
		Schema  string                `json:"schema"`
		Window  brainview.Window      `json:"window"`
		Capture json.RawMessage       `json:"capture"`
		Records []brainview.RawSeries `json:"records"`
	}
	if err := json.Unmarshal(entries[EntryObsMetrics], &obs); err != nil {
		t.Fatal(err)
	}
	built, err := brainview.BuildBrain5s(brainview.Input{Window: fv.Window,
		Metrics: brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: obs.Records}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c5 := func(pc brainview.PlaneCompleteness) brainview.PlaneCompleteness5s {
		out := brainview.PlaneCompleteness5s{Status: pc.Status}
		if pc.Covered != nil {
			out.Covered = &brainview.Window5s{Start: pc.Covered.Start, End: pc.Covered.End}
		}

		return out
	}
	v5 := brainview.BrainView5s{SchemaVersion: fv.SchemaVersion, Window: built.Window,
		Completeness: brainview.Completeness5s{Logs: c5(fv.Completeness.Logs), Metrics: built.Completeness.Metrics,
			Traces: c5(fv.Completeness.Traces), Kubernetes: c5(fv.Completeness.Kubernetes)},
		Logs: fv.Logs, Metrics: built.Metrics, Traces: fv.Traces, Kubernetes: fv.Kubernetes}
	view, err := brainview.MarshalBrain5s(v5)
	if err != nil {
		t.Fatal(err)
	}
	record, err := marshalJSON(map[string]any{
		"schema": "arena.episodeharness.observation.brain-metrics-5s.v1", "profile": brainview.ProfileBrain5S,
		"window": fv.Window, "metrics_from": fv.Window.Start.Add(-15 * time.Second), "capture": obs.Capture, "records": obs.Records,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries[EntryBrainView5s], entries[EntryObsBrainMetrics5s] = view, record
	archive, _, err := buildArchive(m.EpisodeID, m.TruthSeal, entries)
	if err != nil {
		t.Fatal(err)
	}
	sha := sumHex(archive)
	if _, err := verifyArchiveBytes(m.EpisodeID, archive, sha, EpisodeArchiveContract, retainNothing); err != nil {
		t.Fatal(err)
	}
	// The Factory members are byte-identical to the sealed archive's.
	again, _, _ := scanArchive(archive, EpisodeArchiveContract, func(string) bool { return true })
	for k, v := range members {
		if k != EntryManifest && !bytes.Equal(again[k], v) {
			t.Fatalf("Factory member %s changed", k)
		}
	}
	marker, _ := marshalJSON(completionMarker{SchemaVersion: markerSchema, EpisodeID: m.EpisodeID, ArchiveSchema: ArchiveSchema,
		ArchiveSHA256: sha, ArchiveSize: int64(len(archive))})
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{archiveFile: archive, sidecarFile: sidecarBytes(sha), markerFile: marker} {
		if err := os.WriteFile(filepath.Join(out, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum := sumHex(view)
	if err := os.WriteFile(filepath.Join(out, "BRAINVIEW-5S.sha256"), []byte(sum+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
