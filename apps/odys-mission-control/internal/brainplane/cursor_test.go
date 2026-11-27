package brainplane_test

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// dupChunked writes the Default fixture with every log time and span start
// floored to 5 s, so runs of records share one millisecond, in chunks of 97
// records, so those runs straddle chunk boundaries.
func dupChunked(t *testing.T) (string, map[string]brainplane.Episode) {
	t.Helper()
	o := synth.Default
	o.TimeQuantum = 5
	restore := brainplane.SetLimits(97, 101, 1<<30)
	dir := filepath.Join(t.TempDir(), "bundle")
	if _, err := synth.WriteBundle(dir, o); err != nil {
		t.Fatal(err)
	}
	restore()
	eps, _ := synth.Generate(o)
	out := map[string]brainplane.Episode{}
	for _, e := range eps {
		out[e.Brain.EpisodeID] = e.Brain
	}

	return dir, out
}

func millis(t float64) int64 { return int64(math.Floor(t * 1000)) }

// planeCase is one plane of one episode: its records in time order and
// accessors shared by the generic checks below.
type planeCase[T any] struct {
	logs    bool // the logs plane (else spans)
	path    string
	recs    []T
	ts      func(T) float64
	records func(any) ([]T, string)
	filter  string
	match   func(T) bool
}

func (c planeCase[T]) filtered() []T {
	var out []T
	for _, r := range c.recs {
		if c.match(r) {
			out = append(out, r)
		}
	}

	return out
}

// TestTimeCursorDuplicateMillis proves the <t_ms>.<seq> cursor names one
// record exactly, across chunks, where many records share a millisecond:
// forward, reverse, filtered and anchored walks return every record once,
// in order (zero loss, zero duplication); every cursor is distinct and
// resumes at the record it names; and cursors at the edges of a run of one
// millisecond are accepted or refused exactly.
func TestTimeCursorDuplicateMillis(t *testing.T) {
	dir, want := dupChunked(t)
	s, err := brainplane.Open(dir, true)
	if err != nil {
		t.Fatal(err)
	}
	h := mux(t, s)
	straddles := 0
	for id, ep := range want {
		var hdr brainplane.EpisodeHeader
		raw, err := os.ReadFile(filepath.Join(dir, "brain", "episodes", id, "EPISODE.json"))
		if err != nil || json.Unmarshal(raw, &hdr) != nil {
			t.Fatal("episode header")
		}
		for i := 1; i < len(hdr.LogChunks); i++ {
			if millis(hdr.LogChunks[i-1].ToS) == millis(hdr.LogChunks[i].FromS) {
				straddles++
			}
		}
		for i := 1; i < len(hdr.SpanChunks); i++ {
			if millis(hdr.SpanChunks[i-1].ToS) == millis(hdr.SpanChunks[i].FromS) {
				straddles++
			}
		}
		base := "/api/v1/brain/episodes/" + id
		spans := append([]brainplane.Span{}, ep.Spans...)
		sort.Slice(spans, func(i, j int) bool { return spanLess(spans[i], spans[j]) })
		svc := ep.Logs[len(ep.Logs)/2].Service
		checkPlane(t, h, planeCase[brainplane.LogRecord]{logs: true, path: base + "/logs", recs: ep.Logs, ts: func(r brainplane.LogRecord) float64 { return r.TS },
			records: logRecs, filter: "&service=" + svc, match: func(r brainplane.LogRecord) bool { return r.Service == svc }})
		checkPlane(t, h, planeCase[brainplane.Span]{path: base + "/spans", recs: spans, ts: func(s brainplane.Span) float64 { return s.StartS },
			records: spanRecs, filter: "&status=ERROR", match: func(s brainplane.Span) bool { return s.Status == "ERROR" }})
	}
	if straddles == 0 {
		t.Fatal("the fixture has no millisecond shared across a chunk boundary: the test would prove nothing")
	}
	t.Logf("%d chunk boundaries fall inside a run of one millisecond", straddles)
}

func checkPlane[T any](t *testing.T, h http.Handler, c planeCase[T]) {
	t.Helper()
	// runs of one millisecond: the fixture must have long ones
	longest, run := 0, 0
	for i := range c.recs {
		if i > 0 && millis(c.ts(c.recs[i])) == millis(c.ts(c.recs[i-1])) {
			run++
		} else {
			run = 1
		}
		longest = max(longest, run)
	}
	if longest < 5 {
		t.Fatalf("%s: longest run of one millisecond is %d", c.path, longest)
	}
	same := func(name string, got, exp []T) {
		t.Helper()
		if len(got) != len(exp) || (len(exp) > 0 && !reflect.DeepEqual(got, exp)) {
			t.Fatalf("%s: %s: %d served, %d expected", c.path, name, len(got), len(exp))
		}
	}
	for _, scan := range []int{brainplane.MaxScan, 7} {
		restore := brainplane.SetLimits(brainplane.ChunkRecords, 32_768, scan)
		for _, limit := range []int{1, 5, 400} {
			q := fmt.Sprintf("?limit=%d", limit)
			got, _ := walk(t, h, c.path+q, c.records, 100_000)
			same(fmt.Sprintf("forward, scan %d, limit %d", scan, limit), got, c.recs)
			got, _ = walk(t, h, c.path+q+"&order=desc", c.records, 100_000)
			same(fmt.Sprintf("reverse, scan %d, limit %d", scan, limit), got, reversed(c.recs))
			got, _ = walk(t, h, c.path+q+c.filter, c.records, 100_000)
			same(fmt.Sprintf("filtered forward, scan %d, limit %d", scan, limit), got, c.filtered())
			got, _ = walk(t, h, c.path+q+c.filter+"&order=desc", c.records, 100_000)
			same(fmt.Sprintf("filtered reverse, scan %d, limit %d", scan, limit), got, reversed(c.filtered()))
		}
		restore()
	}
	// anchored inside runs of one millisecond: forward pages from at_s plus
	// backward pages from its prev_cursor reassemble the plane exactly
	for _, i := range []int{0, len(c.recs) / 3, len(c.recs) / 2, len(c.recs) - 1} {
		at := strconv.FormatFloat(c.ts(c.recs[i]), 'f', 3, 64)
		first := c.path + "?limit=5&at_s=" + at
		fwd, _ := walk(t, h, first, c.records, 100_000)
		_, _, prev := c.fetch(t, h, first)
		var back []T
		for cur := prev; cur != ""; {
			var recs []T
			recs, cur, _ = c.fetch(t, h, c.path+"?limit=5&order=desc&cursor="+cur)
			back = append(back, recs...)
		}
		same("anchored at "+at, append(reversed(back), fwd...), c.recs)
	}
	// every cursor is distinct and resumes at the record it names
	cursors := map[string]int{}
	cur := ""
	for i := 0; ; i++ {
		p := c.path + "?limit=1"
		if cur != "" {
			p += "&cursor=" + cur
		}
		recs, next, _ := c.fetch(t, h, p)
		if len(recs) != 1 || !reflect.DeepEqual(recs[0], c.recs[i]) {
			t.Fatalf("%s: cursor %q does not resume at record %d", c.path, cur, i)
		}
		if next == "" {
			if i != len(c.recs)-1 {
				t.Fatalf("%s: walk ended at %d of %d", c.path, i+1, len(c.recs))
			}
			break
		}
		if j, dup := cursors[next]; dup {
			t.Fatalf("%s: cursor %s names records %d and %d", c.path, next, j, i+1)
		}
		cursors[next] = i + 1
		cur = next
	}
	// the edges of the longest run: its last seq is accepted, one past it refused
	end := 0
	for i := range c.recs {
		if i > 0 && millis(c.ts(c.recs[i])) == millis(c.ts(c.recs[i-1])) {
			run++
		} else {
			run = 1
		}
		if run == longest {
			end = i
		}
	}
	m := millis(c.ts(c.recs[end]))
	ok := fmt.Sprintf("%d.%d", m, longest-1)
	if code, b := testkit.Get(t, h, c.path+"?limit=1&cursor="+ok, ""); code != 200 {
		t.Fatalf("%s: last cursor of its millisecond %s: %d %s", c.path, ok, code, b)
	}
	for _, bad := range []string{fmt.Sprintf("%d.%d", m, longest), fmt.Sprintf("%d.%d", m, longest+500), fmt.Sprintf("%d.0", m+1), fmt.Sprintf("%d.0", m-1)} {
		// m+1 and m-1 are inside a 5 s quantum: no record there
		if code, _ := testkit.Get(t, h, c.path+"?limit=1&cursor="+bad, ""); code != 400 {
			t.Fatalf("%s: forged cursor %s: %d", c.path, bad, code)
		}
	}
}

// fetch returns one page of the case's plane: its records, next_cursor
// and prev_cursor.
func (c planeCase[T]) fetch(t *testing.T, h http.Handler, p string) ([]T, string, string) {
	t.Helper()
	if c.logs {
		pg := get[brainplane.LogPage](t, h, p)
		recs, _ := c.records(pg)
		return recs, pg.NextCursor, pg.PrevCursor
	}
	pg := get[brainplane.SpanPage](t, h, p)
	recs, _ := c.records(pg)

	return recs, pg.NextCursor, pg.PrevCursor
}
