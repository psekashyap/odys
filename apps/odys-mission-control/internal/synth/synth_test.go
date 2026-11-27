package synth

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// TestDeterministic: the same options give byte-identical bundles.
func TestDeterministic(t *testing.T) {
	a, b := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	ida, err := WriteBundle(a, Default)
	if err != nil {
		t.Fatal(err)
	}
	idb, err := WriteBundle(b, Default)
	if err != nil {
		t.Fatal(err)
	}
	if ida != idb {
		t.Fatalf("bundle ids differ: %s vs %s", ida, idb)
	}
	sa, _ := os.ReadFile(filepath.Join(a, "brain", "SHA256SUMS"))
	sb, _ := os.ReadFile(filepath.Join(b, "brain", "SHA256SUMS"))
	if string(sa) != string(sb) {
		t.Fatal("brain partitions differ")
	}
}

// TestLabeledAndBalanced: every synthetic bundle is labeled and holds whole
// cases with one window shape for both arms.
func TestLabeledAndBalanced(t *testing.T) {
	eps, man := Generate(Default)
	if !man.Synthetic || len(eps) != 2 || len(man.Cases) != 1 || len(man.Cases[0].Episodes) != 2 {
		t.Fatalf("manifest %+v", man)
	}
	if eps[0].Brain.Window != eps[1].Brain.Window {
		t.Fatal("arms differ in window shape")
	}
	for _, e := range eps {
		if e.Eval.OriginKind != "SYNTHETIC_FIXTURE" {
			t.Fatal("unlabeled evaluator record")
		}
	}
}

// TestFaultIsVisibleOnlyInValues: the fault episode differs from the
// healthy one in measured values, not in structure.
func TestFaultIsVisibleOnlyInValues(t *testing.T) {
	eps, _ := Generate(Default)
	peak := func(ep brainplane.Episode, svc string) float64 {
		best := 0.0
		for _, s := range brainplane.DeriveHealth(ep).Services {
			if s.Service != svc {
				continue
			}
			for _, v := range s.ErrorRatio {
				if v != nil && *v > best {
					best = *v
				}
			}
		}

		return best
	}
	target := eps[1].Eval.Truth.Experiment.TargetService
	if h, f := peak(eps[0].Brain, target), peak(eps[1].Brain, target); !(f > 10*h && f > 0.1) {
		t.Fatalf("target %s error ratio healthy %.4f fault %.4f", target, h, f)
	}
}

// TestEveryVariantIsArenaValid: each generator variant produces episodes the
// tightened arena-parity validator accepts, and they survive a strict JSON
// round trip (DTO, validator and generator stay mutually consistent).
func TestEveryVariantIsArenaValid(t *testing.T) {
	for _, o := range []Options{Default, CanaryOptions, LargeOptions} {
		eps, _ := Generate(o)
		for _, e := range eps {
			e.Brain.Origin = brainplane.Origin{Kind: "SYNTHETIC_FIXTURE", BrainViewSchema: brainplane.BrainViewSchema, BrainViewSHA256: strings.Repeat("0", 64)}
			if err := brainplane.Validate(e.Brain); err != nil {
				t.Fatalf("%s %s: %v", o.Name, e.Brain.EpisodeID, err)
			}
			b, err := marshal(e.Brain)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := brainplane.Decode(b); err != nil {
				t.Fatalf("%s round trip: %v", o.Name, err)
			}
			for _, d := range e.Brain.Kubernetes.Deployments {
				if d.Revision == nil || d.Available != "True" || d.Progressing != "True" {
					t.Fatalf("%s deployment %+v", o.Name, d)
				}
			}
		}
	}
}

// TestStressStreams: the streaming stress generator writes a bundle the
// Brain plane opens, with every request logged and about SampleRatio of
// the traces recorded, and an evidence tree whose streamed BrainViews the
// exporter verifies canonical and projects.
func TestStressStreams(t *testing.T) {
	small := Stress{Name: "stress-test", Seed: 7, Services: 29, TracesPerStep: 4, SampleRatio: 0.5}
	dir := filepath.Join(t.TempDir(), "b")
	if _, err := WriteStressBundle(dir, small); err != nil {
		t.Fatal(err)
	}
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := http.NewServeMux()
	s.Register(m)
	code, b := testkitGet(m, "/api/v1/brain/episodes")
	if code != 200 {
		t.Fatal(code)
	}
	var list struct {
		Data brainplane.EpisodeList `json:"data"`
	}
	_ = json.Unmarshal(b, &list)
	for _, ep := range list.Data.Episodes {
		_, b := testkitGet(m, "/api/v1/brain/episodes/"+ep.EpisodeID+"/summary")
		var sum struct {
			Data brainplane.Summary `json:"data"`
		}
		_ = json.Unmarshal(b, &sum)
		if len(sum.Data.Services) != 30 || sum.Data.Spans == 0 || sum.Data.LogRecords < sum.Data.Spans*3/2 {
			t.Fatalf("stress episode: %+v", sum.Data)
		}
	}
	ev, err := WriteStressEvidence(filepath.Join(t.TempDir(), "ev"), small)
	if err != nil {
		t.Fatal(err)
	}
	if ev.CaseRoot == "" {
		t.Fatal("no case root")
	}
}

// TestArenaViewWriterIsCanonical: the streaming view encoder writes the
// bytes MarshalArenaView writes.
func TestArenaViewWriterIsCanonical(t *testing.T) {
	eps, _ := Generate(Default)
	v := arenaView(eps[1].Brain, slotWindow(Default, 1))
	want, err := brainplane.MarshalArenaView(v)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	aw := brainplane.NewArenaViewWriter(&buf, v.SchemaVersion, v.Window, v.Completeness)
	logs := append([]brainplane.ArenaLogRecord{}, v.Logs...)
	brainplane.SortArenaLogs(logs)
	spans := append([]brainplane.ArenaSpan{}, v.Traces...)
	brainplane.SortArenaSpans(spans)
	metrics, kube := brainplane.CanonicalArenaParts(v)
	for _, l := range logs {
		_ = aw.Log(l)
	}
	for _, m := range metrics {
		_ = aw.Metric(m)
	}
	for _, s := range spans {
		_ = aw.Span(s)
	}
	for _, p := range kube.Pods {
		_ = aw.Pod(p)
	}
	for _, d := range kube.Deployments {
		_ = aw.Deployment(d)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("streamed view differs from MarshalArenaView (%d vs %d bytes)", buf.Len(), len(want))
	}
	if err := brainplane.NewArenaViewWriter(io.Discard, "x", v.Window, v.Completeness).Span(spans[0]); err != nil {
		t.Fatal(err)
	}
	aw = brainplane.NewArenaViewWriter(io.Discard, "x", v.Window, v.Completeness)
	_ = aw.Span(spans[0])
	if aw.Log(logs[0]) == nil {
		t.Fatal("a log after the trace section was accepted")
	}
}

func testkitGet(h http.Handler, path string) (int, []byte) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

	return rec.Code, rec.Body.Bytes()
}
