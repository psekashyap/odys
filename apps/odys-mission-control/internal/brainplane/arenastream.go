package brainplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"strings"
)

// Streaming verification of arena.brainview.v1 (G4).
//
// VerifyArenaStream reaches exactly the verdict DecodeArenaView reaches on
// the same bytes, with memory bounded by the largest single element rather
// than by the view:
//
//   - every element (log, metric series, span, pod, deployment, event, and
//     the small header sections) is decoded strictly from the stream, then
//     re-encoded the way MarshalArenaView would encode it; the sha256 of
//     that canonical stream must equal the sha256 of the input, so the input
//     is byte-identical to its canonical form without ever being held;
//   - canonical order is checked between adjacent elements with the same
//     comparators canonical() sorts by (ties: default json.Marshal bytes);
//   - Validate's rules run per element (viewValidator, shared with Validate),
//     the completeness rules once the counts are known.
//
// Verdict precedence mirrors DecodeArenaView: a strict-decode error (syntax,
// unknown field, wrong type, trailing data) is ErrArenaViewInvalid; else a
// wrong schema version is ErrArenaViewSchema; else a Validate or
// canonical-form error is ErrArenaViewInvalid.

// ElementSink receives every verified element in stream order. The values
// are only valid for the call; a sink copies what it keeps. A sink error
// aborts verification.
type ElementSink interface {
	Header(schema string, w ArenaWindow, c ArenaCompleteness) error
	Log(ArenaLogRecord) error
	Metric(ArenaMetricSeries) error
	Span(ArenaSpan) error
	Pod(ArenaPodStatus) error
	Deployment(ArenaDeploymentStatus) error
	Event(ArenaKubernetesEvent) error
	Rollout(ArenaRollout) error
}

// StreamSummary describes a verified view.
type StreamSummary struct {
	SHA256      string
	Bytes       int64
	Logs        int
	Metrics     int
	Spans       int
	Pods        int
	Deployments int
	Events      int
	Rollouts    int
	MaxElement  int64
}

// ErrElementTooLarge is a RESOURCE_LIMIT refusal: one element exceeds the
// streaming element budget.
var ErrElementTooLarge = errors.New("brainplane: BrainView element exceeds the streaming element budget")

// DefaultMaxElementBytes bounds one element (one log, span, metric series
// with its samples, pod, deployment or event).
const DefaultMaxElementBytes = 8 << 20

// elementReader counts the bytes consumed since the last mark and refuses
// a single value larger than max (the decoder reads ahead by at most its
// buffer, a few KiB, so the bound is max plus that).
type elementReader struct {
	r     io.Reader
	n     int64 // since mark
	total int64
	max   int64
	hash  hash.Hash
	over  bool
}

func (e *elementReader) Read(p []byte) (int, error) {
	if e.n > e.max {
		e.over = true
		return 0, ErrElementTooLarge
	}
	if rem := e.max - e.n; rem < int64(len(p)) { // rem >= 0 here; no overflow
		p = p[:rem+1]
	}
	n, err := e.r.Read(p)
	e.n += int64(n)
	e.total += int64(n)
	e.hash.Write(p[:n])

	return n, err
}

func (e *elementReader) mark() { e.n = 0 }

type streamVerifier struct {
	rc      bool // the release-candidate shape (ViewShape)
	dec     *json.Decoder
	in      *elementReader
	canon   hash.Hash
	enc     *json.Encoder
	sink    ElementSink
	val     *viewValidator
	sum     StreamSummary
	strict  error  // first strict-decode error
	schema  string // the decoded schema_version ("" when absent, as in a whole decode)
	invalid error  // first Validate or canonical-form error
}

func (s *streamVerifier) noncanonical(format string, args ...any) {
	if s.invalid == nil {
		s.invalid = fmt.Errorf("%w: not canonical: "+format, append([]any{ErrArenaViewInvalid}, args...)...)
	}
}

func (s *streamVerifier) emit(b string) { s.canon.Write([]byte(b)) }

// encode writes v's canonical (non-HTML-escaped, compact) encoding to the
// canonical hash.
func (s *streamVerifier) encode(v any) {
	_ = s.enc.Encode(v) // the encoder's trailing newline is stripped by canonWriter
}

// canonWriter strips the encoder's trailing newline before hashing.
type canonWriter struct{ h hash.Hash }

func (c canonWriter) Write(p []byte) (int, error) {
	c.h.Write(bytes.TrimSuffix(p, []byte("\n")))

	return len(p), nil
}

// decodeValue strictly decodes the next value into v, bounding its size.
func (s *streamVerifier) decodeValue(v any) error {
	s.in.mark()
	err := s.dec.Decode(v)
	if s.in.over || errors.Is(err, ErrElementTooLarge) {
		return ErrElementTooLarge
	}
	if n := s.in.n; n > s.sum.MaxElement {
		s.sum.MaxElement = n
	}

	return err
}

func (s *streamVerifier) delim(want json.Delim) error {
	tok, err := s.dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); !ok || d != want {
		return fmt.Errorf("expected %v", want)
	}

	return nil
}

var arenaKeys = []string{"schema_version", "window", "completeness", "logs", "metrics", "traces", "kubernetes"}
var kubeKeys = []string{"pods", "deployments", "events", "rollouts"}

// kubeRequired is how many kubeKeys every view carries; rollouts is
// omitted when there are none (brainview: omitempty).
const kubeRequired = 3

// VerifyArenaStream verifies the BrainView read from r; see the package
// comment above. maxElement <= 0 means DefaultMaxElementBytes.
func VerifyArenaStream(r io.Reader, sink ElementSink, maxElement int64) (StreamSummary, error) {
	return VerifyArenaStreamShape(r, sink, maxElement, ShapeArena72427b7)
}

// VerifyArenaStreamShape is VerifyArenaStream under the rules of shape
// (DecodeArenaViewShape's verdict on the same bytes).
func VerifyArenaStreamShape(r io.Reader, sink ElementSink, maxElement int64, shape ViewShape) (StreamSummary, error) {
	if maxElement <= 0 {
		maxElement = DefaultMaxElementBytes
	}
	in := &elementReader{r: r, max: maxElement, hash: sha256.New()}
	s := &streamVerifier{rc: shape == ShapeRC5S, in: in, canon: sha256.New(), sink: sink, val: newShapeValidator(shape)}
	s.dec = json.NewDecoder(in)
	s.dec.DisallowUnknownFields()
	s.enc = json.NewEncoder(canonWriter{s.canon})
	s.enc.SetEscapeHTML(false)

	err := s.run()
	if errors.Is(err, ErrElementTooLarge) {
		// the caller (the CP6 reader) keeps consuming the member for its
		// digest; nothing more is read here
		return s.sum, fmt.Errorf("%w (%d bytes)", ErrElementTooLarge, maxElement)
	}
	if err != nil {
		// consume the rest so the digest covers the whole input
		in.max = math.MaxInt64
		_, _ = io.Copy(io.Discard, in)
		s.sum.Bytes = in.total
		s.sum.SHA256 = hex.EncodeToString(in.hash.Sum(nil))
		var se sinkError
		if errors.As(err, &se) {
			return s.sum, se.err
		}
		if s.strict == nil {
			s.strict = err
		}
	}
	// drain whatever the decoder did not consume, so the input digest covers
	// every byte; anything left after the value is trailing data
	if s.strict == nil {
		// the tail is read incrementally in fixed buffers (never through the
		// decoder, whose buffer would hold a whitespace run whole) and with
		// no element budget, so every byte reaches the digest
		in.max = math.MaxInt64
		first, found, nonEmpty := scanTail(io.MultiReader(s.dec.Buffered(), in))
		switch {
		case found && first != ']' && first != '}':
			// the whole decoder's rule: json.Decoder.More reports another
			// value unless the next non-space byte is ']' or '}'
			s.strict = errors.New("trailing data")
		case nonEmpty:
			// whitespace, or bytes after a ']' or '}': only non-canonical
			s.noncanonical("trailing bytes")
		}
	}
	s.sum.Bytes = in.total
	s.sum.SHA256 = hex.EncodeToString(in.hash.Sum(nil))
	switch {
	case s.strict != nil:
		return s.sum, fmt.Errorf("%w: %v", ErrArenaViewInvalid, s.strict)
	case s.schema != BrainViewSchema:
		return s.sum, fmt.Errorf("%w: %q", ErrArenaViewSchema, s.schema)
	}
	if err := s.val.finish(); err != nil {
		return s.sum, err
	}
	if s.invalid != nil {
		return s.sum, s.invalid
	}
	if hex.EncodeToString(s.canon.Sum(nil)) != s.sum.SHA256 {
		return s.sum, fmt.Errorf("%w: not canonical", ErrArenaViewInvalid)
	}

	return s.sum, nil
}

// tailBuffer is the fixed read size of the trailing-data scan.
const tailBuffer = 32 << 10

// scanTail reads r to its end in fixed buffers and reports the first byte
// that is not JSON whitespace, whether there was one, and whether r held
// any byte at all. A read error ends the scan; the caller's digest, which
// then covers less than the member, makes the archive refuse it.
func scanTail(r io.Reader) (first byte, found, nonEmpty bool) {
	buf := make([]byte, tailBuffer)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			nonEmpty = true
		}
		for _, c := range buf[:n] {
			if !found && c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				first, found = c, true
			}
		}
		if err != nil {
			return first, found, nonEmpty
		}
	}
}

type sinkError struct{ err error }

func (e sinkError) Error() string { return e.err.Error() }

func (s *streamVerifier) toSink(err error) error {
	if err != nil {
		return sinkError{err}
	}

	return nil
}

func (s *streamVerifier) run() error {
	tok, err := s.dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		// a whole decode of null yields the zero view
		s.noncanonical("null view")

		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("json: cannot unmarshal into the view")
	}
	s.emit("{")
	next := 0
	var window ArenaWindow
	var completeness ArenaCompleteness
	headerSent := false
	sendHeader := func(schema string) error {
		if headerSent || s.sink == nil {
			return nil
		}
		headerSent = true

		return s.toSink(s.sink.Header(schema, window, completeness))
	}
	schema := ""
	defer func() { s.schema = schema }()
	for s.dec.More() {
		tok, err := s.dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		idx := indexOf(arenaKeys, key)
		if idx < 0 {
			return fmt.Errorf("json: unknown field %q", key)
		}
		if idx != next {
			s.noncanonical("field %q out of order", key)
		}
		next = idx + 1
		if idx > 0 {
			s.emit(",")
		}
		key = arenaKeys[idx]
		s.emit(`"` + key + `":`)
		switch key {
		case "schema_version":
			if err := s.decodeValue(&schema); err != nil {
				return err
			}
			s.encode(schema)
		case "window":
			if err := s.decodeValue(&window); err != nil {
				return err
			}
			if !s.rc && window.MetricsFrom != nil {
				return fmt.Errorf("json: unknown field %q", "metrics_from")
			}
			s.encode(window)
			s.val.header(schema, window)
		case "completeness":
			if err := s.decodeValue(&completeness); err != nil {
				return err
			}
			if !s.rc && coverageMetricsFrom(completeness) {
				return fmt.Errorf("json: unknown field %q", "metrics_from")
			}
			s.encode(completeness)
			s.val.completeness = completeness
		case "logs":
			if err := sendHeader(schema); err != nil {
				return err
			}
			var prev *ArenaLogRecord
			if err := s.array(func(i int) error {
				var r ArenaLogRecord
				if err := s.decodeValue(&r); err != nil {
					return err
				}
				s.encode(r)
				if prev != nil && lessByKey(r, *prev, cmpLog) {
					s.noncanonical("logs[%d] out of order", i)
				}
				prev = &r
				s.val.log(i, r)
				s.sum.Logs++
				if s.sink != nil {
					return s.toSink(s.sink.Log(r))
				}

				return nil
			}); err != nil {
				return err
			}
		case "metrics":
			if err := sendHeader(schema); err != nil {
				return err
			}
			var prev *ArenaMetricSeries
			if err := s.array(func(i int) error {
				var m ArenaMetricSeries
				if err := s.decodeValue(&m); err != nil {
					return err
				}
				if !s.rc && m.Attempt != "" {
					return fmt.Errorf("json: unknown field %q", "attempt")
				}
				if m.Samples == nil {
					m.Samples = []ArenaSample{}
				}
				s.encode(m)
				for j := 1; j < len(m.Samples); j++ {
					if lessSample(m.Samples[j], m.Samples[j-1]) {
						s.noncanonical("metrics[%d] samples out of order", i)
					}
				}
				if prev != nil && lessByKey(m, *prev, cmpMetric) {
					s.noncanonical("metrics[%d] out of order", i)
				}
				prev = &m
				s.val.metric(i, m)
				s.sum.Metrics++
				if s.sink != nil {
					return s.toSink(s.sink.Metric(m))
				}

				return nil
			}); err != nil {
				return err
			}
		case "traces":
			if err := sendHeader(schema); err != nil {
				return err
			}
			var prev *ArenaSpan
			if err := s.array(func(i int) error {
				var sp ArenaSpan
				if err := s.decodeValue(&sp); err != nil {
					return err
				}
				s.encode(sp)
				if prev != nil && lessByKey(sp, *prev, cmpSpan) {
					s.noncanonical("traces[%d] out of order", i)
				}
				prev = &sp
				s.val.trace(i, sp)
				s.sum.Spans++
				if s.sink != nil {
					return s.toSink(s.sink.Span(sp))
				}

				return nil
			}); err != nil {
				return err
			}
		case "kubernetes":
			if err := sendHeader(schema); err != nil {
				return err
			}
			if err := s.kubernetes(); err != nil {
				return err
			}
		}
	}
	if next != len(arenaKeys) {
		s.noncanonical("missing fields")
	}
	if err := s.delim('}'); err != nil {
		return err
	}
	s.emit("}")

	return sendHeader(schema)
}

// array streams one JSON array, emitting its canonical framing; a null
// array is accepted by the decoder but encodes as [] canonically.
func (s *streamVerifier) array(each func(i int) error) error {
	tok, err := s.dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		s.noncanonical("null array")
		s.emit("[]")

		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return fmt.Errorf("json: expected array")
	}
	s.emit("[")
	for i := 0; s.dec.More(); i++ {
		if i > 0 {
			s.emit(",")
		}
		if err := each(i); err != nil {
			return err
		}
	}
	if err := s.delim(']'); err != nil {
		return err
	}
	s.emit("]")

	return nil
}

func (s *streamVerifier) kubernetes() error {
	tok, err := s.dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		s.noncanonical("null kubernetes")
		s.emit(`{"pods":[],"deployments":[],"events":[]}`)

		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return fmt.Errorf("json: expected object")
	}
	s.emit("{")
	next := 0
	for s.dec.More() {
		tok, err := s.dec.Token()
		if err != nil {
			return err
		}
		key, _ := tok.(string)
		idx := indexOf(kubeKeys, key)
		if idx < 0 {
			return fmt.Errorf("json: unknown field %q", key)
		}
		if idx != next {
			s.noncanonical("kubernetes field %q out of order", key)
		}
		next = idx + 1
		if idx > 0 {
			s.emit(",")
		}
		key = kubeKeys[idx]
		s.emit(`"` + key + `":`)
		switch key {
		case "pods":
			var prev *ArenaPodStatus
			err = s.array(func(i int) error {
				var p ArenaPodStatus
				if err := s.decodeValue(&p); err != nil {
					return err
				}
				if p.Containers == nil {
					p.Containers = []ContainerStatus{}
				}
				s.encode(p)
				for j := 1; j < len(p.Containers); j++ {
					if lessByKey(p.Containers[j], p.Containers[j-1], cmpContainer) {
						s.noncanonical("pods[%d] containers out of order", i)
					}
				}
				if prev != nil && lessByKey(p, *prev, cmpPod) {
					s.noncanonical("pods[%d] out of order", i)
				}
				prev = &p
				s.val.pod(p)
				s.sum.Pods++
				if s.sink != nil {
					return s.toSink(s.sink.Pod(p))
				}

				return nil
			})
		case "deployments":
			var prev *ArenaDeploymentStatus
			err = s.array(func(i int) error {
				var d ArenaDeploymentStatus
				if err := s.decodeValue(&d); err != nil {
					return err
				}
				s.encode(d)
				if prev != nil && lessByKey(d, *prev, cmpDeployment) {
					s.noncanonical("deployments[%d] out of order", i)
				}
				prev = &d
				s.val.deployment(d)
				s.sum.Deployments++
				if s.sink != nil {
					return s.toSink(s.sink.Deployment(d))
				}

				return nil
			})
		case "events":
			var prev *ArenaKubernetesEvent
			err = s.array(func(i int) error {
				var e ArenaKubernetesEvent
				if err := s.decodeValue(&e); err != nil {
					return err
				}
				s.encode(e)
				if prev != nil && lessByKey(e, *prev, cmpEvent) {
					s.noncanonical("events[%d] out of order", i)
				}
				prev = &e
				s.val.event(e)
				s.sum.Events++
				if s.sink != nil {
					return s.toSink(s.sink.Event(e))
				}

				return nil
			})
		case "rollouts":
			var prev *ArenaRollout
			n := 0
			err = s.array(func(i int) error {
				var r ArenaRollout
				if err := s.decodeValue(&r); err != nil {
					return err
				}
				s.encode(r)
				if prev != nil && lessByKey(r, *prev, cmpRollout) {
					s.noncanonical("rollouts[%d] out of order", i)
				}
				prev = &r
				s.val.rollout(i, r)
				s.sum.Rollouts++
				n++
				if s.sink != nil {
					return s.toSink(s.sink.Rollout(r))
				}

				return nil
			})
			if err == nil && n == 0 {
				s.noncanonical("empty rollouts (omitted when there are none)")
			}
		}
		if err != nil {
			return err
		}
	}
	if next < kubeRequired {
		s.noncanonical("missing kubernetes fields")
	}
	if err := s.delim('}'); err != nil {
		return err
	}
	s.emit("}")

	return nil
}

// indexOf finds key the way encoding/json matches object keys to struct
// fields: an exact match first, else case-insensitively. The canonical
// re-encoding uses the exact key, so any other spelling is non-canonical.
func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	for i, v := range xs {
		if strings.EqualFold(v, x) {
			return i
		}
	}

	return -1
}

// lessByKey is canonical()'s order: the primary comparator, then the
// default json.Marshal encoding as the total tie-break.
func lessByKey[T any](a, b T, cmp func(a, b T) int) bool {
	if c := cmp(a, b); c != 0 {
		return c < 0
	}
	ba, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)

	return bytes.Compare(ba, bb) < 0
}

func lessSample(a, b ArenaSample) bool {
	if !a.At.Equal(b.At) {
		return a.At.Before(b.At)
	}

	return a.Value < b.Value
}

// CollectSink rebuilds the whole view from the stream. It holds every
// element, so it is only for small views and for tests; bounded consumers
// write elements out as they arrive.
type CollectSink struct{ View ArenaView }

func (c *CollectSink) Header(schema string, w ArenaWindow, comp ArenaCompleteness) error {
	c.View.SchemaVersion, c.View.Window, c.View.Completeness = schema, w, comp
	c.View.Logs, c.View.Metrics, c.View.Traces = []ArenaLogRecord{}, []ArenaMetricSeries{}, []ArenaSpan{}
	c.View.Kubernetes = ArenaKubernetesView{Pods: []ArenaPodStatus{}, Deployments: []ArenaDeploymentStatus{}, Events: []ArenaKubernetesEvent{}}

	return nil
}
func (c *CollectSink) Log(r ArenaLogRecord) error { c.View.Logs = append(c.View.Logs, r); return nil }
func (c *CollectSink) Metric(m ArenaMetricSeries) error {
	c.View.Metrics = append(c.View.Metrics, m)
	return nil
}
func (c *CollectSink) Span(s ArenaSpan) error { c.View.Traces = append(c.View.Traces, s); return nil }
func (c *CollectSink) Pod(p ArenaPodStatus) error {
	c.View.Kubernetes.Pods = append(c.View.Kubernetes.Pods, p)
	return nil
}
func (c *CollectSink) Deployment(d ArenaDeploymentStatus) error {
	c.View.Kubernetes.Deployments = append(c.View.Kubernetes.Deployments, d)
	return nil
}
func (c *CollectSink) Event(e ArenaKubernetesEvent) error {
	c.View.Kubernetes.Events = append(c.View.Kubernetes.Events, e)
	return nil
}
func (c *CollectSink) Rollout(r ArenaRollout) error {
	c.View.Kubernetes.Rollouts = append(c.View.Kubernetes.Rollouts, r)
	return nil
}
