package worldgen

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/traffic"
)

// V2 experiment-contract world overrides (WP1, prospective; default off).
//
// A V2 experiment contract may set three world-side inputs that a V1 world
// never carries:
//
//   - Replicas: a replica count above one, within MaxReplicaOverride, for
//     named non-front-door, non-queue-consumer services;
//   - LockTimeouts: the F04 world-side bound datastores[*].lock_timeout_ms
//     (config.DatastoreConfig.LockTimeoutMs) for a named PostgreSQL datastore,
//     strictly inside (MinLockTimeoutMs, MaxLockTimeoutMs);
//   - TargetedLoad: at most MaxTargetedStreams bounded constant-rate request
//     streams sent by the world's own arena-traffic generator directly to a
//     named service, in addition to the front door (traffic.json
//     targeted_streams).
//
// Every override is a sealed world input: it is recorded in the WorldSpec
// (world.json / world_truth.json) and realized in the rendered bundle files
// (Deployment replicas, the service configs, traffic.json), so it is part of
// WorldBundleSHA256. It never perturbs the generated topology or provider
// realization (selectionIdentity excludes it, and it is applied after the
// world is assembled and its load profile derived). Absent (nil), Generate
// is byte-for-byte unchanged.

// WorldOverridesSchema versions the override contract.
const WorldOverridesSchema = "arena.worldgen.world-overrides.v1"

const (
	// MaxReplicaOverride caps a replica override.
	MaxReplicaOverride = 3
	// MinLockTimeoutMs / MaxLockTimeoutMs bound lock_timeout_ms exclusively:
	// above intervention.LockWaitThreshold (250 ms), so a wait is observable,
	// and below the world's 1000 ms edge timeout, so callers receive the
	// counted failure rather than timing out first (F04-V2 C-2).
	MinLockTimeoutMs = 250
	MaxLockTimeoutMs = 1000
	// MaxTargetedStreams bounds the targeted streams (one per compound
	// member).
	MaxTargetedStreams = 2
	// MaxTargetedStreamMilliRPS bounds one stream and the streams' sum (the
	// guard v4 ingress ceiling, 3.0 rps, applied to the targeted load too,
	// although the guard's ingress query does not count it: see
	// TargetedStream).
	MaxTargetedStreamMilliRPS = 3000
)

// IngressCeilingMilliRPS is the adopted class-S ingress ceiling (guard v4
// ingress_rps_max = 3.0 rps, pinned by an episodeharness test). It bounds ALL
// external load: until the guard itself counts targeted streams, every
// targeted load is admitted only when the front door's planned peak plus
// the streams stays at or below it (CheckExternalLoad). Tighten-only.
const IngressCeilingMilliRPS = 3000

// ErrExternalLoad reports targeted load that, with the front door, exceeds
// the ingress ceiling. It is refused, never clamped.
var ErrExternalLoad = errors.New("worldgen: front door + targeted load exceeds the ingress ceiling")

// CheckExternalLoad is the one external-load rule: with any targeted
// stream, front-door planned peak + sum(streams) <= IngressCeilingMilliRPS.
// No stream: nothing to check (the front door alone stays the guard's).
func CheckExternalLoad(frontDoorPeakMilliRPS int64, streams []TargetedStream) error {
	if len(streams) == 0 {
		return nil
	}
	total := frontDoorPeakMilliRPS
	for _, s := range streams {
		total += s.MilliRPS
	}
	if frontDoorPeakMilliRPS < 0 || total > IngressCeilingMilliRPS {
		return fmt.Errorf("%w: %d (front door) + targeted = %d milli-rps > %d", ErrExternalLoad, frontDoorPeakMilliRPS, total, IngressCeilingMilliRPS)
	}

	return nil
}

// ErrInvalidOverrides reports an override outside its bounds or naming
// something the world does not have.
var ErrInvalidOverrides = errors.New("worldgen: invalid world overrides")

// WorldOverrides are a V2 experiment contract's sealed world inputs.
type WorldOverrides struct {
	Schema       string                `json:"schema"`
	Replicas     []ReplicaOverride     `json:"replicas,omitempty"`
	LockTimeouts []LockTimeoutOverride `json:"lock_timeouts,omitempty"`
	TargetedLoad []TargetedStream      `json:"targeted_load,omitempty"`
	// LatencyBuckets refines the latency histograms (latency_buckets.go); absent: DefBuckets, unchanged bytes.
	LatencyBuckets *LatencyBuckets `json:"latency_buckets,omitempty"`
	EdgePolicies   *EdgePolicies   `json:"edge_policies,omitempty"` // F04 bounded-lock lane only (EdgePolicyRule, below)
}

// ReplicaOverride sets one service Deployment's replica count.
type ReplicaOverride struct {
	Service  string `json:"service"`
	Replicas int    `json:"replicas"`
}

// LockTimeoutOverride sets one PostgreSQL datastore's lock_timeout_ms in
// every service config that uses it.
type LockTimeoutOverride struct {
	Datastore     string `json:"datastore"`
	LockTimeoutMs int    `json:"lock_timeout_ms"`
}

// TargetedStream is one constant-rate request stream the world's own
// arena-traffic generator sends to http://<service>:8080/work, in exact
// thousandths of a request per second (traffic.Config targeted_streams).
//
// Guard accounting (guard v4, day8eng/c4-commander/guard_v4_def010.py): its
// ingress_rps query is http_requests_total{service=<front_door_service>}
// only, so a targeted stream is NOT counted by the ingress ceiling. It IS
// counted by internal_http_rps, cumulative_http_requests (every
// http_requests_total of the namespace, server-side at the target and its
// downstream), attempt_rps and retry_rps (downstream_attempts_total of the
// target's own calls). The guard is unchanged; the bound above is the
// world-side substitute for the uncovered ingress ceiling.
type TargetedStream = traffic.TargetedStream

// IsZero reports whether o carries no override at all.
func (o *WorldOverrides) IsZero() bool {
	return o == nil || (len(o.Replicas) == 0 && len(o.LockTimeouts) == 0 && len(o.TargetedLoad) == 0 && o.LatencyBuckets == nil && o.EdgePolicies == nil)
}

// ReplicasFor is the overridden replica count of a service (1 when none).
func (o *WorldOverrides) ReplicasFor(service string) int {
	if o != nil {
		for _, r := range o.Replicas {
			if r.Service == service {
				return r.Replicas
			}
		}
	}

	return 1
}

// CheckFaultTargets refuses an override that scales a fault target: the
// live provider seam binds every pod-scoped fault to the sole Ready pod of
// a single-replica Deployment (fault/live soleReadyPod), and F06 needs
// exactly one target pod. A replica override is therefore for non-target
// workloads only.
func (o *WorldOverrides) CheckFaultTargets(services ...string) error {
	for _, s := range services {
		if n := o.ReplicasFor(s); n != 1 {
			return fmt.Errorf("%w: fault target %s has %d replicas; a fault target keeps exactly one", ErrInvalidOverrides, s, n)
		}
	}

	return nil
}

func bad(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOverrides, fmt.Sprintf(format, args...))
}

// Validate checks the overrides against the assembled world.
func (o *WorldOverrides) Validate(world WorldSpec) error {
	if o == nil {
		return nil
	}
	if o.Schema != WorldOverridesSchema {
		return bad("schema %q, want %q", o.Schema, WorldOverridesSchema)
	}
	if o.IsZero() {
		return bad("an overrides block carries at least one override (omit it otherwise)")
	}
	services := map[string]bool{}
	for _, s := range world.Services {
		services[s.Name] = true
	}
	consumers := map[string]bool{}
	for _, q := range world.Queues {
		consumers[q.Consumer] = true
	}
	sortedUnique := func(what string, keys []string) error {
		if !sort.StringsAreSorted(keys) {
			return bad("%s must be in name order", what)
		}
		for i := 1; i < len(keys); i++ {
			if keys[i] == keys[i-1] {
				return bad("%s %s named twice", what, keys[i])
			}
		}

		return nil
	}
	var keys []string
	for _, r := range o.Replicas {
		switch {
		case !services[r.Service]:
			return bad("replicas: service %q is not in the world", r.Service)
		case r.Service == frontDoorName:
			return bad("replicas: the front door %s keeps one replica", frontDoorName)
		case consumers[r.Service]:
			return bad("replicas: %s consumes a queue; the async capacity model is one consumer", r.Service)
		case r.Replicas < 2 || r.Replicas > MaxReplicaOverride:
			return bad("replicas: %s replicas %d outside [2,%d]", r.Service, r.Replicas, MaxReplicaOverride)
		}
		keys = append(keys, r.Service)
	}
	if err := sortedUnique("replicas: service", keys); err != nil {
		return err
	}
	keys = nil
	kinds := map[string]string{}
	for _, d := range world.Datastores {
		kinds[d.Name] = d.Kind
	}
	for _, l := range o.LockTimeouts {
		switch {
		case kinds[l.Datastore] != "postgres":
			return bad("lock_timeouts: %q is not a PostgreSQL datastore of the world", l.Datastore)
		case l.LockTimeoutMs <= MinLockTimeoutMs || l.LockTimeoutMs >= MaxLockTimeoutMs:
			return bad("lock_timeouts: %s lock_timeout_ms %d outside (%d,%d)", l.Datastore, l.LockTimeoutMs, MinLockTimeoutMs, MaxLockTimeoutMs)
		case l.LockTimeoutMs > config.MaxDatastoreLockTimeoutMs:
			return bad("lock_timeouts: %s above the config bound", l.Datastore)
		}
		keys = append(keys, l.Datastore)
	}
	if err := sortedUnique("lock_timeouts: datastore", keys); err != nil {
		return err
	}
	keys = nil
	if len(o.TargetedLoad) > MaxTargetedStreams {
		return bad("targeted_load: %d streams, at most %d", len(o.TargetedLoad), MaxTargetedStreams)
	}
	var sum int64
	for _, t := range o.TargetedLoad {
		switch {
		case !services[t.Service]:
			return bad("targeted_load: service %q is not in the world", t.Service)
		case t.Service == frontDoorName:
			return bad("targeted_load: the front door is already the world's traffic entry")
		case t.MilliRPS < 1 || t.MilliRPS > MaxTargetedStreamMilliRPS:
			return bad("targeted_load: %s milli_rps %d outside [1,%d]", t.Service, t.MilliRPS, MaxTargetedStreamMilliRPS)
		}
		sum += t.MilliRPS
		keys = append(keys, t.Service)
	}
	if sum > MaxTargetedStreamMilliRPS {
		return bad("targeted_load: %d milli-rps in all, at most %d", sum, MaxTargetedStreamMilliRPS)
	}
	if err := CheckExternalLoad(world.Traffic.PeakMilliRPS(), o.TargetedLoad); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidOverrides, err)
	}
	if err := o.LatencyBuckets.validate(world); err != nil {
		return err
	}
	if err := o.EdgePolicies.validate(world, o.LockTimeouts); err != nil {
		return err
	}

	return sortedUnique("targeted_load: service", keys)
}

// clone returns a deep copy (nil for nil).
func (o *WorldOverrides) clone() *WorldOverrides {
	if o == nil {
		return nil
	}

	return &WorldOverrides{
		Schema:         o.Schema,
		Replicas:       append([]ReplicaOverride(nil), o.Replicas...),
		LockTimeouts:   append([]LockTimeoutOverride(nil), o.LockTimeouts...),
		TargetedLoad:   append([]TargetedStream(nil), o.TargetedLoad...),
		LatencyBuckets: o.LatencyBuckets.clone(),
		EdgePolicies:   o.EdgePolicies.clone(),
	}
}

// applyServiceConfigOverrides sets the overridden lock_timeout_ms on every
// PostgreSQL datastore the config uses.
func applyServiceConfigOverrides(cfg *config.Config, o *WorldOverrides) {
	if o == nil {
		return
	}
	if o.LatencyBuckets != nil {
		cfg.Telemetry.HistogramBucketsS = append([]float64(nil), o.LatencyBuckets.BoundsS...)
	}
	for _, l := range o.LockTimeouts {
		if ds, ok := cfg.Datastores[l.Datastore]; ok && ds.Kind == "postgres" {
			ds.LockTimeoutMs = l.LockTimeoutMs
			cfg.Datastores[l.Datastore] = ds
		}
	}
}

// Latency histogram refinement (Factory V2 gen-b; default off).
//
// The runtime's latency histograms (http_request_duration_seconds,
// downstream_duration_seconds, datastore_duration_seconds,
// queue_consume_duration_seconds) use prometheus.DefBuckets: 11 bounds from
// 5 ms to 10 s, a ratio of 2-2.5 between neighbours, so a p95 is resolved
// only to 51-146 % of its own value and every derived p95 check is refused
// for resolution. A sealed latency_buckets override replaces them, for all
// four, with log-spaced bounds of a declared relative width over the
// world's expected latency range:
//
//	bounds_s[0]   = round6(min_s)
//	bounds_s[i+1] = round6(bounds_s[i] * (1 + relative_width)), up to and
//	                including the first bound >= max_s
//
// (round6: six significant digits; = iface I5 executor.log_buckets, and
// the same property check: min_s, max_s, relative_width and every bound
// rounded to 6 digits, bounds_s[0] == min_s, every consecutive ratio within
// 1e-5 of 1 + relative_width, the last bound the first >= max_s). The range is chosen from a measured
// or estimated latency range (ops/factory/v2/executor_config.py
// latency_range_from_histogram) and the width from the resolution the
// derived checks need. The override is a world input like the others:
// recorded in world.json (overrides + latency_resolution, so the bundle
// digest names it and the compiler can read the achieved bucket width),
// rendered into every service config (telemetry.histogram_buckets_s) and
// used by arena-node. Absent: DefBuckets and byte-identical bundles.
//
// Cost: histograms only change the number of exported series and samples,
// never a request, retry, downstream call or span, so the guard's request
// ceilings (ingress, internal, retry, cumulative requests) and the trace
// ceiling are unaffected. The Prometheus cost is bounded here: the world's
// latency-histogram series (label sets x (finite bounds + 3)) must stay at
// or below MaxLatencyHistogramSeries.

// LatencyBucketsRule is the one bucket rule.
const LatencyBucketsRule = "arena.telemetry.latency-buckets.log.v1"

// Latency bucket bounds (refused outside, never clamped).
const (
	MinLatencyBucketS          = config.MinHistogramBoundS
	MaxLatencyBucketS          = config.MaxHistogramBoundS
	MinLatencyRelativeWidth    = 0.02
	MaxLatencyRelativeWidth    = 1.0
	MinLatencyBuckets          = config.MinHistogramBuckets
	MaxLatencyBuckets          = config.MaxHistogramBuckets
	MaxLatencyHistogramSeries  = 20000
	latencyBoundTolerance      = 1e-5
	defaultLatencyFiniteBounds = 11 // len(prometheus.DefBuckets)
	// latencyOpsPerDatastoreUse bounds the op label values of one
	// service's use of one datastore (query/insert/update, get/set).
	latencyOpsPerDatastoreUse = 3
)

// LatencyHistograms are the histograms the bounds apply to.
var LatencyHistograms = []string{"datastore_duration_seconds", "downstream_duration_seconds", "http_request_duration_seconds", "queue_consume_duration_seconds"}

// LatencyBuckets is the sealed latency-bucket override.
type LatencyBuckets struct {
	Rule          string    `json:"rule"`
	MinS          float64   `json:"min_s"`
	MaxS          float64   `json:"max_s"`
	RelativeWidth float64   `json:"relative_width"`
	BoundsS       []float64 `json:"bounds_s"`
}

// LatencyResolution is the resolution a world's latency histograms achieve
// (world.json latency_resolution): every series of every LatencyHistograms
// histogram has exactly BoundsS.
type LatencyResolution struct {
	Rule       string    `json:"rule"`
	Histograms []string  `json:"histograms"`
	BoundsS    []float64 `json:"bounds_s"`
	// MaxRelativeWidth is the largest b[i+1]/b[i] - 1 the rounded bounds
	// achieve; below FirstBoundS everything is one bucket, above
	// LastBoundS only +Inf.
	MaxRelativeWidth float64 `json:"max_relative_width"`
	FirstBoundS      float64 `json:"first_bound_s"`
	LastBoundS       float64 `json:"last_bound_s"`
	// LabelSets / Series / DefaultSeries are the latency-histogram
	// cardinality upper bound under these bounds and under DefBuckets.
	LabelSets     int `json:"label_sets"`
	Series        int `json:"series"`
	DefaultSeries int `json:"default_series"`
}

func round6(x float64) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'g', 6, 64), 64)

	return v
}

// LatencyBucketBounds is the rule's bounds for [minS, maxS] at relativeWidth.
func LatencyBucketBounds(minS, maxS, relativeWidth float64) ([]float64, error) {
	switch {
	case math.IsNaN(minS) || math.IsNaN(maxS) || math.IsNaN(relativeWidth):
		return nil, bad("latency_buckets: not a number")
	case minS < MinLatencyBucketS || maxS <= minS || maxS > MaxLatencyBucketS:
		return nil, bad("latency_buckets: need %g <= min_s < max_s <= %g", MinLatencyBucketS, MaxLatencyBucketS)
	case relativeWidth < MinLatencyRelativeWidth || relativeWidth > MaxLatencyRelativeWidth:
		return nil, bad("latency_buckets: relative_width %g outside [%g, %g]", relativeWidth, MinLatencyRelativeWidth, MaxLatencyRelativeWidth)
	}
	out := []float64{round6(minS)}
	for out[len(out)-1] < maxS {
		out = append(out, round6(out[len(out)-1]*(1+relativeWidth)))
		if len(out) > MaxLatencyBuckets {
			return nil, bad("latency_buckets: more than %d bounds", MaxLatencyBuckets)
		}
	}
	if len(out) < MinLatencyBuckets {
		return nil, bad("latency_buckets: %d bounds, at least %d", len(out), MinLatencyBuckets)
	}

	return out, nil
}

func (l *LatencyBuckets) clone() *LatencyBuckets {
	if l == nil {
		return nil
	}
	c := *l
	c.BoundsS = append([]float64(nil), l.BoundsS...)

	return &c
}

// latencyLabelSets is an upper bound of the world's latency-histogram label
// sets: one http endpoint per service, one call slot per edge, op values
// per datastore use, one consumer per queue.
func latencyLabelSets(world WorldSpec) int {
	n := len(world.Services) + len(world.Edges) + len(world.Queues)
	for _, d := range world.Datastores {
		n += latencyOpsPerDatastoreUse * len(d.Services)
	}

	return n
}

// validate re-checks the rule (each bound within the rounding tolerance of
// the rule's own, the same count, strictly ascending) and the cardinality.
func (l *LatencyBuckets) validate(world WorldSpec) error {
	if l == nil {
		return nil
	}
	if l.Rule != LatencyBucketsRule {
		return bad("latency_buckets: rule %q, want %q", l.Rule, LatencyBucketsRule)
	}
	// The rule's own bounds exist (the parameters are in range), and the
	// given bounds have the rule's property.
	if _, err := LatencyBucketBounds(l.MinS, l.MaxS, l.RelativeWidth); err != nil {
		return err
	}
	b := l.BoundsS
	for _, v := range []float64{l.MinS, l.MaxS, l.RelativeWidth} {
		if round6(v) != v {
			return bad("latency_buckets: min_s / max_s / relative_width must be rounded to 6 significant digits")
		}
	}
	if len(b) < MinLatencyBuckets || len(b) > MaxLatencyBuckets || b[0] != l.MinS {
		return bad("latency_buckets: %d bounds from %v, want %d..%d from min_s %g", len(b), b, MinLatencyBuckets, MaxLatencyBuckets, l.MinS)
	}
	for i, v := range b {
		if math.IsNaN(v) || round6(v) != v {
			return bad("latency_buckets: bounds_s[%d] %g is not rounded to 6 significant digits", i, v)
		}
		if i > 0 && math.Abs(v/b[i-1]-(1+l.RelativeWidth)) > latencyBoundTolerance {
			return bad("latency_buckets: bounds_s[%d]/bounds_s[%d] is not 1 + relative_width within %g", i, i-1, latencyBoundTolerance)
		}
		if i < len(b)-1 && v >= l.MaxS {
			return bad("latency_buckets: bounds_s[%d] %g reaches max_s before the last bound", i, v)
		}
	}
	if b[len(b)-1] < l.MaxS {
		return bad("latency_buckets: the last bound %g is below max_s %g", b[len(b)-1], l.MaxS)
	}
	if s := latencyLabelSets(world) * (len(l.BoundsS) + 3); s > MaxLatencyHistogramSeries {
		return bad("latency_buckets: %d latency-histogram series, at most %d", s, MaxLatencyHistogramSeries)
	}

	return nil
}

// resolution is the world's achieved latency resolution (nil without an
// override).
func (l *LatencyBuckets) resolution(world WorldSpec) *LatencyResolution {
	if l == nil {
		return nil
	}
	b := l.BoundsS
	r := &LatencyResolution{Rule: l.Rule, Histograms: append([]string(nil), LatencyHistograms...), BoundsS: append([]float64(nil), b...),
		FirstBoundS: b[0], LastBoundS: b[len(b)-1], LabelSets: latencyLabelSets(world)}
	for i := 1; i < len(b); i++ {
		r.MaxRelativeWidth = math.Max(r.MaxRelativeWidth, b[i]/b[i-1]-1)
	}
	r.Series = r.LabelSets * (len(b) + 3)
	r.DefaultSeries = r.LabelSets * (defaultLatencyFiniteBounds + 3)

	return r
}

// pyFloat marshals a float64 exactly as Python's json.dumps does for the
// values world overrides carry (repr: an integral value keeps ".0"; fixed
// notation in [1e-4, 1e16)). Outside that range it refuses.
type pyFloat float64

func (f pyFloat) MarshalJSON() ([]byte, error) {
	x := float64(f)
	switch {
	case math.IsNaN(x) || math.IsInf(x, 0) || (x != 0 && (math.Abs(x) < 1e-4 || math.Abs(x) >= 1e16)):
		return nil, fmt.Errorf("worldgen: %v has no canonical (Python repr) fixed form", x)
	case x == math.Trunc(x):
		return []byte(strconv.FormatFloat(x, 'f', 1, 64)), nil
	}

	return []byte(strconv.FormatFloat(x, 'f', -1, 64)), nil
}

// CanonicalJSON is the overrides' canonical form: byte-identical to the
// producer's common.canonical (sorted keys, compact separators, ASCII,
// Python float repr), so its sha256 is the I5 world_overrides_sha256.
func (o *WorldOverrides) CanonicalJSON() ([]byte, error) {
	if o == nil {
		return nil, errors.New("worldgen: no overrides")
	}
	m := map[string]any{"schema": o.Schema}
	if len(o.Replicas) > 0 {
		rs := []map[string]any{}
		for _, r := range o.Replicas {
			rs = append(rs, map[string]any{"service": r.Service, "replicas": r.Replicas})
		}
		m["replicas"] = rs
	}
	if len(o.LockTimeouts) > 0 {
		ls := []map[string]any{}
		for _, l := range o.LockTimeouts {
			ls = append(ls, map[string]any{"datastore": l.Datastore, "lock_timeout_ms": l.LockTimeoutMs})
		}
		m["lock_timeouts"] = ls
	}
	if len(o.TargetedLoad) > 0 {
		ts := []map[string]any{}
		for _, t := range o.TargetedLoad {
			ts = append(ts, map[string]any{"service": t.Service, "milli_rps": t.MilliRPS})
		}
		m["targeted_load"] = ts
	}
	if l := o.LatencyBuckets; l != nil {
		b := make([]pyFloat, len(l.BoundsS))
		for i, v := range l.BoundsS {
			b[i] = pyFloat(v)
		}
		m["latency_buckets"] = map[string]any{"rule": l.Rule, "min_s": pyFloat(l.MinS), "max_s": pyFloat(l.MaxS),
			"relative_width": pyFloat(l.RelativeWidth), "bounds_s": b}
	}
	if p := o.EdgePolicies; p != nil {
		es := []map[string]any{}
		for _, e := range p.Edges {
			es = append(es, map[string]any{"from": e.From, "to": e.To, "retry_count": e.RetryCount, "timeout_ms": e.TimeoutMs})
		}
		m["edge_policies"] = map[string]any{"rule": p.Rule, "edges": es}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	for _, c := range out {
		if c > 0x7e {
			return nil, errors.New("worldgen: overrides carry non-ASCII text")
		}
	}

	return out, nil
}

// CanonicalSHA256 is the sha256 of CanonicalJSON.
func (o *WorldOverrides) CanonicalSHA256() (string, error) {
	raw, err := o.CanonicalJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)

	return hex.EncodeToString(sum[:]), nil
}

// MaxInflight is the world's maximum in-flight duration of one call that
// touches a fault target, from the generated world (delta-2 review R-2 /
// bound soundness): the per-node handler bound
//
//	H(n) = own work + sum over n's sequential sync edges of cap(e)
//	       + max over its parallel sync edges of cap(e)
//	       + 2 x the lock_timeout_ms of every PostgreSQL datastore n uses,
//	cap(e) = timeout_ms x (retries + 1) + backoff_ms x retries
//
// (the caller's per-attempt client timeout caps each call, so nested
// timeouts never add; an async publish does not wait on its consumer, so
// async edges add nothing to the producer), maximised over the targets and
// every service that transitively calls one. A sync edge without a timeout
// is unbounded and refused.
//
// A lock wait counts twice: PostgreSQL bounds each lock wait, not the
// statement, and a waiter queued behind another first waits for the row's
// tuple lock and then for the holder's transaction (measured on real
// PostgreSQL: worst 2 x lock_timeout + 3..7 ms, F04-BOUNDED-LOCK-LIFT-PACKAGE
// section 1). Edge policies (EdgePolicies) are already applied to
// world.Edges and never raise cap(e).
func MaxInflight(world WorldSpec, targets []string) (time.Duration, error) {
	lock := map[string]time.Duration{}
	if world.Overrides != nil {
		for _, l := range world.Overrides.LockTimeouts {
			lock[l.Datastore] = time.Duration(l.LockTimeoutMs) * time.Millisecond
		}
	}
	svc := map[string]ServiceSpec{}
	for _, s := range world.Services {
		svc[s.Name] = s
	}
	callers := map[string][]string{}
	out := map[string][]EdgeSpec{}
	for _, e := range world.Edges {
		if e.Kind != "sync" {
			continue
		}
		if e.TimeoutMs <= 0 {
			return 0, fmt.Errorf("worldgen: sync edge %s -> %s has no timeout: the in-flight bound is unbounded", e.From, e.To)
		}
		out[e.From] = append(out[e.From], e)
		callers[e.To] = append(callers[e.To], e.From)
	}
	h := func(n string) time.Duration {
		s := svc[n]
		d := time.Duration(s.Work.CPUMilliseconds) * time.Millisecond
		var par time.Duration
		for _, e := range out[n] {
			c := time.Duration(e.TimeoutMs*(e.RetryCount+1)+e.BackoffMs*e.RetryCount) * time.Millisecond
			if e.Parallel {
				par = max(par, c)
			} else {
				d += c
			}
		}
		d += par
		for _, ds := range s.Datastores {
			d += 2 * lock[ds]
		}

		return d
	}
	seen := map[string]bool{}
	queue := append([]string(nil), targets...)
	var best time.Duration
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if seen[n] {
			continue
		}
		seen[n] = true
		if _, ok := svc[n]; !ok {
			return 0, fmt.Errorf("worldgen: in-flight bound target %q is not in the world", n)
		}
		best = max(best, h(n))
		queue = append(queue, callers[n]...)
	}

	return best, nil
}

// F04 bounded-lock edge policies (PROPOSED release candidate; default off).
//
// Why: a request contending a held contention row waits up to
// 2 x lock_timeout (real PostgreSQL, F04-BOUNDED-LOCK-LIFT-PACKAGE section 1)
// and then fails. The generated sync edge (TimeoutMs 1000, RetryCount 1,
// BackoffMs 10) retries that failure, so a caller of a datastore user sees up
// to two waits and every service upstream of it can time out first: the
// lane's caller-visible-failure guarantee then holds in no generated world.
// An edge policy lets the lane set, for the edges on the paths to the users
// of a lock-bounded datastore, retry_count 0 (the failure is not re-entered)
// and a longer single-attempt timeout_ms.
//
// Bounds (refused outside, never clamped), so a policy can only remove load
// and never lengthen any bound the release already relies on:
//   - only together with lock_timeouts (the bounded-lock lane), and only for
//     a sync world edge whose callee is a user of a lock_timeouts datastore
//     or transitively calls one (no other edge of the world can be named);
//   - 0 <= retry_count <= the generated retry count (retries never added);
//   - generated timeout_ms <= timeout_ms <= MaxEdgePolicyTimeoutMs, and the
//     edge's in-flight cap timeout_ms x (retries + 1) + backoff_ms x retries
//     (MaxInflight cap(e)) never exceeds the generated edge's cap: the time
//     a caller can spend on the edge is never longer than today, only one
//     longer attempt instead of two;
//   - the backoff is unchanged; every entry changes something; name order.
//
// The policy is a world input like the others: Generate applies it to
// WorldSpec.Edges (so world.json, every rendered service config, the
// request-amplification model and MaxInflight all see the same values) and
// records it in WorldSpec.Overrides, so it is part of WorldBundleSHA256.
// Front-door routes are not edges: the runtime routes with a fixed 1000 ms
// timeout and no retry (server.executeRouting), which a policy cannot change.

// EdgePolicyRule versions the edge-policy contract.
const EdgePolicyRule = "arena.worldgen.edge-policy.bounded-lock.v1"

// MaxEdgePolicyTimeoutMs is the absolute timeout_ms ceiling: the generated
// edge's in-flight cap, 1000 ms x (1 retry + 1) + 10 ms x 1 retry
// (generator.go / layered_dag.go). The per-edge cap check is the binding one.
const MaxEdgePolicyTimeoutMs = 2010

// EdgePolicies is the sealed edge-policy override.
type EdgePolicies struct {
	Rule  string       `json:"rule"`
	Edges []EdgePolicy `json:"edges"`
}

// EdgePolicy sets one sync world edge's retry count and per-attempt timeout.
type EdgePolicy struct {
	From       string `json:"from"`
	To         string `json:"to"`
	RetryCount int    `json:"retry_count"`
	TimeoutMs  int    `json:"timeout_ms"`
}

// edgeCapMs is MaxInflight's cap(e) in milliseconds.
func edgeCapMs(timeoutMs, retries, backoffMs int) int {
	return timeoutMs*(retries+1) + backoffMs*retries
}

// LockLaneServices is every service that uses a datastore named by
// lock_timeouts or transitively calls one through sync world edges (nil
// without lock_timeouts): the only callees an edge policy may name.
func LockLaneServices(world WorldSpec, locks []LockTimeoutOverride) map[string]bool {
	if len(locks) == 0 {
		return nil
	}
	locked := map[string]bool{}
	for _, l := range locks {
		locked[l.Datastore] = true
	}
	out := map[string]bool{}
	var todo []string
	for _, d := range world.Datastores {
		if locked[d.Name] {
			for _, s := range d.Services {
				if !out[s] {
					out[s] = true
					todo = append(todo, s)
				}
			}
		}
	}
	callers := map[string][]string{}
	for _, e := range world.Edges {
		if e.Kind == "sync" {
			callers[e.To] = append(callers[e.To], e.From)
		}
	}
	for len(todo) > 0 {
		n := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, c := range callers[n] {
			if !out[c] {
				out[c] = true
				todo = append(todo, c)
			}
		}
	}

	return out
}

// validate checks the policy against the generated (not yet overridden)
// world edges.
func (p *EdgePolicies) validate(world WorldSpec, locks []LockTimeoutOverride) error {
	if p == nil {
		return nil
	}
	switch {
	case p.Rule != EdgePolicyRule:
		return bad("edge_policies: rule %q, want %q", p.Rule, EdgePolicyRule)
	case len(locks) == 0:
		return bad("edge_policies: only on the bounded-lock lane, together with lock_timeouts")
	case len(p.Edges) == 0:
		return bad("edge_policies: at least one edge (omit edge_policies otherwise)")
	}
	lane := LockLaneServices(world, locks)
	gen := map[[2]string]EdgeSpec{}
	for _, e := range world.Edges {
		if e.Kind == "sync" {
			gen[[2]string{e.From, e.To}] = e
		}
	}
	for i, x := range p.Edges {
		if i > 0 {
			prev := p.Edges[i-1]
			if prev.From > x.From || (prev.From == x.From && prev.To >= x.To) {
				return bad("edge_policies: edges must be in (from, to) order, each edge once")
			}
		}
		g, ok := gen[[2]string{x.From, x.To}]
		switch {
		case !ok:
			return bad("edge_policies: %s -> %s is not a sync edge of the world", x.From, x.To)
		case !lane[x.To]:
			return bad("edge_policies: %s -> %s does not lead to a user of a lock_timeouts datastore", x.From, x.To)
		case x.RetryCount < 0 || x.RetryCount > g.RetryCount:
			return bad("edge_policies: %s -> %s retry_count %d outside [0,%d] (the generated retries)", x.From, x.To, x.RetryCount, g.RetryCount)
		case x.TimeoutMs < g.TimeoutMs || x.TimeoutMs > MaxEdgePolicyTimeoutMs:
			return bad("edge_policies: %s -> %s timeout_ms %d outside [%d,%d]", x.From, x.To, x.TimeoutMs, g.TimeoutMs, MaxEdgePolicyTimeoutMs)
		case edgeCapMs(x.TimeoutMs, x.RetryCount, g.BackoffMs) > edgeCapMs(g.TimeoutMs, g.RetryCount, g.BackoffMs):
			return bad("edge_policies: %s -> %s in-flight cap %d ms above the generated %d ms", x.From, x.To,
				edgeCapMs(x.TimeoutMs, x.RetryCount, g.BackoffMs), edgeCapMs(g.TimeoutMs, g.RetryCount, g.BackoffMs))
		case x.RetryCount == g.RetryCount && x.TimeoutMs == g.TimeoutMs:
			return bad("edge_policies: %s -> %s changes nothing (omit it)", x.From, x.To)
		}
	}

	return nil
}

// apply returns a copy of edges with the policy applied (edges itself for
// nil).
func (p *EdgePolicies) apply(edges []EdgeSpec) []EdgeSpec {
	if p == nil {
		return edges
	}
	set := map[[2]string]EdgePolicy{}
	for _, x := range p.Edges {
		set[[2]string{x.From, x.To}] = x
	}
	out := append([]EdgeSpec(nil), edges...)
	for i, e := range out {
		if x, ok := set[[2]string{e.From, e.To}]; ok && e.Kind == "sync" {
			out[i].RetryCount, out[i].TimeoutMs = x.RetryCount, x.TimeoutMs
		}
	}

	return out
}

func (p *EdgePolicies) clone() *EdgePolicies {
	if p == nil {
		return nil
	}

	return &EdgePolicies{Rule: p.Rule, Edges: append([]EdgePolicy(nil), p.Edges...)}
}
