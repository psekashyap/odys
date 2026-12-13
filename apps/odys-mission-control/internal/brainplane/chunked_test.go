package brainplane_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// chunked writes the Default synthetic bundle with tiny chunks and sort
// runs, so every multi-chunk and external-merge path is exercised, and
// returns it with the in-memory episodes it was written from.
func chunked(t *testing.T) (string, map[string]brainplane.Episode) {
	t.Helper()
	defer brainplane.SetLimits(97, 101, 1<<30)()
	dir := filepath.Join(t.TempDir(), "bundle")
	if _, err := synth.WriteBundle(dir, synth.Default); err != nil {
		t.Fatal(err)
	}
	eps, _ := synth.Generate(synth.Default)
	out := map[string]brainplane.Episode{}
	for _, e := range eps {
		out[e.Brain.EpisodeID] = e.Brain
	}

	return dir, out
}

type env[T any] struct {
	State string `json:"state"`
	Data  T      `json:"data"`
}

func get[T any](t *testing.T, h http.Handler, path string) T {
	t.Helper()
	code, b := testkit.Get(t, h, path, "")
	if code != 200 {
		t.Fatalf("%s: %d %s", path, code, b)
	}
	var e env[T]
	if err := json.Unmarshal(b, &e); err != nil {
		t.Fatal(err)
	}

	return e.Data
}

func mux(t *testing.T, s *brainplane.Store) http.Handler {
	m := http.NewServeMux()
	s.Register(m)
	t.Cleanup(func() { s.Close() })

	return m
}

func spanLess(a, b brainplane.Span) bool {
	if a.StartS != b.StartS {
		return a.StartS < b.StartS
	}
	if a.TraceID != b.TraceID {
		return a.TraceID < b.TraceID
	}

	return a.SpanID < b.SpanID
}

// pages walks every page of a query and returns the records in order.
func pages[T any](t *testing.T, h http.Handler, base string, records func(any) ([]T, string)) []T {
	t.Helper()
	var all []T
	cursor := ""
	for i := 0; ; i++ {
		if i > 10000 {
			t.Fatal("pagination does not terminate")
		}
		p := base
		if cursor != "" {
			p += "&cursor=" + cursor
		}
		var next string
		var recs []T
		if strings.Contains(base, "/logs?") {
			pg := get[brainplane.LogPage](t, h, p)
			recs, next = records(pg)
		} else {
			pg := get[brainplane.SpanPage](t, h, p)
			recs, next = records(pg)
		}
		all = append(all, recs...)
		if next == "" {
			return all
		}
		cursor = next
	}
}

func logRecs(v any) ([]brainplane.LogRecord, string) {
	p := v.(brainplane.LogPage)
	return p.Records, p.NextCursor
}

func spanRecs(v any) ([]brainplane.Span, string) {
	p := v.(brainplane.SpanPage)
	return p.Spans, p.NextCursor
}

func reversed[T any](s []T) []T {
	out := append([]T{}, s...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}

	return out
}

// TestChunkedEpisodeServesTheWholeEpisode: every record, derivation and
// page served from chunks equals the in-memory episode it was written from.
func TestChunkedEpisodeServesTheWholeEpisode(t *testing.T) {
	dir, want := chunked(t)
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	defer brainplane.SetLimits(brainplane.ChunkRecords, 1<<20, 7)() // tiny scan budget: pages resume mid-range
	for id, ep := range want {
		files, _ := filepath.Glob(filepath.Join(dir, "brain", "episodes", id, "*-*.json"))
		if len(files) < 20 {
			t.Fatalf("%s: only %d chunk files", id, len(files))
		}
		base := "/api/v1/brain/episodes/" + id
		logs := append([]brainplane.LogRecord{}, ep.Logs...)
		sort.SliceStable(logs, func(i, j int) bool { return logs[i].TS < logs[j].TS })
		spans := append([]brainplane.Span{}, ep.Spans...)
		sort.SliceStable(spans, func(i, j int) bool { return spanLess(spans[i], spans[j]) })

		if got := pages(t, h, base+"/logs?limit=50", logRecs); !reflect.DeepEqual(got, logs) {
			t.Fatalf("%s: ascending log pages differ (%d vs %d)", id, len(got), len(logs))
		}
		if got := pages(t, h, base+"/logs?limit=43&order=desc", logRecs); !reflect.DeepEqual(got, reversed(logs)) {
			t.Fatalf("%s: descending log pages differ", id)
		}
		if got := pages(t, h, base+"/spans?limit=61", spanRecs); !reflect.DeepEqual(got, spans) {
			t.Fatalf("%s: span pages differ (%d vs %d)", id, len(got), len(spans))
		}

		// time ranges, filters and the range total
		from, to := 233.5, 401.25
		var inRange, filtered []brainplane.LogRecord
		svc := logs[len(logs)/2].Service
		for _, l := range logs {
			if l.TS >= from && l.TS <= to {
				inRange = append(inRange, l)
				if l.Service == svc && l.Event == "request_complete" {
					filtered = append(filtered, l)
				}
			}
		}
		q := fmt.Sprintf("%s/logs?from_s=%g&to_s=%g&limit=1000", base, from, to)
		if got := pages(t, h, q, logRecs); !reflect.DeepEqual(got, inRange) {
			t.Fatalf("%s: range page differs", id)
		}
		if pg := get[brainplane.LogPage](t, h, q); pg.Total != len(inRange) {
			t.Fatalf("%s: range total %d, want %d", id, pg.Total, len(inRange))
		}
		if got := pages(t, h, q+"&service="+svc+"&event=request_complete", logRecs); !reflect.DeepEqual(got, filtered) {
			t.Fatalf("%s: filtered page differs (%d vs %d)", id, len(got), len(filtered))
		}
		needle := logs[17].SpanID
		if got := pages(t, h, base+"/logs?limit=1000&q="+strings.ToUpper(needle[:10]), logRecs); len(got) == 0 || got[0].SpanID != needle {
			t.Fatalf("%s: q filter missed %s", id, needle)
		}
		var errSpans []brainplane.Span
		for _, sp := range spans {
			if sp.Status == "ERROR" {
				errSpans = append(errSpans, sp)
			}
		}
		if got := pages(t, h, base+"/spans?status=ERROR", spanRecs); !reflect.DeepEqual(got, errSpans) {
			t.Fatalf("%s: status filter differs", id)
		}

		// trace lookup through the trace-ordered index
		for _, k := range []int{0, len(spans) / 3, len(spans) - 1} {
			tr := spans[k].TraceID
			var wantTrace []brainplane.Span
			for _, sp := range spans {
				if sp.TraceID == tr {
					wantTrace = append(wantTrace, sp)
				}
			}
			sort.SliceStable(wantTrace, func(i, j int) bool { return wantTrace[i].StartS < wantTrace[j].StartS })
			got := get[brainplane.SpanPage](t, h, base+"/traces/"+tr)
			if got.Total != len(wantTrace) || !reflect.DeepEqual(got.Spans, wantTrace) {
				t.Fatalf("%s: trace %s: %d spans, want %d", id, tr, got.Total, len(wantTrace))
			}
		}
		if code, _ := testkit.Get(t, h, base+"/traces/"+strings.Repeat("f", 32), ""); code != 404 {
			t.Fatalf("unknown trace: %d", code)
		}

		// derivations computed from the chunks equal the whole-episode ones
		if got := get[brainplane.Topology](t, h, base+"/topology"); !reflect.DeepEqual(got, brainplane.DeriveTopology(ep)) {
			t.Fatalf("%s: topology differs", id)
		}
		if got := get[brainplane.Quality](t, h, base+"/quality"); !reflect.DeepEqual(got, brainplane.DeriveQuality(ep)) {
			t.Fatalf("%s: quality differs", id)
		}
		hw, _ := json.Marshal(brainplane.DeriveHealth(ep))
		hg, _ := json.Marshal(get[brainplane.Health](t, h, base+"/health"))
		if !bytes.Equal(hw, hg) {
			t.Fatalf("%s: health differs", id)
		}
		sum := get[brainplane.Summary](t, h, base+"/summary")
		if sum.LogRecords != len(ep.Logs) || sum.Spans != len(ep.Spans) || sum.MetricSeries != len(ep.Metrics) {
			t.Fatalf("%s: summary counts %+v", id, sum)
		}
	}
}

// TestBidirectionalPages: a list anchored mid-range loads forward through
// next_cursor and backward through prev_cursor (order=desc); together the
// pages are the whole range exactly once, in order.
func TestBidirectionalPages(t *testing.T) {
	dir, want := chunked(t)
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	for id, ep := range want {
		logs := append([]brainplane.LogRecord{}, ep.Logs...)
		sort.SliceStable(logs, func(i, j int) bool { return logs[i].TS < logs[j].TS })
		base := "/api/v1/brain/episodes/" + id + "/logs?limit=37"
		first := get[brainplane.LogPage](t, h, base+"&at_s=300")
		fwd := append([]brainplane.LogRecord{}, first.Records...)
		for next := first.NextCursor; next != ""; {
			pg := get[brainplane.LogPage](t, h, base+"&cursor="+next)
			fwd = append(fwd, pg.Records...)
			next = pg.NextCursor
		}
		var back []brainplane.LogRecord
		for prev := first.PrevCursor; prev != ""; {
			pg := get[brainplane.LogPage](t, h, base+"&order=desc&cursor="+prev)
			back = append(back, pg.Records...)
			prev = pg.NextCursor
		}
		got := append(reversed(back), fwd...)
		if !reflect.DeepEqual(got, logs) {
			t.Fatalf("%s: bidirectional pages hold %d of %d records", id, len(got), len(logs))
		}
		if len(back) == 0 || len(fwd) == 0 {
			t.Fatalf("%s: anchor at 300 s split nothing (%d back, %d forward)", id, len(back), len(fwd))
		}
		// an anchor at the end of the range has nothing ahead, but resumes
		// backwards from the range's last record
		end := get[brainplane.LogPage](t, h, base+"&from_s=100&to_s=200&at_s=200")
		if len(end.Records) != 0 || end.NextCursor != "" || end.PrevCursor == "" {
			t.Fatalf("%s: anchor at the range end: %d records, next %q, prev %q", id, len(end.Records), end.NextCursor, end.PrevCursor)
		}
		pg := get[brainplane.LogPage](t, h, base+"&from_s=100&to_s=200&order=desc&cursor="+end.PrevCursor)
		if len(pg.Records) == 0 || pg.Records[0].TS > 200 {
			t.Fatalf("%s: resuming backwards from the range end gave %d records", id, len(pg.Records))
		}
	}
}

// TestPageCursorBounds: a cursor outside the requested range ends the
// scan; a malformed cursor, or one that names no record, is refused.
func TestPageCursorBounds(t *testing.T) {
	dir, want := chunked(t)
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	for id := range want {
		base := "/api/v1/brain/episodes/" + id
		// the cursor of the second record, used on a range that starts later
		first := get[brainplane.LogPage](t, h, base+"/logs?limit=1")
		if !regexp.MustCompile(`^[0-9]{1,10}\.[0-9]{1,6}$`).MatchString(first.NextCursor) {
			t.Fatalf("cursor %q is not <t_ms>.<seq>", first.NextCursor)
		}
		pg := get[brainplane.LogPage](t, h, base+"/logs?from_s=600&cursor="+first.NextCursor)
		if len(pg.Records) != 0 || pg.NextCursor != "" {
			t.Fatalf("cursor before the range served %d records", len(pg.Records))
		}
		// resuming at the cursor serves exactly the record it names
		again := get[brainplane.LogPage](t, h, base+"/logs?limit=2")
		named := get[brainplane.LogPage](t, h, base+"/logs?limit=1&cursor="+first.NextCursor)
		if len(named.Records) != 1 || !reflect.DeepEqual(named.Records[0], again.Records[1]) {
			t.Fatalf("cursor %s does not resume at the second record", first.NextCursor)
		}
		ms, seq, _ := strings.Cut(first.NextCursor, ".")
		for _, c := range []string{
			"0", "1234567890", "12.1234567", "-1.0", "1.-1", "a.b", // malformed
			ms + "." + seq + "9999", // seq beyond the records of that millisecond
			"9999999999.0",          // after every record
			ms + "1." + seq,         // a millisecond holding no record (most likely)
		} {
			if code, body := testkit.Get(t, h, base+"/logs?cursor="+c, ""); code != 400 {
				t.Fatalf("cursor %q: %d %s", c, code, body)
			}
		}
		if code, _ := testkit.Get(t, h, base+"/logs?order=sideways", ""); code != 400 {
			t.Fatalf("bad order: %d", code)
		}
		if code, _ := testkit.Get(t, h, base+"/logs?q=%3Cscript%3E", ""); code != 400 {
			t.Fatalf("bad q: %d", code)
		}
		if code, _ := testkit.Get(t, h, base+"/spans?status=BROKEN", ""); code != 400 {
			t.Fatalf("bad status: %d", code)
		}
	}
}

// TestChunkCacheIsBounded: walking every chunk through a cache that holds
// only a few never keeps more than its bound, and evicts.
func TestChunkCacheIsBounded(t *testing.T) {
	dir, want := chunked(t)
	const bound = 3 * 97 * 400
	s, err := brainplane.OpenWith(dir, true, brainplane.OpenOptions{ChunkCacheBytes: bound})
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	for id := range want {
		pages(t, h, "/api/v1/brain/episodes/"+id+"/logs?limit=1000", logRecs)
		pages(t, h, "/api/v1/brain/episodes/"+id+"/spans?limit=2000", spanRecs)
		used, max, _, _, misses, evictions := s.CacheStats()
		if used > max || max != bound || misses == 0 || evictions == 0 {
			t.Fatalf("cache used %d of %d, %d misses, %d evictions", used, max, misses, evictions)
		}
	}
}

// reseal rewrites brain/SHA256SUMS and BUNDLE.json after a deliberate
// change, so only the chunked format's own checks can catch it.
func reseal(t *testing.T, dir string) {
	t.Helper()
	reindex(t, dir)
	resealOnly(t, dir)
}

// reindex rewrites every episode's chunk-index digests from its chunk
// files, so a mutated chunk is caught by the check under test, not by its
// digest.
func reindex(t *testing.T, dir string) {
	t.Helper()
	eps, _ := filepath.Glob(filepath.Join(dir, "brain", "episodes", "ep-*"))
	for _, ep := range eps {
		if fi, err := os.Stat(ep); err != nil || !fi.IsDir() {
			continue
		}
		digest := func(name string) string {
			b, err := os.ReadFile(filepath.Join(ep, name))
			if err != nil {
				return ""
			}
			s := sha256.Sum256(b)
			return hex.EncodeToString(s[:])
		}
		editJSON(t, filepath.Join(ep, "EPISODE.json"), func(h *brainplane.EpisodeHeader) {
			for i := range h.LogChunks {
				h.LogChunks[i].SHA256 = digest(brainplane.ChunkName(brainplane.PlaneLogs, i))
			}
			for i := range h.SpanChunks {
				h.SpanChunks[i].SHA256 = digest(brainplane.ChunkName(brainplane.PlaneSpans, i))
			}
			for i := range h.TraceChunks {
				h.TraceChunks[i].SHA256 = digest(brainplane.ChunkName(brainplane.PlaneTraces, i))
			}
		})
	}
}

// resealOnly rewrites brain/SHA256SUMS and BUNDLE.json, leaving the chunk
// indexes as they are.
func resealOnly(t *testing.T, dir string) {
	t.Helper()
	brain := filepath.Join(dir, "brain")
	var names []string
	err := filepath.Walk(brain, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() && fi.Name() != "SHA256SUMS" {
			rel, _ := filepath.Rel(brain, p)
			names = append(names, filepath.ToSlash(rel))
		}

		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	var sums strings.Builder
	for _, n := range names {
		b, _ := os.ReadFile(filepath.Join(brain, n))
		s := sha256.Sum256(b)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(s[:]), n)
	}
	_ = os.WriteFile(filepath.Join(brain, "SHA256SUMS"), []byte(sums.String()), 0o644)
	var d bundle.Descriptor
	raw, _ := os.ReadFile(filepath.Join(dir, "BUNDLE.json"))
	_ = json.Unmarshal(raw, &d)
	s := sha256.Sum256([]byte(sums.String()))
	d.Partitions.Brain = hex.EncodeToString(s[:])
	raw, _ = json.MarshalIndent(d, "", " ")
	_ = os.WriteFile(filepath.Join(dir, "BUNDLE.json"), append(raw, '\n'), 0o644)
}

func editJSON[T any](t *testing.T, p string, f func(*T)) {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	f(&v)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	_ = os.WriteFile(p, buf.Bytes(), 0o644)
}

// TestChunkedRefusals: a resealed bundle whose chunks disagree with their
// index, their order or each other is refused, as is a v1 episode file.
func TestChunkedRefusals(t *testing.T) {
	type mut struct {
		f func(t *testing.T, ep string)
		// the refusal must name this check, so each case fails for its
		// own reason (and not, say, on a stale index digest)
		want string
		// keepIndex reseals without refreshing the chunk-index digests
		keepIndex bool
	}
	cases := map[string]mut{
		"logs out of time order": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "logs-00001.json"), func(c *brainplane.LogChunk) {
				c.Records[3], c.Records[60] = c.Records[60], c.Records[3]
			})
		}, want: "out of time order"},
		"time-ordered span replaced": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "spans-00002.json"), func(c *brainplane.SpanChunk) { c.Spans[5].EndS += 0.25 })
		}, want: "different spans"},
		"trace chunk out of trace order": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "traces-00001.json"), func(c *brainplane.SpanChunk) {
				c.Spans[1], c.Spans[len(c.Spans)-2] = c.Spans[len(c.Spans)-2], c.Spans[1]
			})
		}, want: "trace"},
		"index count disagrees": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "EPISODE.json"), func(h *brainplane.EpisodeHeader) { h.LogChunks[0].Records-- })
		}, want: "disagree"},
		"chunk not indexed": {f: func(t *testing.T, ep string) {
			b, _ := os.ReadFile(filepath.Join(ep, "logs-00000.json"))
			_ = os.WriteFile(filepath.Join(ep, "logs-99000.json"), b, 0o644)
		}, want: "indexes"},
		"value outside the vocabulary": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "logs-00000.json"), func(c *brainplane.LogChunk) { c.Records[0].Event = "fault_injected" })
		}, want: "logs[0]"},
		"v1 episode file": {f: func(t *testing.T, ep string) {
			_ = os.WriteFile(ep+".json", []byte(`{"schema":"odys.brain.episode.v1"}`), 0o644)
		}, want: "E_UNSUPPORTED_SCHEMA"},
		// the chunk index binds its files: a resealed chunk the index does
		// not name by digest, or an index without digests, is refused
		"chunk replaced, index digest stale": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "logs-00000.json"), func(c *brainplane.LogChunk) { c.Records[0].Endpoint = "/api/replaced" })
		}, want: "index digest", keepIndex: true},
		"index digest missing": {f: func(t *testing.T, ep string) {
			editJSON(t, filepath.Join(ep, "EPISODE.json"), func(h *brainplane.EpisodeHeader) { h.SpanChunks[0].SHA256 = "" })
		}, want: "index digest", keepIndex: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir, want := chunked(t)
			var id string
			for id = range want {
				break
			}
			if !c.keepIndex {
				reindex(t, dir) // fresh digests first, so only the mutation differs
			}
			c.f(t, filepath.Join(dir, "brain", "episodes", id))
			if c.keepIndex {
				resealOnly(t, dir)
			} else {
				reseal(t, dir)
			}
			_, err := brainplane.Open(dir, true)
			if !errors.Is(err, bundle.ErrInvalid) {
				t.Fatalf("opened: %v", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("refused for another reason (want %q): %v", c.want, err)
			}
			t.Log(err)
		})
	}
	// the unmodified, resealed bundle still opens: the refusals above are
	// the mutations', not the resealing's
	dir, _ := chunked(t)
	reseal(t, dir)
	if s, err := brainplane.Open(dir, true); err != nil {
		t.Fatal(err)
	} else {
		s.Close()
	}
}

// TestChunkDecodeIsCharged: a chunk decode beyond the memory budget is a
// RESOURCE_LIMIT at open, never an unbounded allocation.
func TestChunkDecodeIsCharged(t *testing.T) {
	dir, _ := chunked(t)
	defer resource.WithPreflightBudget(256 << 10)()
	if _, err := brainplane.Open(dir, true); !errors.Is(err, resource.ErrLimit) {
		t.Fatalf("open under a tiny budget: %v", err)
	}
}

// arena turns a window-relative episode back into an absolute BrainView.
func arena(ep brainplane.Episode, start time.Time) brainplane.ArenaView {
	at := func(s float64) time.Time { return start.Add(time.Duration(s * float64(time.Second))) }
	cover := func(pc brainplane.PlaneCompleteness) brainplane.ArenaPlaneCompleteness {
		out := brainplane.ArenaPlaneCompleteness{Status: pc.Status}
		if pc.Covered != nil {
			out.Covered = &brainplane.ArenaWindow{Start: at(pc.Covered.FromS), End: at(pc.Covered.ToS)}
		}

		return out
	}
	v := brainplane.ArenaView{SchemaVersion: brainplane.BrainViewSchema, Window: brainplane.ArenaWindow{Start: start, End: at(ep.Window.DurationS)},
		Completeness: brainplane.ArenaCompleteness{Logs: cover(ep.Completeness.Logs), Metrics: cover(ep.Completeness.Metrics),
			Traces: cover(ep.Completeness.Traces), Kubernetes: cover(ep.Completeness.Kubernetes)},
		Kubernetes: brainplane.ArenaKubernetesView{Pods: []brainplane.ArenaPodStatus{}, Deployments: []brainplane.ArenaDeploymentStatus{}, Events: []brainplane.ArenaKubernetesEvent{}}}
	for _, l := range ep.Logs {
		v.Logs = append(v.Logs, brainplane.ArenaLogRecord{At: at(l.TS), Event: l.Event, Service: l.Service, Role: l.Role, RequestID: l.RequestID,
			TraceID: l.TraceID, SpanID: l.SpanID, Endpoint: l.Endpoint, Status: l.Status, Outcome: l.Outcome, Required: l.Required,
			Attempt: l.Attempt, LatencyMS: l.LatencyMS, CallSlot: l.CallSlot, QueueSlot: l.QueueSlot, DatastoreSlot: l.DatastoreSlot,
			DatastoreKind: l.Kind, Op: l.Op})
	}
	for _, m := range ep.Metrics {
		s := brainplane.ArenaMetricSeries{Name: m.Name, Service: m.Service, Endpoint: m.Endpoint, Status: m.Status, CallSlot: m.CallSlot,
			QueueSlot: m.QueueSlot, DatastoreSlot: m.DatastoreSlot, DatastoreKind: m.Kind, Op: m.Op, Outcome: m.Outcome, Reason: m.Reason, BucketLE: m.LE}
		for _, smp := range m.Samples {
			s.Samples = append(s.Samples, brainplane.ArenaSample{At: at(smp.TS), Value: smp.V})
		}
		v.Metrics = append(v.Metrics, s)
	}
	for _, s := range ep.Spans {
		v.Traces = append(v.Traces, brainplane.ArenaSpan{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Service: s.Service,
			Name: s.Name, Kind: s.Kind, Start: at(s.StartS), End: at(s.EndS), Status: s.Status, HTTPMethod: s.HTTPMethod, HTTPRoute: s.HTTPRoute,
			HTTPStatusCode: s.HTTPStatusCode, DBOperation: s.DBOperation, CallSlot: s.CallSlot, QueueSlot: s.QueueSlot, DatastoreSlot: s.DatastoreSlot,
			ConsumerAttempt: s.ConsumerAttempt})
	}
	for _, p := range ep.Kubernetes.Pods {
		v.Kubernetes.Pods = append(v.Kubernetes.Pods, brainplane.ArenaPodStatus{ObservedAt: at(p.ObservedS), Workload: p.Workload, Pod: p.Pod,
			Phase: p.Phase, Ready: p.Ready, Containers: p.Containers})
	}
	for _, d := range ep.Kubernetes.Deployments {
		v.Kubernetes.Deployments = append(v.Kubernetes.Deployments, brainplane.ArenaDeploymentStatus{ObservedAt: at(d.ObservedS), Workload: d.Workload,
			Revision: d.Revision, DesiredReplicas: d.DesiredReplicas, ReadyReplicas: d.ReadyReplicas, AvailableReplicas: d.AvailableReplicas,
			UpdatedReplicas: d.UpdatedReplicas, Available: d.Available, Progressing: d.Progressing, ProgressingReason: d.ProgressingReason})
	}

	return v
}

func digests(t *testing.T, files []brainplane.WrittenFile) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, f := range files {
		out[f.Name] = f.SHA256
	}

	return out
}

// TestStreamingProjectionEqualsWholeProjection: projecting a BrainView
// element by element while it is verified writes byte-identical chunk
// files to projecting the decoded whole view.
func TestStreamingProjectionEqualsWholeProjection(t *testing.T) {
	defer brainplane.SetLimits(97, 101, 1<<30)()
	eps, _ := synth.Generate(synth.Default)
	for _, e := range eps {
		raw, err := brainplane.MarshalArenaView(arena(e.Brain, time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)))
		if err != nil {
			t.Fatal(err)
		}
		v, err := brainplane.DecodeArenaView(raw)
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(raw)
		sha := hex.EncodeToString(s[:])
		whole, err := brainplane.ProjectArenaView(v, sha, "SYNTHETIC_FIXTURE")
		if err != nil {
			t.Fatal(err)
		}
		a, err := brainplane.WriteEpisode(t.TempDir(), whole)
		if err != nil {
			t.Fatal(err)
		}
		p := brainplane.NewArenaProjector(t.TempDir())
		sum, err := brainplane.VerifyArenaStream(bytes.NewReader(raw), p, brainplane.DefaultMaxElementBytes)
		if err != nil || sum.SHA256 != sha {
			t.Fatalf("stream: %v", err)
		}
		p.EndRecords() // as the exporter does while the other slot streams
		b, err := p.Finish(sha, "SYNTHETIC_FIXTURE")
		if err != nil {
			t.Fatal(err)
		}
		if da, db := digests(t, a), digests(t, b); len(da) < 10 || !reflect.DeepEqual(da, db) {
			t.Fatalf("streaming and whole projections differ: %d vs %d files", len(da), len(db))
		}
	}
}
