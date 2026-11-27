package tracesink

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"
	"unsafe"
)

// Retention is the sink's explicit, bounded retention contract (LD-001).
//
// It is a FIFO bound, not a time bound: the sink keeps the most recently
// ingested spans up to MaxSpans AND an estimated MaxBytes, whichever binds
// first, and reports exactly what it evicted (Document.EvictedThrough). How
// long a window it can hold therefore depends on the world's span rate; a
// requested window it could not hold is reported INCOMPLETE by Assess, never
// COMPLETE, so the contract is valid for any explicit window length.
//
// RequiredSpans and RequiredBytes are the trace evidence the world needs
// the sink to still hold when its longest window is read back
// (EvidenceRequirement). They are not bounds: CheckMemoryFit refuses a
// contract whose bounds are below them, so a sink that would evict
// required evidence before readback never starts (D6-TR-01).
type Retention struct {
	MaxSpans int
	MaxBytes int64

	RequiredSpans int
	RequiredBytes int64
}

// Validate refuses a contract with a missing bound.
func (r Retention) Validate() error {
	if r.MaxSpans <= 0 {
		return errors.New("tracesink: retention max spans must be > 0")
	}
	if r.MaxBytes <= 0 {
		return errors.New("tracesink: retention max bytes must be > 0")
	}

	return nil
}

// Memory model of one sink process. The retained set is bounded by
// Retention.MaxBytes (estimated conservatively, see EstimatedSpanBytes); on
// top of it the process needs one bounded readback response and its runtime.
const (
	// QueryHeadroomBytes covers one MaxQuerySpans response: the span copy,
	// the JSON encoding and its buffer growth. The readback client issues
	// queries sequentially.
	QueryHeadroomBytes = int64(MaxQuerySpans) * 3 << 10
	// RuntimeBaseBytes covers the Go runtime, gRPC and ordinary
	// long-lived process state.
	RuntimeBaseBytes = int64(48 << 20)

	// SoftLimitHeadroomBytes is deliberately outside RequiredMemoryBytes.
	// RequiredMemoryBytes models retained data, one bounded query and the
	// runtime base. The Go soft limit must additionally leave room for
	// transient OTLP decode -> flattened Span coexistence, allocator/GC
	// variance, goroutine stacks and other short-lived Go heap growth.
	//
	// The previous contract left only ~4 MiB above RequiredMemoryBytes and
	// was observed to pass CheckMemoryFit before two trace-sink processes
	// were subsequently killed by the memory cgroup.
	SoftLimitHeadroomBytes = int64(64 << 20)

	// ContainerHeadroomBytes separates the Go soft limit from the cgroup
	// hard limit. GOMEMLIMIT is a GC target, not an RSS ceiling; the process
	// must retain bounded room for runtime/non-heap memory and GC overshoot
	// before the kernel OOM boundary.
	ContainerHeadroomBytes = int64(64 << 20)
)

// In-flight ingest (D6-RC-05). The v2 model omitted it, and the deployed
// sink was OOM-killed under a span flood although CheckMemoryFit passed.
// Admission bounds concurrent decodes to MaxIngestConnections *
// MaxConcurrentStreamsPerConnection requests and concurrent conversion to
// MaxConcurrentExports (serve.go); each is charged a maximum-size request
// times its allocation expansion. The factors upper-bound the measured
// total allocation of a maximum-size arena-shaped export (4.1 MB wire,
// 22k server spans with the runtime's attributes): decode 6.06x,
// conversion 8.91x, measured with go1.22.12
// (TestD6RC05ExpansionFactorsBoundMeasuredAllocation). Total allocation
// includes short-lived garbage, so it bounds live memory from above.
const (
	DecodeExpansionFactor  = 7
	ConvertExpansionFactor = 10

	IngestHeadroomBytes = int64(MaxIngestConnections*MaxConcurrentStreamsPerConnection)*
		int64(MaxRecvMessageBytes)*DecodeExpansionFactor +
		int64(MaxConcurrentExports)*int64(MaxRecvMessageBytes)*ConvertExpansionFactor
)

// SlotCapacity is the number of preallocated span slots: MaxSpans plus a
// compaction slack of MaxSpans/8. Retention never exceeds MaxSpans; the
// slack only lets the FIFO's evicted prefix accumulate before it is
// compacted away, so compaction (a copy of every retained slot) runs once
// per slack's worth of ingested spans, not on every export once the span
// bound binds (D6-TR-01).
func (r Retention) SlotCapacity() int {
	return r.MaxSpans + max(r.MaxSpans/8, 1)
}

// SpanSlotBytes is the preallocated retained-span storage: one Span
// header and one ingest timestamp per slot (Store.reserve). It is
// allocated once at SlotCapacity, never grown by append-doubling, and
// compaction moves spans within it, so storage has no growth transient.
func (r Retention) SpanSlotBytes() int64 {
	return int64(r.SlotCapacity()) * int64(unsafe.Sizeof(Span{})+unsafe.Sizeof(time.Time{}))
}

// RequiredMemoryBytes is the heap a sink with this retention may need:
// retained span data, the preallocated span slots, one bounded readback
// response, bounded in-flight ingest and the runtime base.
func (r Retention) RequiredMemoryBytes() int64 {
	return r.MaxBytes + r.SpanSlotBytes() + QueryHeadroomBytes + IngestHeadroomBytes + RuntimeBaseBytes
}

// CheckMemoryFit fails clearly when the retention contract cannot be held
// inside the process's bounded memory model, or does not cover the trace
// evidence it declares. The bounds must cover RequiredSpans and
// RequiredBytes; the retained/query/runtime requirement must fit below
// GOMEMLIMIT with explicit soft-limit headroom, and GOMEMLIMIT must itself
// remain below the cgroup hard limit with explicit container headroom.
// GOMEMLIMIT is not treated as an RSS ceiling.
//
// A sink that cannot hold what it promises refuses to start rather than
// accepting a false-safe configuration that can be OOM-killed mid-episode,
// or one that evicts required evidence before it is read back.
func CheckMemoryFit(r Retention, containerLimitBytes, goMemLimitBytes int64) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.RequiredSpans <= 0 || r.RequiredBytes <= 0 {
		return errors.New("tracesink: retention declares no required evidence")
	}
	if r.MaxSpans < r.RequiredSpans || r.MaxBytes < r.RequiredBytes {
		return fmt.Errorf(
			"tracesink: retention of %d spans / %d bytes cannot hold the required evidence of %d spans / %d bytes",
			r.MaxSpans, r.MaxBytes, r.RequiredSpans, r.RequiredBytes,
		)
	}
	if containerLimitBytes <= 0 {
		return errors.New("tracesink: container memory limit is required")
	}
	if goMemLimitBytes <= 0 || goMemLimitBytes == math.MaxInt64 {
		return errors.New("tracesink: GOMEMLIMIT is required")
	}
	if goMemLimitBytes > containerLimitBytes {
		return fmt.Errorf(
			"tracesink: GOMEMLIMIT %d exceeds the container memory limit %d",
			goMemLimitBytes, containerLimitBytes,
		)
	}
	need := r.RequiredMemoryBytes()

	if need > goMemLimitBytes ||
		goMemLimitBytes-need < SoftLimitHeadroomBytes {
		return fmt.Errorf(
			"tracesink: retention of %d bytes needs %d bytes plus %d bytes soft-limit headroom, over GOMEMLIMIT %d",
			r.MaxBytes, need, SoftLimitHeadroomBytes, goMemLimitBytes,
		)
	}

	if containerLimitBytes-goMemLimitBytes < ContainerHeadroomBytes {
		return fmt.Errorf(
			"tracesink: GOMEMLIMIT %d leaves %d bytes below container limit %d; need at least %d bytes container headroom",
			goMemLimitBytes,
			containerLimitBytes-goMemLimitBytes,
			containerLimitBytes,
			ContainerHeadroomBytes,
		)
	}

	return nil
}

// Retention environment of the deployed sink. All five are required.
const (
	EnvMaxSpans         = "ARENA_TRACE_SINK_MAX_SPANS"
	EnvMaxBytes         = "ARENA_TRACE_SINK_MAX_BYTES"
	EnvRequiredSpans    = "ARENA_TRACE_SINK_REQUIRED_SPANS"
	EnvRequiredBytes    = "ARENA_TRACE_SINK_REQUIRED_BYTES"
	EnvMemoryLimitBytes = "ARENA_TRACE_SINK_MEMORY_LIMIT_BYTES"
)

// RetentionFromEnv reads the explicit retention contract and the container
// memory limit. A missing or non-positive value is an error: the deployed
// sink never falls back to a default bound.
func RetentionFromEnv(getenv func(string) string) (Retention, int64, error) {
	positive := func(key string) (int64, error) {
		raw := getenv(key)
		if raw == "" {
			return 0, fmt.Errorf("tracesink: %s is required", key)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("tracesink: %s must be a positive integer", key)
		}

		return n, nil
	}

	spans, err := positive(EnvMaxSpans)
	if err != nil {
		return Retention{}, 0, err
	}
	if spans > math.MaxInt32 {
		return Retention{}, 0, fmt.Errorf("tracesink: %s is out of range", EnvMaxSpans)
	}
	bytes, err := positive(EnvMaxBytes)
	if err != nil {
		return Retention{}, 0, err
	}
	requiredSpans, err := positive(EnvRequiredSpans)
	if err != nil {
		return Retention{}, 0, err
	}
	if requiredSpans > math.MaxInt32 {
		return Retention{}, 0, fmt.Errorf("tracesink: %s is out of range", EnvRequiredSpans)
	}
	requiredBytes, err := positive(EnvRequiredBytes)
	if err != nil {
		return Retention{}, 0, err
	}
	limit, err := positive(EnvMemoryLimitBytes)
	if err != nil {
		return Retention{}, 0, err
	}

	return Retention{
		MaxSpans:      int(spans),
		MaxBytes:      bytes,
		RequiredSpans: int(requiredSpans),
		RequiredBytes: requiredBytes,
	}, limit, nil
}

// EvidenceRequirement is the trace evidence a sink must still hold when a
// window is read back (D6-TR-01). Retention is FIFO over ingestion, so the
// oldest span of the longest window survives until its readback completes
// only if the sink retains everything ingested from the window's start
// until then: the window itself, the settle the reader waits out, the
// bounded horizon wait after it, and the readback. The ingest rate is a
// conservative bound (the world's predicted rate at its peak admissible
// traffic), charged with RetentionRateSafetyFactor.
type EvidenceRequirement struct {
	Window         time.Duration
	Settle         time.Duration
	HorizonWait    time.Duration
	ReadbackBudget time.Duration
	SpansPerSecond float64
}

// RetentionRateSafetyFactor is the explicit margin on the predicted span
// rate. SpanBytesBound is the per-span retained-byte charge of required
// evidence: EstimatedSpanBytes of the runtime's largest span shape is at
// most ~1.3 KiB (TestD6TRSpanBytesBoundCoversRuntimeSpanShapes) and the
// live estimated mean was 1,110 bytes (320 MiB over 302,351 retained spans,
// D6_POSTREPAIR_QUICK_VALIDATION_01 run 2).
const (
	RetentionRateSafetyFactor = 1.25
	SpanBytesBound            = int64(1536)
)

// Validate refuses a requirement that cannot describe a readback.
func (e EvidenceRequirement) Validate() error {
	if e.Window <= 0 {
		return errors.New("tracesink: evidence window must be > 0")
	}
	if e.Settle < 0 || e.HorizonWait < 0 || e.ReadbackBudget < 0 {
		return errors.New("tracesink: evidence settle, horizon wait and readback budget must be >= 0")
	}
	if !(e.SpansPerSecond > 0) || math.IsInf(e.SpansPerSecond, 0) {
		return errors.New("tracesink: evidence span rate must be finite and > 0")
	}

	return nil
}

// Horizon is how long the oldest required span must survive after it was
// ingested: window + settle + horizon wait + readback.
func (e EvidenceRequirement) Horizon() time.Duration {
	return e.Window + e.Settle + e.HorizonWait + e.ReadbackBudget
}

// RequiredSpans is every span ingested over Horizon at the margined rate.
func (e EvidenceRequirement) RequiredSpans() int {
	return int(math.Ceil(e.SpansPerSecond * RetentionRateSafetyFactor * e.Horizon().Seconds()))
}

// RequiredBytes charges each required span SpanBytesBound.
func (e EvidenceRequirement) RequiredBytes() int64 {
	return int64(e.RequiredSpans()) * SpanBytesBound
}

// Per-span retained-heap estimate. It deliberately over-counts: the resource
// map is shared by every span of one OTLP ResourceSpans but is charged to
// each, and map overheads are taken at their worst case. A typical arena
// span (4 attributes, 3 resource attributes) is estimated at ~1.2 KiB
// against ~0.85 KiB measured, so the byte bound is never exceeded in
// reality because the estimate was optimistic.
const (
	spanBaseBytes      = 320
	attributeBytes     = 96
	resourceEntryBytes = 64
	eventBytes         = 16
)

// EstimatedSpanBytes is the retained-heap charge of one span.
func EstimatedSpanBytes(s Span) int64 {
	n := int64(spanBaseBytes) +
		int64(len(s.TraceID)+len(s.SpanID)+len(s.ParentSpanID)) +
		int64(len(s.Name)+len(s.Kind)+len(s.StatusCode)+len(s.StatusMessage))
	for _, e := range s.Events {
		n += eventBytes + int64(len(e))
	}
	for k, v := range s.Resource {
		n += resourceEntryBytes + int64(len(k)+len(v))
	}
	for k, v := range s.Attributes {
		n += attributeBytes + int64(len(k))
		if v.Str != nil {
			n += int64(len(*v.Str))
		}
	}

	return n
}
