package episodestore

// TestDCReshapeArchiveWithRealBrainPlane is a gated E3/E4 tool, not a check
// (DC_ARCHIVE_DIR=<a finalized episode archive dir, read-only>,
// DC_BRAIN_RAW=<the candidate finalizer's Brain plane for that episode's
// observation window, liveworld TestDCRealPrometheusSealedWindow's
// brain-raw-5s.json>, DC_ARCHIVE_OUT=<new dir>). It writes a copy of a real
// sealed archive shaped as the candidate runner would have archived it: the
// 9 Factory members unchanged plus brain/brainview-5s.json and
// observation/brain-metrics-5s.json, where the Brain plane is the REAL 5 s
// read of that window (RETROSPECTIVE: read after the episode from the lab
// Prometheus, through the candidate's own range client).
//
// The view is built as episodeharness.brainPlane5s builds it: BuildBrain5s
// over the archive's own raw logs and spans (observation/logs.json,
// observation/traces.json) and the 5 s metric plane; the Kubernetes plane is
// the Factory view's (the archive keeps it projected, and both profiles use
// the same projector over the same window). The raw record is encoded as the
// runner encodes it. It also writes the view alone and a size report.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

type dcRealRawCapture struct {
	Status      string     `json:"status"`
	CoveredFrom *time.Time `json:"covered_from,omitempty"`
	CoveredTo   *time.Time `json:"covered_to,omitempty"`
}

func (c dcRealRawCapture) capture() brainview.Capture {
	out := brainview.Capture{Status: brainview.CaptureStatus(c.Status)}
	if c.CoveredFrom != nil {
		out.CoveredFrom = *c.CoveredFrom
	}
	if c.CoveredTo != nil {
		out.CoveredTo = *c.CoveredTo
	}

	return out
}

func TestDCReshapeArchiveWithRealBrainPlane(t *testing.T) {
	in, rawPath, out := os.Getenv("DC_ARCHIVE_DIR"), os.Getenv("DC_BRAIN_RAW"), os.Getenv("DC_ARCHIVE_OUT")
	if in == "" || rawPath == "" || out == "" {
		t.Skip("DC_ARCHIVE_DIR / DC_BRAIN_RAW / DC_ARCHIVE_OUT not set")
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
	var logs struct {
		Window  brainview.Window `json:"window"`
		Capture dcRealRawCapture `json:"capture"`
		Records []string         `json:"records"`
	}
	if err := json.Unmarshal(entries[EntryObsLogs], &logs); err != nil {
		t.Fatal(err)
	}
	var traces struct {
		Window  brainview.Window    `json:"window"`
		Capture dcRealRawCapture    `json:"capture"`
		Records []brainview.RawSpan `json:"records"`
	}
	// Span attributes are typed in process (OTLP int64, float64, bool,
	// string); a plain JSON decode would turn every integer into float64,
	// which the projector's attrInt does not read. Decode numbers exactly and
	// restore integers as int64.
	tdec := json.NewDecoder(bytes.NewReader(entries[EntryObsTraces]))
	tdec.UseNumber()
	if err := tdec.Decode(&traces); err != nil {
		t.Fatal(err)
	}
	for i := range traces.Records {
		for k, v := range traces.Records[i].Attributes {
			n, ok := v.(json.Number)
			if !ok {
				continue
			}
			if iv, err := n.Int64(); err == nil {
				traces.Records[i].Attributes[k] = iv
			} else if fv, err := n.Float64(); err == nil {
				traces.Records[i].Attributes[k] = fv
			} else {
				t.Fatalf("span attribute %s=%s", k, n)
			}
		}
	}

	var plane struct {
		Window struct {
			Start       time.Time `json:"start"`
			End         time.Time `json:"end"`
			MetricsFrom time.Time `json:"metrics_from"`
		} `json:"window"`
		Series []struct {
			Labels  map[string]string `json:"labels"`
			Samples [][2]string       `json:"samples"`
		} `json:"series"`
	}
	b, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &plane); err != nil {
		t.Fatal(err)
	}
	// The Brain plane must be the read of this archive's observation window
	// (liveenv.BrainPlane5s matches the window exactly).
	if !plane.Window.Start.Equal(fv.Window.Start) || !plane.Window.End.Equal(fv.Window.End) {
		t.Fatalf("Brain plane window %v..%v is not the archived view's %v..%v",
			plane.Window.Start, plane.Window.End, fv.Window.Start, fv.Window.End)
	}
	series := make([]brainview.RawSeries, 0, len(plane.Series))
	for _, s := range plane.Series {
		rs := brainview.RawSeries{Labels: s.Labels}
		for _, smp := range s.Samples {
			at, err := time.Parse(time.RFC3339Nano, smp[0])
			if err != nil {
				t.Fatal(err)
			}
			rs.Samples = append(rs.Samples, brainview.RawSample{At: at, Value: smp[1]})
		}
		series = append(series, rs)
	}
	metrics := brainview.MetricInput{Capture: brainview.Capture{Status: brainview.CaptureComplete}, Series: series}
	lines := make([][]byte, 0, len(logs.Records))
	for _, l := range logs.Records {
		lines = append(lines, []byte(l))
	}
	from := plane.Window.MetricsFrom
	built, err := brainview.BuildBrain5s(brainview.Input{
		Window:  fv.Window,
		Logs:    brainview.LogInput{Capture: logs.Capture.capture(), Lines: lines},
		Metrics: metrics,
		Traces:  brainview.TraceInput{Capture: traces.Capture.capture(), Spans: traces.Records},
	}, &from)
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
	v5 := built
	v5.Kubernetes = fv.Kubernetes
	v5.Completeness.Kubernetes = c5(fv.Completeness.Kubernetes)
	view, err := brainview.MarshalBrain5s(v5)
	if err != nil {
		t.Fatal(err)
	}
	// Logs and traces: report how the BRAIN_5S grammar (r<n> call slots)
	// differs from the Factory view's projection of the same raw records.
	fl, _ := json.Marshal(fv.Logs)
	bl, _ := json.Marshal(built.Logs)
	ft, _ := json.Marshal(fv.Traces)
	bt, _ := json.Marshal(built.Traces)
	logsDiffer, tracesDiffer := 0, 0
	if len(fv.Logs) == len(built.Logs) {
		for i := range fv.Logs {
			x, _ := json.Marshal(fv.Logs[i])
			y, _ := json.Marshal(built.Logs[i])
			if !bytes.Equal(x, y) {
				logsDiffer++
			}
		}
	} else {
		logsDiffer = -1
	}
	if len(fv.Traces) == len(built.Traces) {
		for i := range fv.Traces {
			x, _ := json.Marshal(fv.Traces[i])
			y, _ := json.Marshal(built.Traces[i])
			if !bytes.Equal(x, y) {
				tracesDiffer++
			}
		}
	} else {
		tracesDiffer = -1
	}

	// Decode fidelity: the FACTORY projection of the same decoded raw
	// records must reproduce the archived Factory view's logs, traces and
	// metric planes byte for byte.
	var obsMetrics struct {
		Capture dcRealRawCapture      `json:"capture"`
		Records []brainview.RawSeries `json:"records"`
	}
	if err := json.Unmarshal(entries[EntryObsMetrics], &obsMetrics); err != nil {
		t.Fatal(err)
	}
	factoryAgain, err := brainview.Build(brainview.Input{
		Window:  fv.Window,
		Logs:    brainview.LogInput{Capture: logs.Capture.capture(), Lines: lines},
		Metrics: brainview.MetricInput{Capture: obsMetrics.Capture.capture(), Series: obsMetrics.Records},
		Traces:  brainview.TraceInput{Capture: traces.Capture.capture(), Spans: traces.Records},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, pair := range map[string][2]any{"logs": {fv.Logs, factoryAgain.Logs}, "traces": {fv.Traces, factoryAgain.Traces},
		"metrics": {fv.Metrics, factoryAgain.Metrics}} {
		x, _ := json.Marshal(pair[0])
		y, _ := json.Marshal(pair[1])
		if !bytes.Equal(x, y) {
			t.Fatalf("decode fidelity: the FACTORY projection of the archived raw %s is not the archived view's", name)
		}
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	type rec struct {
		Schema      string                `json:"schema"`
		Profile     brainview.Profile     `json:"profile"`
		Window      brainview.Window      `json:"window"`
		MetricsFrom time.Time             `json:"metrics_from"`
		Capture     dcRealRawCapture      `json:"capture"`
		Records     []brainview.RawSeries `json:"records"`
	}
	if err := enc.Encode(rec{Schema: "arena.episodeharness.observation.brain-metrics-5s.v1", Profile: brainview.ProfileBrain5S,
		Window: fv.Window, MetricsFrom: from.UTC(), Capture: dcRealRawCapture{Status: string(brainview.CaptureComplete)},
		Records: series}); err != nil {
		t.Fatal(err)
	}
	record := bytes.TrimRight(buf.Bytes(), "\n")
	entries[EntryBrainView5s], entries[EntryObsBrainMetrics5s] = view, record

	factoryTotal, brainTotal := int64(0), int64(len(view)+len(record))
	for k, v := range entries {
		if k != EntryBrainView5s && k != EntryObsBrainMetrics5s {
			factoryTotal += int64(len(v))
		}
	}
	if err := EpisodeArchiveContract.admit(entries); err != nil {
		t.Fatalf("the archive contract refuses the dual-cadence entries (the runner would drop the Brain plane): %v", err)
	}
	archive, _, err := buildArchive(m.EpisodeID, m.TruthSeal, entries)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(archive)) > EpisodeArchiveContract.MaxArchiveBytes {
		t.Fatalf("compressed archive %d over the contract (the runner would drop the Brain plane)", len(archive))
	}
	sha := sumHex(archive)
	if _, err := verifyArchiveBytes(m.EpisodeID, archive, sha, EpisodeArchiveContract, retainNothing); err != nil {
		t.Fatal(err)
	}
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
	maxEntry := ""
	maxEntryBytes := 0
	for k, v := range entries {
		if len(v) > maxEntryBytes {
			maxEntry, maxEntryBytes = k, len(v)
		}
	}
	sizes := map[string]any{
		"episode_id": m.EpisodeID, "archive_bytes_72427b7": len(raw), "archive_bytes_dual": len(archive),
		"uncompressed_factory_entries_bytes": factoryTotal, "uncompressed_brain_plane_bytes": brainTotal,
		"brainview_5s_bytes": len(view), "brain_metrics_5s_record_bytes": len(record),
		"brainview_15s_bytes": len(entries[EntryBrainView]), "largest_entry": maxEntry, "largest_entry_bytes": maxEntryBytes,
		"contract_max_entry_bytes": EpisodeArchiveContract.MaxEntryBytes, "contract_max_total_bytes": EpisodeArchiveContract.MaxTotalBytes,
		"contract_max_archive_bytes": EpisodeArchiveContract.MaxArchiveBytes,
		"brain5s_metric_series":      len(built.Metrics), "factory_metric_series": len(fv.Metrics),
		"logs_15s": len(fv.Logs), "logs_5s": len(built.Logs), "logs_records_differing": logsDiffer,
		"traces_15s": len(fv.Traces), "traces_5s": len(built.Traces), "traces_records_differing": tracesDiffer,
		"logs_plane_identical": bytes.Equal(fl, bl), "traces_plane_identical": bytes.Equal(ft, bt),
	}
	sb, _ := json.MarshalIndent(sizes, "", " ")
	for name, b := range map[string][]byte{archiveFile: archive, sidecarFile: sidecarBytes(sha), markerFile: marker,
		"brainview-5s.json": view, "SIZES.json": sb} {
		if err := os.WriteFile(filepath.Join(out, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(out, "BRAINVIEW-5S.sha256"), []byte(sumHex(view)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", m.EpisodeID, sb)
}
