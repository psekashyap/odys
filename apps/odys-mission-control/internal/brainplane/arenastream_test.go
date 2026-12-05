package brainplane_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// class reduces a verdict to what the CP6 reader maps to a category.
func class(err error) string {
	switch {
	case err == nil:
		return "VALID"
	case errors.Is(err, brainplane.ErrArenaViewSchema):
		return "SCHEMA"
	case errors.Is(err, brainplane.ErrArenaViewInvalid):
		return "INVALID"
	case errors.Is(err, brainplane.ErrElementTooLarge):
		return "RESOURCE_LIMIT"
	}

	return "OTHER:" + err.Error()
}

func canonicalView(t testing.TB) []byte {
	t.Helper()
	b, err := brainplane.MarshalArenaView(archivetest.View())
	if err != nil {
		t.Fatal(err)
	}

	return b
}

// mutations of a canonical view: each changes the verdict class of the
// whole-view decoder in a specific way, or not at all.
func mutations(base []byte) map[string][]byte {
	rep := func(old, new string) []byte { return bytes.Replace(base, []byte(old), []byte(new), 1) }
	var v map[string]json.RawMessage
	_ = json.Unmarshal(base, &v)
	reorder, _ := json.Marshal(v) // map order: keys sorted alphabetically
	var logs []json.RawMessage
	_ = json.Unmarshal(v["logs"], &logs)
	swapped := base
	if len(logs) > 1 {
		a, b := string(logs[0]), string(logs[1])
		swapped = bytes.Replace(base, []byte(a+","+b), []byte(b+","+a), 1)
	}
	out := map[string][]byte{
		"canonical":                 base,
		"trailing newline":          append(append([]byte{}, base...), '\n'),
		"trailing data":             append(append([]byte{}, base...), []byte(`{}`)...),
		"leading space":             append([]byte(" "), base...),
		"inner space":               rep(`"logs":[`, `"logs": [`),
		"truncated":                 base[:len(base)/2],
		"empty":                     {},
		"not an object":             []byte(`[]`),
		"schema v2":                 rep(`"arena.brainview.v1"`, `"arena.brainview.v2"`),
		"schema v2 + unknown field": rep(`"arena.brainview.v1"`, `"arena.brainview.v2","extra":1`),
		"schema v2 + unsorted logs": bytes.Replace(swapped, []byte(`"arena.brainview.v1"`), []byte(`"arena.brainview.v2"`), 1),
		"schema v2 + bad type":      bytes.Replace(rep(`"arena.brainview.v1"`, `"arena.brainview.v2"`), []byte(`"logs":[`), []byte(`"logs":7,"x":[`), 1),
		"unknown top-level field":   rep(`"schema_version"`, `"extra":1,"schema_version"`),
		"unknown element field":     rep(`"event":`, `"extra":1,"event":`),
		"keys reordered":            reorder,
		"duplicate key":             rep(`"logs":[`, `"logs":[],"logs":[`),
		"null logs":                 rep(`"logs":[`, `"logs":null,"x":[`),
		"logs swapped":              swapped,
		"html-escaped string":       rep(`"svc-`, `"svc-`),
		"wrong element type":        rep(`"logs":[`, `"logs":[1,`),
		"number spelling":           rep(`"count":1`, `"count":1.0`),
		"window inverted":           rep(`"window":{"start":`, `"window":{"end":"2000-01-01T00:00:00Z","start":`),
		"bad completeness status":   rep(`"status":"COMPLETE"`, `"status":"PARTIAL"`),
		"invalid service name":      rep(`"service":"svc-`, `"service":"SVC-`),
		"timestamp other zone":      rep(`Z"`, `+00:00"`),
		"missing kubernetes":        rep(`,"kubernetes":`, `,"kubernetes_x":`),
	}

	return out
}

// TestStreamMatchesWholeDecode: the streaming verifier reaches the
// whole-view decoder's verdict class on every mutation, and on valid input
// it rebuilds exactly the decoded view and digests exactly the input.
func TestStreamMatchesWholeDecode(t *testing.T) {
	base := canonicalView(t)
	for name, b := range mutations(base) {
		_, wholeErr := brainplane.DecodeArenaView(b)
		var sink brainplane.CollectSink
		sum, streamErr := brainplane.VerifyArenaStream(bytes.NewReader(b), &sink, 0)
		if class(wholeErr) != class(streamErr) {
			t.Errorf("%s: whole %s (%v), stream %s (%v)", name, class(wholeErr), wholeErr, class(streamErr), streamErr)
			continue
		}
		h := sha256.Sum256(b)
		if sum.SHA256 != hex.EncodeToString(h[:]) || sum.Bytes != int64(len(b)) {
			t.Errorf("%s: stream digest %s over %d bytes, want %x over %d", name, sum.SHA256, sum.Bytes, h, len(b))
		}
		if wholeErr == nil {
			want, _ := brainplane.DecodeArenaView(b)
			if !reflect.DeepEqual(want, sink.View) {
				t.Errorf("%s: streamed elements differ from the decoded view", name)
			}
		}
	}
}

func TestStreamElementBudget(t *testing.T) {
	base := canonicalView(t)
	_, err := brainplane.VerifyArenaStream(bytes.NewReader(base), nil, 64)
	if !errors.Is(err, brainplane.ErrElementTooLarge) {
		t.Fatalf("an element above the budget: %v", err)
	}
	if _, err := brainplane.VerifyArenaStream(bytes.NewReader(base), nil, 0); err != nil {
		t.Fatalf("default budget: %v", err)
	}
	if !strings.Contains(err.Error(), "64 bytes") {
		t.Fatalf("budget not named: %v", err)
	}
}

// FuzzArenaStream: on any input the two verifiers agree on the verdict
// class (an element over the streaming budget is the one allowed
// difference: RESOURCE_LIMIT is an operational refusal).
func FuzzArenaStream(f *testing.F) {
	for _, b := range mutations(canonicalView(f)) {
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, wholeErr := brainplane.DecodeArenaView(b)
		_, streamErr := brainplane.VerifyArenaStream(bytes.NewReader(b), nil, 1<<20)
		if class(streamErr) == "RESOURCE_LIMIT" {
			return
		}
		if class(wholeErr) != class(streamErr) {
			t.Fatalf("whole %s (%v), stream %s (%v)", class(wholeErr), wholeErr, class(streamErr), streamErr)
		}
	})
}

// nopSink keeps nothing.
type nopSink struct{}

func (nopSink) Header(string, brainplane.ArenaWindow, brainplane.ArenaCompleteness) error { return nil }
func (nopSink) Log(brainplane.ArenaLogRecord) error                                       { return nil }
func (nopSink) Metric(brainplane.ArenaMetricSeries) error                                 { return nil }
func (nopSink) Span(brainplane.ArenaSpan) error                                           { return nil }
func (nopSink) Pod(brainplane.ArenaPodStatus) error                                       { return nil }
func (nopSink) Deployment(brainplane.ArenaDeploymentStatus) error                         { return nil }
func (nopSink) Event(brainplane.ArenaKubernetesEvent) error                               { return nil }
func (nopSink) Rollout(brainplane.ArenaRollout) error                                     { return nil }

// repeat yields n copies of pattern without materializing them.
type repeat struct {
	pattern []byte
	n, off  int64
}

func (r *repeat) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, io.EOF
	}
	k := 0
	for k < len(p) && r.n > 0 {
		c := copy(p[k:], r.pattern[r.off:])
		k += c
		r.off += int64(c)
		if r.off == int64(len(r.pattern)) {
			r.off, r.n = 0, r.n-1
		}
	}

	return k, nil
}

// TestLargeTrailingDataIsBounded: tens of MiB after the view (whitespace,
// whitespace then malformed bytes, a closing bracket then whitespace) reach
// the whole decoder's verdict, the digest covers every byte, and the scan
// holds a fixed buffer, never the tail.
func TestLargeTrailingDataIsBounded(t *testing.T) {
	view, err := brainplane.MarshalArenaView(archivetest.View())
	if err != nil {
		t.Fatal(err)
	}
	const tail = 64 << 20
	cases := []struct {
		name   string
		prefix string
		unit   string
		strict bool // ErrArenaViewInvalid "trailing data" (strict), else non-canonical
	}{
		{"whitespace", "", " \n\t\r", false},
		{"whitespace then malformed", " \n", "\x00garbage{[", true},
		{"malformed", "x", "\xff\xfe", true},
		{"bracket then whitespace", "]", "  ", false},
		{"brace then garbage", "}", "zz", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := func() io.Reader {
				return io.MultiReader(bytes.NewReader(view), strings.NewReader(c.prefix), &repeat{pattern: []byte(c.unit), n: tail / int64(len(c.unit))})
			}
			h := sha256.New()
			total, _ := io.Copy(h, src())
			// the whole decoder's verdict on a small instance of the same shape
			small := append(append(append([]byte{}, view...), c.prefix...), bytes.Repeat([]byte(c.unit), 4)...)
			_, wholeErr := brainplane.DecodeArenaView(small)
			if !errors.Is(wholeErr, brainplane.ErrArenaViewInvalid) || strings.Contains(wholeErr.Error(), "trailing data") != c.strict {
				t.Fatalf("whole decoder on the small instance: %v", wholeErr)
			}

			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			sum, err := brainplane.VerifyArenaStream(src(), nopSink{}, 0)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, brainplane.ErrArenaViewInvalid) || strings.Contains(err.Error(), "trailing data") != c.strict {
				t.Fatalf("stream verdict %v differs from the whole decoder's %v", err, wholeErr)
			}
			if sum.Bytes != total || sum.SHA256 != hex.EncodeToString(h.Sum(nil)) {
				t.Fatalf("digest covers %d of %d bytes", sum.Bytes, total)
			}
			alloc := after.TotalAlloc - before.TotalAlloc
			t.Logf("%d MiB tail: %d KiB allocated in total", tail>>20, alloc>>10)
			if alloc > 4<<20 {
				t.Fatalf("a %d MiB tail allocated %d bytes", tail>>20, alloc)
			}
		})
	}
}

// TestViewUnknownKeyRefused (docs/PHASE-H-FIX.md, item 3, P28/P43): the
// view an export serves is the CP6 archive's BRAIN member, streamed through
// this verifier (ArenaProjector) and the whole-view decoder; a key the
// arena.brainview.v1 schema does not define, at the top level or inside a
// log record, a sample or a Kubernetes snapshot, refuses the view, so a
// time key under a parent of any name cannot reach the Brain partition
// through the view.
func TestViewUnknownKeyRefused(t *testing.T) {
	base := canonicalView(t)
	at := `{"at":"2026-10-01T12:00:15Z"}`
	for name, edit := range map[string][2]string{
		"top level":          {`{"schema_version":`, `{"x":` + at + `,"schema_version":`},
		"truth-named parent": {`{"schema_version":`, `{"fault":` + at + `,"schema_version":`},
		"inside a log":       {`"event":"request_complete"`, `"x":` + at + `,"event":"request_complete"`},
		"inside a sample":    {`"value":20`, `"value":20,"x":` + at},
		"inside a pod":       {`"workload":"svc-a","pod"`, `"x":` + at + `,"workload":"svc-a","pod"`},
	} {
		b := bytes.Replace(base, []byte(edit[0]), []byte(edit[1]), 1)
		if bytes.Equal(b, base) {
			t.Fatalf("%s: edit did not apply", name)
		}
		if _, err := brainplane.VerifyArenaStream(bytes.NewReader(b), nil, 0); !errors.Is(err, brainplane.ErrArenaViewInvalid) {
			t.Errorf("%s: stream verifier: %v", name, err)
		}
		if _, err := brainplane.DecodeArenaView(b); !errors.Is(err, brainplane.ErrArenaViewInvalid) {
			t.Errorf("%s: whole-view decoder: %v", name, err)
		}
	}
}
