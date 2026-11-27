package tracesink

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultMaxSpans and DefaultMaxBytes are the library defaults a bare
// NewStore(0) uses. They exist for in-process tests only: the deployed sink
// refuses to start without an explicit retention contract (see Retention),
// so no world can silently inherit them (LD-001).
const (
	DefaultMaxSpans = 50_000
	DefaultMaxBytes = int64(64 << 20)
)

// MaxQuerySpans bounds one readback response. A window holding more spans is
// refused with ErrWindowTooLarge rather than answered, so the sink never
// builds an unbounded response and the reader narrows the window instead
// (the readback client slices the requested window; see liveworld).
const MaxQuerySpans = 30_000

// ErrWindowTooLarge reports a query window that holds more than the
// per-response bound.
var ErrWindowTooLarge = errors.New("tracesink: query window holds more spans than one response may carry")

// ErrBarrierInFuture reports a delivery barrier the sink has not reached
// yet: a barrier that could still admit spans is no barrier.
var ErrBarrierInFuture = errors.New("tracesink: delivery barrier is after the sink's own clock")

// Store holds the spans of one episode. It is safe for concurrent use: the
// OTLP receiver appends, the readback endpoint reads.
//
// Retention is a FIFO over ingestion order bounded by both a span count and
// an estimated retained-byte budget. When either bound is reached the
// OLDEST-INGESTED spans are discarded, never the newest: dropping the
// newest would silently lose the fault interval.
//
// Ingestion order is not event-time order (spans are exported when they
// END, in SDK batches), so eviction cannot be summarised by "the oldest
// retained start". Instead the store records, exactly, the latest start
// instant among every span it ever evicted (EvictedThrough). A requested
// window whose start lies strictly after that watermark lost nothing to
// retention, however old or out of order the evicted spans were; a window
// at or before it may have, and is INCOMPLETE (LD-002).
//
// Every span is stamped with the sink-clock instant it was accepted. A
// query AS OF a delivery barrier returns only what had been delivered by
// then and counts, separately, in-window spans delivered after it: the
// logical window a reader assessed can never change afterwards (F1-02).
type Store struct {
	retention Retention
	// now is the sink's own clock (time.Now outside tests).
	now func() time.Time

	mu sync.Mutex
	// spans[head:] is the retained FIFO. Eviction advances head; the
	// backing array is compacted once the evicted prefix dominates, so an
	// Add at the bound is amortised O(batch), not O(retained). ingested
	// runs parallel to spans: the instant each span was accepted.
	spans    []Span
	ingested []time.Time
	head     int
	bytes    int64
	received int
	dropped  int

	captureStart   time.Time
	newestStart    time.Time
	evictedThrough time.Time
	// evictedIngestThrough is when the last evicted span was accepted.
	// Eviction is FIFO over ingestion, so every evicted span was accepted
	// at or before it.
	evictedIngestThrough time.Time

	// rejected counts spans refused by ingest admission (Receiver.Export)
	// and rejectedThroughNs is the latest start (unix ns) among them. They
	// are atomics, not under mu: a refused export must never wait behind
	// the admitted ones it was refused to protect (D6-RC-05).
	rejected          atomic.Int64
	rejectedThroughNs atomic.Int64

	// compactions counts compact calls that moved spans (tests prove
	// compaction is amortized).
	compactions int
}

// NoteRejected records spans ingest admission refused. latestStart is the
// latest start among them (zero if unknown, which makes every window
// unprovable, see Assess).
func (s *Store) NoteRejected(spans int, latestStart time.Time) {
	if spans <= 0 {
		return
	}
	s.rejected.Add(int64(spans))
	if latestStart.IsZero() {
		return
	}
	ns := latestStart.UnixNano()
	for {
		current := s.rejectedThroughNs.Load()
		if ns <= current || s.rejectedThroughNs.CompareAndSwap(current, ns) {
			return
		}
	}
}

// RejectedSpans reports how many spans ingest admission refused.
func (s *Store) RejectedSpans() int {
	return int(s.rejected.Load())
}

func (s *Store) rejectedThrough() time.Time {
	ns := s.rejectedThroughNs.Load()
	if ns == 0 {
		return time.Time{}
	}

	return time.Unix(0, ns).UTC()
}

// NewStore returns a store bounded to max spans and DefaultMaxBytes, with
// the capture start taken from the wall clock. max <= 0 means
// DefaultMaxSpans. It is the in-process form; the deployed sink uses
// NewBoundedStore with an explicit, validated Retention.
func NewStore(max int) *Store {
	if max <= 0 {
		max = DefaultMaxSpans
	}

	return &Store{
		retention:    Retention{MaxSpans: max, MaxBytes: DefaultMaxBytes},
		now:          time.Now,
		captureStart: time.Now().UTC(),
	}
}

// NewBoundedStore returns a store with an explicit retention contract.
// captureStart is the instant the sink began accepting spans: nothing that
// was exported before it can be in the store, so a window starting before
// it is never provably complete.
func NewBoundedStore(r Retention, captureStart time.Time) (*Store, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	if captureStart.IsZero() {
		return nil, errors.New("tracesink: capture start is required")
	}

	store := &Store{retention: r, now: time.Now, captureStart: captureStart.UTC()}
	store.reserve()

	return store, nil
}

// reserve allocates retained-span storage once, at its slot capacity, so
// ingestion never grows it by append-doubling: the slot array is a fixed,
// modelled cost (Retention.SpanSlotBytes), not a transient 2x spike
// (D6-RC-05).
func (s *Store) reserve() {
	slots := s.retention.SlotCapacity()
	if cap(s.spans) >= slots {
		return
	}
	spans := make([]Span, len(s.spans)-s.head, slots)
	copy(spans, s.spans[s.head:])
	ingested := make([]time.Time, len(s.ingested)-s.head, slots)
	copy(ingested, s.ingested[s.head:])
	s.spans, s.ingested, s.head = spans, ingested, 0
}

// evictHead discards the oldest retained span.
func (s *Store) evictHead() {
	evicted := s.spans[s.head]
	s.bytes -= EstimatedSpanBytes(evicted)
	if evicted.Start.After(s.evictedThrough) {
		s.evictedThrough = evicted.Start
	}
	s.evictedIngestThrough = s.ingested[s.head]
	// Release the evicted span's maps to the collector now.
	s.spans[s.head] = Span{}
	s.head++
	s.dropped++
}

// compact moves the retained FIFO to the front of its storage.
func (s *Store) compact() {
	if s.head == 0 {
		return
	}
	n := copy(s.spans, s.spans[s.head:])
	clear(s.spans[n:])
	s.spans = s.spans[:n]
	copy(s.ingested, s.ingested[s.head:])
	s.ingested = s.ingested[:n]
	s.head = 0
	s.compactions++
}

// Add appends spans, discarding the oldest-ingested once a bound is reached.
//
// Retention never exceeds MaxSpans and storage never grows past its
// preallocated slot capacity: room is made by FIFO eviction before
// appending, a batch larger than the whole bound keeps only its
// newest MaxSpans spans (the rest are evicted, oldest first, exactly as if
// appended then evicted), and the byte bound is enforced afterwards.
func (s *Store) Add(spans ...Span) {
	if len(spans) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reserve()
	at := s.now().UTC()
	s.received += len(spans)
	for i := range spans {
		if spans[i].Start.After(s.newestStart) {
			s.newestStart = spans[i].Start
		}
	}

	// The oldest part of an oversized batch is evicted at once: it is
	// older-ingested than the batch's own tail, and every retained span
	// is older still, so the retained set is evicted first.
	if over := len(spans) - s.retention.MaxSpans; over > 0 {
		for s.head < len(s.spans) {
			s.evictHead()
		}
		for _, sp := range spans[:over] {
			if sp.Start.After(s.evictedThrough) {
				s.evictedThrough = sp.Start
			}
			s.evictedIngestThrough = at
			s.dropped++
		}
		spans = spans[over:]
	}

	for s.head < len(s.spans) && len(s.spans)-s.head+len(spans) > s.retention.MaxSpans {
		s.evictHead()
	}
	if len(s.spans)+len(spans) > cap(s.spans) {
		s.compact()
	}
	for i := range spans {
		s.bytes += EstimatedSpanBytes(spans[i])
		s.ingested = append(s.ingested, at)
	}
	s.spans = append(s.spans, spans...)

	for s.head < len(s.spans) && s.bytes > s.retention.MaxBytes {
		s.evictHead()
	}

	if s.head > 0 && s.head >= len(s.spans)-s.head {
		s.compact()
	}
}

// Query returns the retained spans whose start instant lies in [start, end],
// sorted by (start, trace id, span id) so the document is deterministic for
// a given retained set, together with the retention report the reader
// assesses window completeness from (see Assess).
//
// A zero start or end means unbounded on that side. Query itself is not
// response-bounded; the HTTP readback uses QueryBounded.
func (s *Store) Query(start, end time.Time) Document {
	doc, _ := s.query(start, end, 0, time.Time{})

	return doc
}

// QueryBounded is Query refusing, with ErrWindowTooLarge, a window holding
// more than limit spans. It stops copying as soon as the bound is exceeded,
// so an oversized request costs a scan, not a second copy of the store.
//
// A non-zero asOf is a delivery barrier on the sink's own clock: only spans
// accepted at or before it are returned, the capture horizon is the one
// the sink had reached by then, and in-range spans accepted after it are
// counted in LateInWindow instead of being returned. Reading the same
// window as of the same barrier therefore always yields the same spans,
// however many late spans arrive afterwards (F1-02). A barrier the sink's
// clock has not reached yet is refused with ErrBarrierInFuture.
func (s *Store) QueryBounded(start, end time.Time, limit int, asOf time.Time) (Document, error) {
	return s.query(start, end, limit, asOf)
}

func (s *Store) query(start, end time.Time, limit int, asOf time.Time) (Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	reported := s.now().UTC()
	if asOf.After(reported) {
		return Document{}, ErrBarrierInFuture
	}
	doc := Document{
		SchemaVersion:   SchemaVersion,
		Start:           start.UTC(),
		End:             end.UTC(),
		Received:        s.received,
		Dropped:         s.dropped,
		Rejected:        s.RejectedSpans(),
		RejectedThrough: s.rejectedThrough(),
		CaptureStart:    s.captureStart,
		NewestStart:     s.newestStart,
		EvictedThrough:  s.evictedThrough,
		ReportedAt:      reported,
		Spans:           []Span{},
	}
	barrier := !asOf.IsZero()
	if barrier {
		doc.AsOf = asOf.UTC()
		// The horizon as of the barrier. Evicted spans count towards it
		// only when every one of them was accepted by the barrier.
		doc.NewestStart = time.Time{}
		if !s.evictedThrough.IsZero() && !s.evictedIngestThrough.After(asOf) {
			doc.NewestStart = s.evictedThrough
		}
	}
	for i, sp := range s.spans[s.head:] {
		late := barrier && s.ingested[s.head+i].After(asOf)
		if !late {
			if doc.Oldest.IsZero() || sp.Start.Before(doc.Oldest) {
				doc.Oldest = sp.Start
			}
			if barrier && sp.Start.After(doc.NewestStart) {
				doc.NewestStart = sp.Start
			}
		}
		if !start.IsZero() && sp.Start.Before(start) {
			continue
		}
		if !end.IsZero() && sp.Start.After(end) {
			continue
		}
		if late {
			doc.LateInWindow++

			continue
		}
		if limit > 0 && len(doc.Spans) >= limit {
			return Document{}, ErrWindowTooLarge
		}
		doc.Spans = append(doc.Spans, sp)
	}
	sort.SliceStable(doc.Spans, func(i, j int) bool {
		a, b := doc.Spans[i], doc.Spans[j]
		if !a.Start.Equal(b.Start) {
			return a.Start.Before(b.Start)
		}
		if a.TraceID != b.TraceID {
			return a.TraceID < b.TraceID
		}

		return a.SpanID < b.SpanID
	})

	return doc, nil
}

// Stats reports what the sink has taken in so far.
func (s *Store) Stats() (retained, received, dropped int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.spans) - s.head, s.received, s.dropped
}

// RetainedBytes reports the estimated retained-byte total the byte bound is
// enforced against.
func (s *Store) RetainedBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.bytes
}
