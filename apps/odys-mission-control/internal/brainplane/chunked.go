package brainplane

import (
	"bufio"
	"bytes"
	"container/heap"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// odys.brain.episode.v2 is a chunked episode: one directory per episode,
// so neither the exporter nor the server ever holds a whole episode.
//
//	episodes/<ep>/EPISODE.json        EpisodeHeader: window, completeness, counts, chunk indexes
//	episodes/<ep>/metrics.json        MetricsFile (every metric series)
//	episodes/<ep>/kubernetes.json     KubernetesView
//	episodes/<ep>/logs-NNNNN.json     LogChunk: log records in time order
//	episodes/<ep>/spans-NNNNN.json    SpanChunk: spans in (start, trace, span) order
//	episodes/<ep>/traces-NNNNN.json   SpanChunk: the same spans in (trace, start, span) order
//
// The writer closes a chunk at ChunkRecords records or ChunkTargetBytes (a
// single larger record gets a chunk of its own); the format admits up to
// MaxChunkRecords. ChunkRecords is sized so one cold chunk decodes in a few
// milliseconds: a page costs at most a couple of decodes (G4 closure). Records
// are never split, so a token can never straddle two files. Spans are kept
// twice on purpose: time order serves navigation, trace order serves trace
// lookup and lets every derivation join a span to its parent one trace at a
// time.

// Chunk bounds.
const (
	ChunkRecords     = 1000
	ChunkTargetBytes = 4 << 20
	// MaxChunkRecords is the format's bound (schema maximum).
	MaxChunkRecords = 5000
	// MaxChunkBytes is the largest chunk file the store decodes.
	MaxChunkBytes = 16 << 20
	// MaxTraceSpans bounds one trace: the trace-order derivations hold one
	// trace at a time.
	MaxTraceSpans = 100_000
	maxChunks     = 99_999
	maxRuns       = 2048
)

// Writer bounds (variables so tests can force many chunks and sort runs).
var (
	chunkRecords = ChunkRecords
	chunkBytes   = ChunkTargetBytes
	// runSpans is the in-memory run of the external sort into time order.
	runSpans = 32_768
)

// Episode file names.
const (
	HeaderFile     = "EPISODE.json"
	MetricsFile    = "metrics.json"
	KubernetesFile = "kubernetes.json"
)

// Chunk planes.
const (
	PlaneLogs   = "logs"
	PlaneSpans  = "spans"
	PlaneTraces = "traces"
)

// ChunkName is the file name of chunk i of plane.
func ChunkName(plane string, i int) string { return fmt.Sprintf("%s-%05d.json", plane, i) }

// ErrResourceLimit is a RESOURCE_LIMIT refusal of the chunked format.
var ErrResourceLimit = errors.New("brainplane: RESOURCE_LIMIT")

// EpisodeHeader is EPISODE.json.
type EpisodeHeader struct {
	Schema       string       `json:"schema"`
	EpisodeID    string       `json:"episode_id"`
	Origin       Origin       `json:"origin"`
	Window       Window       `json:"window"`
	Completeness Completeness `json:"completeness"`
	Counts       Counts       `json:"counts"`
	LogChunks    []TimeChunk  `json:"log_chunks"`
	SpanChunks   []TimeChunk  `json:"span_chunks"`
	TraceChunks  []TraceChunk `json:"trace_chunks"`
}

// Counts are the record counts of one episode.
type Counts struct {
	Logs         int `json:"logs"`
	Spans        int `json:"spans"`
	MetricSeries int `json:"metric_series"`
	Pods         int `json:"pods"`
	Deployments  int `json:"deployments"`
	Events       int `json:"events"`
}

// TimeChunk indexes one time-ordered chunk: its record count and the times
// of its first and last record.
type TimeChunk struct {
	Records int     `json:"records"`
	FromS   float64 `json:"from_s"`
	ToS     float64 `json:"to_s"`
	// SHA256 is the chunk file's digest; it must equal the partition seal
	SHA256 string `json:"sha256"`
}

// TraceChunk indexes one trace-ordered chunk.
type TraceChunk struct {
	Records      int    `json:"records"`
	FirstTraceID string `json:"first_trace_id"`
	LastTraceID  string `json:"last_trace_id"`
	SHA256       string `json:"sha256"`
}

// LogChunk is logs-NNNNN.json.
type LogChunk struct {
	Records []LogRecord `json:"records"`
}

// SpanChunk is spans-NNNNN.json and traces-NNNNN.json.
type SpanChunk struct {
	Spans []Span `json:"spans"`
}

// MetricSeriesFile is metrics.json.
type MetricSeriesFile struct {
	Series []MetricSeries `json:"series"`
}

// WrittenFile is one file of a written episode, relative to its directory.
type WrittenFile struct {
	Name   string
	Path   string
	SHA256 string
	Size   int64
}

// spanTimeLess is the time order of spans-NNNNN.json.
func spanTimeLess(a, b *Span) bool {
	if a.StartS != b.StartS {
		return a.StartS < b.StartS
	}
	if a.TraceID != b.TraceID {
		return a.TraceID < b.TraceID
	}

	return a.SpanID < b.SpanID
}

// chunkBuf accumulates one chunk's encoded records.
type chunkBuf struct {
	plane string
	field string
	buf   bytes.Buffer
	n     int
}

func (c *chunkBuf) add(rec []byte) {
	if c.n == 0 {
		c.buf.WriteString(`{"` + c.field + `":[`)
	} else {
		c.buf.WriteByte(',')
	}
	c.buf.Write(rec)
	c.n++
}

func (c *chunkBuf) full() bool { return c.n >= chunkRecords || c.buf.Len() >= chunkBytes }

// EpisodeWriter writes one chunked episode into an empty staging directory
// with memory bounded by one chunk, one trace and one sort run. Records are
// validated as they arrive; the first refusal is final.
type EpisodeWriter struct {
	dir string
	w   Window
	c   Completeness
	val *episodeValidator
	err error
	enc *json.Encoder
	rec bytes.Buffer

	logs      chunkBuf
	logIdx    []TimeChunk
	logFrom   float64
	lastLogTS float64

	traces    chunkBuf
	traceIdx  []TraceChunk
	traceFrom string
	curTrace  string
	curN      int

	run   []Span
	runs  []string
	spans int
	ended bool

	metrics []MetricSeries
	kube    KubernetesView
	counts  Counts
	files   []WrittenFile
}

// NewEpisodeWriter starts an episode with the given window in dir, which
// must exist and be empty.
func NewEpisodeWriter(dir string, w Window, c Completeness) (*EpisodeWriter, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(ents) != 0 {
		return nil, fmt.Errorf("brainplane: episode staging directory %s is not empty", dir)
	}
	ew := &EpisodeWriter{dir: dir, w: w, c: c, val: newEpisodeValidator(w), lastLogTS: -1,
		logs: chunkBuf{plane: PlaneLogs, field: "records"}, traces: chunkBuf{plane: PlaneTraces, field: "spans"},
		kube: KubernetesView{Pods: []PodStatus{}, Deployments: []DeploymentStatus{}, Events: []KubernetesEvent{}}}
	ew.enc = json.NewEncoder(&ew.rec)
	ew.enc.SetEscapeHTML(false)
	if err := ew.val.err(); err != nil {
		return nil, err
	}

	return ew, nil
}

func (ew *EpisodeWriter) fail(err error) error {
	if ew.err == nil {
		ew.err = err
	}

	return ew.err
}

func (ew *EpisodeWriter) checked() error {
	if ew.err != nil {
		return ew.err
	}
	if err := ew.val.err(); err != nil {
		return ew.fail(err)
	}

	return nil
}

// encode returns v's compact encoding (valid until the next call).
func (ew *EpisodeWriter) encode(v any) ([]byte, error) {
	ew.rec.Reset()
	if err := ew.enc.Encode(v); err != nil {
		return nil, ew.fail(err)
	}

	return bytes.TrimSuffix(ew.rec.Bytes(), []byte("\n")), nil
}

func (ew *EpisodeWriter) writeFile(name string, b []byte) error {
	if len(ew.files) > 3*maxChunks {
		return ew.fail(fmt.Errorf("%w: max_chunks", ErrResourceLimit))
	}
	p := filepath.Join(ew.dir, name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return ew.fail(err)
	}
	s := sha256.Sum256(b)
	ew.files = append(ew.files, WrittenFile{Name: name, Path: p, SHA256: hex.EncodeToString(s[:]), Size: int64(len(b))})

	return nil
}

// flush writes chunk index of c's plane and returns its sha256 for the
// chunk index.
func (ew *EpisodeWriter) flush(c *chunkBuf, index int) (string, error) {
	if c.n == 0 {
		return "", nil
	}
	if index >= maxChunks {
		return "", ew.fail(fmt.Errorf("%w: max_chunks (%d per plane)", ErrResourceLimit, maxChunks))
	}
	c.buf.WriteString("]}\n")
	err := ew.writeFile(ChunkName(c.plane, index), c.buf.Bytes())
	c.buf.Reset()
	c.n = 0
	if err != nil {
		return "", err
	}

	return ew.files[len(ew.files)-1].SHA256, nil
}

var errEnded = errors.New("brainplane: record after EndRecords")

// Log adds the next log record; log records arrive in time order.
func (ew *EpisodeWriter) Log(l LogRecord) error {
	if ew.err != nil {
		return ew.err
	}
	if ew.ended {
		return ew.fail(errEnded)
	}
	ew.val.log(ew.counts.Logs, l)
	if l.TS < ew.lastLogTS {
		return ew.fail(fmt.Errorf("%w: logs[%d] out of time order", ErrInvalidEpisode, ew.counts.Logs))
	}
	if err := ew.checked(); err != nil {
		return err
	}
	b, err := ew.encode(l)
	if err != nil {
		return err
	}
	if ew.logs.n == 0 {
		ew.logFrom = l.TS
	}
	ew.logs.add(b)
	ew.lastLogTS = l.TS
	ew.counts.Logs++
	if ew.logs.full() {
		return ew.closeLogChunk()
	}

	return nil
}

func (ew *EpisodeWriter) closeLogChunk() error {
	if ew.logs.n == 0 {
		return nil
	}
	ew.logIdx = append(ew.logIdx, TimeChunk{Records: ew.logs.n, FromS: ew.logFrom, ToS: ew.lastLogTS})
	sha, err := ew.flush(&ew.logs, len(ew.logIdx)-1)
	ew.logIdx[len(ew.logIdx)-1].SHA256 = sha

	return err
}

// Span adds the next span; spans arrive grouped by trace, traces in
// ascending trace id order (arena's canonical span order).
func (ew *EpisodeWriter) Span(s Span) error {
	if ew.err != nil {
		return ew.err
	}
	if ew.ended {
		return ew.fail(errEnded)
	}
	ew.val.span(ew.spans, s)
	if err := ew.checked(); err != nil {
		return err
	}
	if s.TraceID != ew.curTrace {
		if s.TraceID < ew.curTrace {
			return ew.fail(fmt.Errorf("%w: spans[%d] out of trace order", ErrInvalidEpisode, ew.spans))
		}
		ew.curTrace, ew.curN = s.TraceID, 0
	}
	if ew.curN++; ew.curN > MaxTraceSpans {
		return ew.fail(fmt.Errorf("%w: max_trace_spans (%d)", ErrResourceLimit, MaxTraceSpans))
	}
	b, err := ew.encode(s)
	if err != nil {
		return err
	}
	if ew.traces.n == 0 {
		ew.traceFrom = s.TraceID
	}
	ew.traces.add(b)
	ew.spans++
	if ew.traces.full() {
		if err := ew.closeTraceChunk(s.TraceID); err != nil {
			return err
		}
	}
	ew.run = append(ew.run, s)
	if len(ew.run) >= runSpans {
		return ew.spillRun()
	}

	return nil
}

func (ew *EpisodeWriter) closeTraceChunk(last string) error {
	if ew.traces.n == 0 {
		return nil
	}
	ew.traceIdx = append(ew.traceIdx, TraceChunk{Records: ew.traces.n, FirstTraceID: ew.traceFrom, LastTraceID: last})
	sha, err := ew.flush(&ew.traces, len(ew.traceIdx)-1)
	ew.traceIdx[len(ew.traceIdx)-1].SHA256 = sha

	return err
}

func (ew *EpisodeWriter) sortRun() {
	sort.Slice(ew.run, func(i, j int) bool { return spanTimeLess(&ew.run[i], &ew.run[j]) })
}

// spillRun writes the sorted run as JSON lines to a scratch file of the
// staging directory (removed by Finish).
func (ew *EpisodeWriter) spillRun() error {
	if len(ew.runs) >= maxRuns {
		return ew.fail(fmt.Errorf("%w: max_sort_runs (%d spans)", ErrResourceLimit, maxRuns*runSpans))
	}
	ew.sortRun()
	p := filepath.Join(ew.dir, fmt.Sprintf(".run-%05d", len(ew.runs)))
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return ew.fail(err)
	}
	bw := bufio.NewWriterSize(f, 1<<16)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	for i := range ew.run {
		if err := enc.Encode(&ew.run[i]); err != nil {
			f.Close()
			return ew.fail(err)
		}
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		return ew.fail(err)
	}
	if err := f.Close(); err != nil {
		return ew.fail(err)
	}
	ew.runs = append(ew.runs, p)
	ew.run = ew.run[:0]

	return nil
}

// Metric adds one metric series (kept whole: series are bounded by the
// services and families, not by traffic).
func (ew *EpisodeWriter) Metric(m MetricSeries) error {
	if ew.err != nil {
		return ew.err
	}
	ew.val.metric(len(ew.metrics), m)
	if err := ew.checked(); err != nil {
		return err
	}
	m.Samples = append([]Sample{}, m.Samples...)
	ew.metrics = append(ew.metrics, m)

	return nil
}

// Pod adds one pod status.
func (ew *EpisodeWriter) Pod(p PodStatus) error {
	if ew.err != nil {
		return ew.err
	}
	ew.val.pod(len(ew.kube.Pods), p)
	if err := ew.checked(); err != nil {
		return err
	}
	p.Containers = append([]ContainerStatus{}, p.Containers...)
	ew.kube.Pods = append(ew.kube.Pods, p)

	return nil
}

// Deployment adds one deployment status.
func (ew *EpisodeWriter) Deployment(d DeploymentStatus) error {
	if ew.err != nil {
		return ew.err
	}
	ew.val.deployment(len(ew.kube.Deployments), d)
	if err := ew.checked(); err != nil {
		return err
	}
	ew.kube.Deployments = append(ew.kube.Deployments, d)

	return nil
}

// Event adds one Kubernetes event.
func (ew *EpisodeWriter) Event(e KubernetesEvent) error {
	if ew.err != nil {
		return ew.err
	}
	ew.val.event(len(ew.kube.Events), e)
	if err := ew.checked(); err != nil {
		return err
	}
	ew.kube.Events = append(ew.kube.Events, e)

	return nil
}

// Rollout adds one rollout.
func (ew *EpisodeWriter) Rollout(r Rollout) error {
	if ew.err != nil {
		return ew.err
	}
	ew.val.rollout(len(ew.kube.Rollouts), r)
	if err := ew.checked(); err != nil {
		return err
	}
	ew.kube.Rollouts = append(ew.kube.Rollouts, r)

	return nil
}

// Err is the writer's first refusal, if any.
func (ew *EpisodeWriter) Err() error { return ew.err }

// EndRecords closes the open log and trace chunks and spills the pending
// sort run, releasing their buffers while the episode waits for Finish (an
// export holds every slot's writer until its kind is decided). No record
// may follow; Finish may be called later.
func (ew *EpisodeWriter) EndRecords() error {
	if ew.err != nil || ew.ended {
		return ew.err
	}
	ew.ended = true
	if err := ew.closeLogChunk(); err != nil {
		return err
	}
	if err := ew.closeTraceChunk(ew.curTrace); err != nil {
		return err
	}
	if len(ew.runs) > 0 || len(ew.run) > runSpans/4 {
		if len(ew.run) > 0 {
			if err := ew.spillRun(); err != nil {
				return err
			}
		}
		ew.run = nil
	}
	ew.logs.buf = bytes.Buffer{}
	ew.traces.buf = bytes.Buffer{}

	return nil
}

// Finish closes every chunk, writes the time-ordered span chunks (merging
// the sort runs), metrics.json, kubernetes.json and EPISODE.json, and
// returns every file written, EPISODE.json last.
func (ew *EpisodeWriter) Finish(id string, origin Origin) ([]WrittenFile, error) {
	defer ew.removeRuns()
	if err := ew.EndRecords(); err != nil {
		return nil, err
	}
	spanIdx, err := ew.writeSpanChunks()
	if err != nil {
		return nil, ew.fail(err)
	}
	ew.counts.Spans, ew.counts.MetricSeries = ew.spans, len(ew.metrics)
	ew.counts.Pods, ew.counts.Deployments, ew.counts.Events = len(ew.kube.Pods), len(ew.kube.Deployments), len(ew.kube.Events)
	ew.val.header(EpisodeSchema, id, origin)
	ew.val.completeness(ew.c, ew.counts.Logs, ew.counts.MetricSeries, ew.counts.Spans,
		ew.counts.Pods+ew.counts.Deployments+ew.counts.Events)
	if err := ew.checked(); err != nil {
		return nil, err
	}
	if ew.metrics == nil {
		ew.metrics = []MetricSeries{}
	}
	h := EpisodeHeader{Schema: EpisodeSchema, EpisodeID: id, Origin: origin, Window: ew.w, Completeness: ew.c, Counts: ew.counts,
		LogChunks: nonNil(ew.logIdx), SpanChunks: nonNil(spanIdx), TraceChunks: nonNil(ew.traceIdx)}
	for _, f := range []struct {
		name string
		v    any
	}{{MetricsFile, MetricSeriesFile{Series: ew.metrics}}, {KubernetesFile, ew.kube}, {HeaderFile, h}} {
		b, err := ew.encode(f.v)
		if err != nil {
			return nil, err
		}
		if err := ew.writeFile(f.name, append(append([]byte{}, b...), '\n')); err != nil {
			return nil, err
		}
	}

	return ew.files, nil
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}

func (ew *EpisodeWriter) removeRuns() {
	for _, p := range ew.runs {
		_ = os.Remove(p)
	}
	ew.runs = nil
}

// writeSpanChunks emits every span in time order: from memory when the
// spans fit one run, else by a k-way merge of the sorted runs.
func (ew *EpisodeWriter) writeSpanChunks() ([]TimeChunk, error) {
	var idx []TimeChunk
	out := chunkBuf{plane: PlaneSpans, field: "spans"}
	var from, last float64
	emit := func(s *Span) error {
		b, err := ew.encode(s)
		if err != nil {
			return err
		}
		if out.n == 0 {
			from = s.StartS
		}
		out.add(b)
		last = s.StartS
		if out.full() {
			idx = append(idx, TimeChunk{Records: out.n, FromS: from, ToS: last})
			sha, err := ew.flush(&out, len(idx)-1)
			idx[len(idx)-1].SHA256 = sha
			return err
		}

		return nil
	}
	if len(ew.runs) == 0 {
		ew.sortRun()
		for i := range ew.run {
			if err := emit(&ew.run[i]); err != nil {
				return nil, err
			}
		}
	} else {
		if len(ew.run) > 0 {
			if err := ew.spillRun(); err != nil {
				return nil, err
			}
		}
		if err := mergeRuns(ew.runs, emit); err != nil {
			return nil, err
		}
	}
	ew.run = nil
	if out.n > 0 {
		idx = append(idx, TimeChunk{Records: out.n, FromS: from, ToS: last})
		sha, err := ew.flush(&out, len(idx)-1)
		if err != nil {
			return nil, err
		}
		idx[len(idx)-1].SHA256 = sha
	}

	return idx, nil
}

type runCursor struct {
	dec  *json.Decoder
	f    *os.File
	head Span
}

type runHeap []*runCursor

func (h runHeap) Len() int           { return len(h) }
func (h runHeap) Less(i, j int) bool { return spanTimeLess(&h[i].head, &h[j].head) }
func (h runHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *runHeap) Push(x any)        { *h = append(*h, x.(*runCursor)) }
func (h *runHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]

	return x
}

func mergeRuns(paths []string, emit func(*Span) error) error {
	h := runHeap{}
	defer func() {
		for _, c := range h {
			c.f.Close()
		}
	}()
	next := func(c *runCursor) (bool, error) {
		c.head = Span{}
		if err := c.dec.Decode(&c.head); err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil
			}

			return false, err
		}

		return true, nil
	}
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		c := &runCursor{dec: json.NewDecoder(bufio.NewReaderSize(f, 1<<15)), f: f}
		ok, err := next(c)
		if err != nil || !ok {
			f.Close()
			if err != nil {
				return err
			}

			continue
		}
		h = append(h, c)
	}
	heap.Init(&h)
	for h.Len() > 0 {
		c := h[0]
		if err := emit(&c.head); err != nil {
			return err
		}
		ok, err := next(c)
		if err != nil {
			return err
		}
		if ok {
			heap.Fix(&h, 0)
		} else {
			c.f.Close()
			heap.Pop(&h)
		}
	}

	return nil
}

// WriteEpisode writes an in-memory episode in the chunked format into the
// empty directory dir (synthetic fixtures and tests): logs in time order,
// spans in arena's canonical trace order.
func WriteEpisode(dir string, ep Episode) ([]WrittenFile, error) {
	ew, err := NewEpisodeWriter(dir, ep.Window, ep.Completeness)
	if err != nil {
		return nil, err
	}
	logs := append([]LogRecord{}, ep.Logs...)
	sort.SliceStable(logs, func(i, j int) bool { return logs[i].TS < logs[j].TS })
	spans := append([]Span{}, ep.Spans...)
	sort.SliceStable(spans, func(i, j int) bool {
		a, b := &spans[i], &spans[j]
		if a.TraceID != b.TraceID {
			return a.TraceID < b.TraceID
		}
		if a.StartS != b.StartS {
			return a.StartS < b.StartS
		}

		return a.SpanID < b.SpanID
	})
	for _, l := range logs {
		if err := ew.Log(l); err != nil {
			return nil, err
		}
	}
	for _, s := range spans {
		if err := ew.Span(s); err != nil {
			return nil, err
		}
	}
	for _, m := range ep.Metrics {
		if err := ew.Metric(m); err != nil {
			return nil, err
		}
	}
	for _, p := range ep.Kubernetes.Pods {
		if err := ew.Pod(p); err != nil {
			return nil, err
		}
	}
	for _, d := range ep.Kubernetes.Deployments {
		if err := ew.Deployment(d); err != nil {
			return nil, err
		}
	}
	for _, e := range ep.Kubernetes.Events {
		if err := ew.Event(e); err != nil {
			return nil, err
		}
	}

	return ew.Finish(ep.EpisodeID, ep.Origin)
}

// ArenaProjector is the ElementSink that projects a verified arena
// BrainView, element by element, into a chunked episode. Projection
// refusals are recorded, never returned to the verifier, so the archive
// verdict keeps its precedence; read Err after verification.
type ArenaProjector struct {
	dir   string
	shape ViewShape
	start time.Time
	ew    *EpisodeWriter
	err   error
}

// NewArenaProjector projects a 72427b7 view (brain/brainview.json) into the
// empty staging directory dir, on the 15 s step.
func NewArenaProjector(dir string) *ArenaProjector { return &ArenaProjector{dir: dir} }

// NewArenaProjectorShape projects a view verified under shape. ShapeRC5S is
// the dual-cadence BRAIN_5S member (brain/brainview-5s.json): the step is
// the profile's 5 s, not the constant 15 s, and the view's bounded metric
// pre-roll (window.metrics_from) is kept as Window.MetricsFromS. Only this
// shape accepts a pre-roll.
func NewArenaProjectorShape(dir string, shape ViewShape) *ArenaProjector {
	return &ArenaProjector{dir: dir, shape: shape}
}

// Step is the projection step of the projector's shape.
func (p *ArenaProjector) Step() float64 { return stepOfShape(p.shape) }

func stepOfShape(shape ViewShape) float64 {
	if shape == ShapeRC5S {
		return Step5S
	}

	return StepS
}

// Err is the first projection refusal (ErrStepIrregular, ErrInvalidEpisode,
// ErrResourceLimit or an I/O error).
func (p *ArenaProjector) Err() error { return p.err }

// Window is the projected (relative) window.
func (p *ArenaProjector) Window() Window {
	if p.ew == nil {
		return Window{}
	}

	return p.ew.w
}

// WindowStart is the absolute window start of the projected view.
func (p *ArenaProjector) WindowStart() time.Time { return p.start }

func (p *ArenaProjector) keep(err error) error {
	if err != nil && p.err == nil {
		p.err = err
	}

	return nil
}

func (p *ArenaProjector) rel(t time.Time) float64 { return t.Sub(p.start).Seconds() }

// Header implements ElementSink.
func (p *ArenaProjector) Header(_ string, w ArenaWindow, c ArenaCompleteness) error {
	p.start = w.Start
	cover := func(pc ArenaPlaneCompleteness) PlaneCompleteness {
		out := PlaneCompleteness{Status: pc.Status}
		if pc.Covered != nil {
			out.Covered = &Range{FromS: p.rel(pc.Covered.Start), ToS: p.rel(pc.Covered.End)}
		}

		return out
	}
	win := Window{DurationS: p.rel(w.End), StepS: p.Step()}
	switch {
	case p.shape == ShapeRC5S:
		win.Profile = ProfileBrain5S
		if w.MetricsFrom != nil {
			win.MetricsFromS = p.rel(*w.MetricsFrom)
		}
	case w.MetricsFrom != nil:
		return p.keep(fmt.Errorf("%w: a metric pre-roll outside the BRAIN_5S shape", ErrInvalidEpisode))
	}
	ew, err := NewEpisodeWriter(p.dir, win,
		Completeness{Logs: cover(c.Logs), Metrics: cover(c.Metrics), Traces: cover(c.Traces), Kubernetes: cover(c.Kubernetes)})
	p.ew = ew

	return p.keep(err)
}

func (p *ArenaProjector) ready() bool { return p.err == nil && p.ew != nil }

// Log implements ElementSink.
func (p *ArenaProjector) Log(r ArenaLogRecord) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Log(LogRecord{TS: p.rel(r.At), Event: r.Event, Service: r.Service, Role: r.Role, RequestID: r.RequestID,
		TraceID: r.TraceID, SpanID: r.SpanID, OrderID: r.OrderID, EventID: r.EventID, DecisionID: r.DecisionID,
		Endpoint: r.Endpoint, Status: r.Status, Degraded: r.Degraded, Outcome: r.Outcome, Required: r.Required,
		Attempt: r.Attempt, LatencyMS: r.LatencyMS, CallSlot: r.CallSlot, QueueSlot: r.QueueSlot,
		DatastoreSlot: r.DatastoreSlot, Kind: r.DatastoreKind, Op: r.Op}))
}

// Metric implements ElementSink.
func (p *ArenaProjector) Metric(m ArenaMetricSeries) error {
	if !p.ready() {
		return nil
	}
	s := MetricSeries{Name: m.Name, Service: m.Service, Endpoint: m.Endpoint, Status: m.Status, CallSlot: m.CallSlot,
		QueueSlot: m.QueueSlot, DatastoreSlot: m.DatastoreSlot, Kind: m.DatastoreKind, Op: m.Op, Outcome: m.Outcome,
		Reason: m.Reason, Attempt: m.Attempt, LE: m.BucketLE, Samples: make([]Sample, 0, len(m.Samples))}
	step := time.Duration(p.Step()) * time.Second
	for i, smp := range m.Samples {
		// gaps are allowed and stay gaps; every sample must sit on the grid
		if i > 0 && (m.Samples[i].At.Sub(m.Samples[i-1].At)%step != 0 || !m.Samples[i].At.After(m.Samples[i-1].At)) {
			return p.keep(fmt.Errorf("%w: series %s", ErrStepIrregular, m.Name))
		}
		s.Samples = append(s.Samples, Sample{TS: p.rel(smp.At), V: smp.Value})
	}

	return p.keep(p.ew.Metric(s))
}

// Span implements ElementSink.
func (p *ArenaProjector) Span(s ArenaSpan) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Span(Span{TraceID: s.TraceID, SpanID: s.SpanID, ParentSpanID: s.ParentSpanID, Service: s.Service,
		Name: s.Name, Kind: s.Kind, StartS: p.rel(s.Start), EndS: p.rel(s.End), Status: s.Status, HTTPMethod: s.HTTPMethod,
		HTTPRoute: s.HTTPRoute, HTTPStatusCode: s.HTTPStatusCode, DBOperation: s.DBOperation, CallSlot: s.CallSlot,
		QueueSlot: s.QueueSlot, DatastoreSlot: s.DatastoreSlot, EndpointIndex: s.EndpointIndex,
		ConsumerAttempt: s.ConsumerAttempt, MessageID: s.MessageID, CacheHit: s.CacheHit}))
}

// Pod implements ElementSink.
func (p *ArenaProjector) Pod(x ArenaPodStatus) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Pod(PodStatus{ObservedS: p.rel(x.ObservedAt), Workload: x.Workload, Pod: x.Pod,
		Phase: x.Phase, Ready: x.Ready, Containers: x.Containers}))
}

// Deployment implements ElementSink.
func (p *ArenaProjector) Deployment(d ArenaDeploymentStatus) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Deployment(DeploymentStatus{ObservedS: p.rel(d.ObservedAt), Workload: d.Workload, Revision: d.Revision,
		DesiredReplicas: d.DesiredReplicas, ReadyReplicas: d.ReadyReplicas, AvailableReplicas: d.AvailableReplicas,
		UpdatedReplicas: d.UpdatedReplicas, UnavailableReplicas: d.UnavailableReplicas, Available: d.Available,
		Progressing: d.Progressing, ProgressingReason: d.ProgressingReason}))
}

// Event implements ElementSink.
func (p *ArenaProjector) Event(e ArenaKubernetesEvent) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Event(KubernetesEvent{TS: p.rel(e.At), Type: e.Type, Reason: e.Reason,
		ObjectKind: e.ObjectKind, ObjectName: e.ObjectName, Count: e.Count}))
}

// Rollout implements ElementSink.
func (p *ArenaProjector) Rollout(r ArenaRollout) error {
	if !p.ready() {
		return nil
	}

	return p.keep(p.ew.Rollout(projectRollout(r, p.rel)))
}

// EndRecords releases the projector's buffers once the view has streamed.
func (p *ArenaProjector) EndRecords() {
	if p.ready() {
		p.keep(p.ew.EndRecords())
	}
}

// Finish writes the episode's remaining files once the view is verified.
func (p *ArenaProjector) Finish(brainViewSHA256, kind string) ([]WrittenFile, error) {
	if p.err != nil {
		return nil, p.err
	}
	if p.ew == nil {
		return nil, fmt.Errorf("%w: no BrainView header was projected", ErrInvalidEpisode)
	}
	files, err := p.ew.Finish(OpaqueEpisodeID(brainViewSHA256), Origin{Kind: kind, BrainViewSchema: BrainViewSchema, BrainViewSHA256: brainViewSHA256})
	p.keep(err)

	return files, err
}

// DiscardSink verifies without keeping anything (plan runs).
type DiscardSink struct{}

func (DiscardSink) Header(string, ArenaWindow, ArenaCompleteness) error { return nil }
func (DiscardSink) Log(ArenaLogRecord) error                            { return nil }
func (DiscardSink) Metric(ArenaMetricSeries) error                      { return nil }
func (DiscardSink) Span(ArenaSpan) error                                { return nil }
func (DiscardSink) Pod(ArenaPodStatus) error                            { return nil }
func (DiscardSink) Deployment(ArenaDeploymentStatus) error              { return nil }
func (DiscardSink) Event(ArenaKubernetesEvent) error                    { return nil }
func (DiscardSink) Rollout(ArenaRollout) error                          { return nil }
