package brainplane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// ArenaViewWriter encodes an arena.brainview.v1 view element by element,
// byte-identical to MarshalArenaView when the elements arrive in canonical
// order (use the Sort* helpers per section). It exists to produce labelled
// SYNTHETIC views too large to hold in memory; the exporter's streaming
// verifier still decides whether the bytes are canonical.
type ArenaViewWriter struct {
	w       io.Writer
	enc     *json.Encoder
	buf     bytes.Buffer
	section int
	n       int
	err     error
}

// Sections, in the order the view encodes them.
const (
	secLogs = iota
	secMetrics
	secTraces
	secPods
	secDeployments
	secEvents
	secRollouts
	secClosed
)

// sectionOpen opens each section; rollouts only when one is written (the
// view omits an empty rollouts list).
var sectionOpen = [...]string{`,"logs":[`, `],"metrics":[`, `],"traces":[`, `],"kubernetes":{"pods":[`, `],"deployments":[`, `],"events":[`, `],"rollouts":[`, `]}}`}

// NewArenaViewWriter writes the view header to w.
func NewArenaViewWriter(w io.Writer, schema string, win ArenaWindow, c ArenaCompleteness) *ArenaViewWriter {
	a := &ArenaViewWriter{w: w}
	a.enc = json.NewEncoder(&a.buf)
	a.enc.SetEscapeHTML(false)
	a.raw(`{"schema_version":`)
	a.value(schema)
	a.raw(`,"window":`)
	a.value(win)
	a.raw(`,"completeness":`)
	a.value(c)
	a.raw(sectionOpen[secLogs])

	return a
}

func (a *ArenaViewWriter) raw(s string) {
	if a.err == nil {
		_, a.err = io.WriteString(a.w, s)
	}
}

func (a *ArenaViewWriter) value(v any) {
	if a.err != nil {
		return
	}
	a.buf.Reset()
	if a.err = a.enc.Encode(v); a.err == nil {
		_, a.err = a.w.Write(bytes.TrimSuffix(a.buf.Bytes(), []byte("\n")))
	}
}

func (a *ArenaViewWriter) element(sec int, v any) error {
	if sec < a.section {
		return fmt.Errorf("brainplane: view section %d after section %d", sec, a.section)
	}
	for a.section < sec {
		a.section++
		a.raw(sectionOpen[a.section])
		a.n = 0
	}
	if a.n > 0 {
		a.raw(",")
	}
	a.value(v)
	a.n++

	return a.err
}

// Log writes the next log record.
func (a *ArenaViewWriter) Log(r ArenaLogRecord) error { return a.element(secLogs, r) }

// Metric writes the next metric series.
func (a *ArenaViewWriter) Metric(m ArenaMetricSeries) error { return a.element(secMetrics, m) }

// Span writes the next span.
func (a *ArenaViewWriter) Span(s ArenaSpan) error { return a.element(secTraces, s) }

// Pod writes the next pod status.
func (a *ArenaViewWriter) Pod(p ArenaPodStatus) error { return a.element(secPods, p) }

// Deployment writes the next deployment status.
func (a *ArenaViewWriter) Deployment(d ArenaDeploymentStatus) error {
	return a.element(secDeployments, d)
}

// Event writes the next Kubernetes event.
func (a *ArenaViewWriter) Event(e ArenaKubernetesEvent) error { return a.element(secEvents, e) }

// Rollout writes the next rollout.
func (a *ArenaViewWriter) Rollout(r ArenaRollout) error { return a.element(secRollouts, r) }

// Close writes every remaining section and the closing braces; the
// rollouts section only if a rollout was written.
func (a *ArenaViewWriter) Close() error {
	for a.section < secEvents {
		a.section++
		a.raw(sectionOpen[a.section])
	}
	if a.section < secClosed {
		a.section = secClosed
		a.raw(sectionOpen[secClosed])
	}

	return a.err
}

// SortArenaLogs sorts log records into canonical order.
func SortArenaLogs(xs []ArenaLogRecord) { sortedByKey(xs, cmpLog) }

// SortArenaSpans sorts spans into canonical order.
func SortArenaSpans(xs []ArenaSpan) { sortedByKey(xs, cmpSpan) }

// CanonicalArenaParts returns the metric series and Kubernetes view of v in
// canonical order (what MarshalArenaView would encode).
func CanonicalArenaParts(v ArenaView) ([]ArenaMetricSeries, ArenaKubernetesView) {
	c := v.canonical()

	return c.Metrics, c.Kubernetes
}
