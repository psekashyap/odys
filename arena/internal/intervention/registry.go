// Package intervention is the arena-node runtime intervention surface: one
// small in-process registry plus a loopback-only control listener and client.
//
// It exists so experiment tooling can apply a bounded, self-expiring
// intervention to a running arena-node without a new control plane: exactly
// four allowlisted operations, strict bounded parameters, an idempotency key
// and an absolute deadline. There is no generic command execution.
//
// Nothing in this package writes logs, metrics or trace attributes. The
// registry is private state: its responses go only to the control client.
package intervention

import (
	"errors"
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Operation is one allowlisted intervention.
type Operation string

const (
	ServiceLatency   Operation = "SERVICE_LATENCY"
	ServiceErrorRate Operation = "SERVICE_ERROR_RATE"
	DatastoreLatency Operation = "DATASTORE_LATENCY"
	// ConsumerSlowdown delays each message handled by one local queue slot
	// (q<N>). It never touches the broker, offsets, acknowledgements or
	// queue contents.
	ConsumerSlowdown Operation = "CONSUMER_SLOWDOWN"
)

type rule struct {
	params    map[string][2]int64
	needsSlot bool
	// slotPrefix is the local slot family the operation targets ("d" or "q").
	slotPrefix string
}

// rules is the complete allowlist as data.
var rules = map[Operation]rule{
	ServiceLatency:   {params: map[string][2]int64{"latency_ms": {1, 30000}}},
	ServiceErrorRate: {params: map[string][2]int64{"error_ppm": {1, 1000000}}},
	DatastoreLatency: {params: map[string][2]int64{"latency_ms": {1, 10000}}, needsSlot: true, slotPrefix: "d"},
	ConsumerSlowdown: {params: map[string][2]int64{"delay_ms": {1, 10000}}, needsSlot: true, slotPrefix: "q"},
}

const (
	// MaxHorizon bounds how far in the future a deadline may sit.
	MaxHorizon = time.Hour
	// maxRecords bounds registry memory; only finished records are dropped.
	maxRecords = 64
	// retention is how many buckets of counters are kept (ten minutes).
	retention = 60000
)

var (
	keyPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	slotPatterns = map[string]*regexp.Regexp{
		"d": regexp.MustCompile(`^d[0-9]{1,3}$`),
		"q": regexp.MustCompile(`^q[0-9]{1,3}$`),
	}

	secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api-key", "api_key", "bearer"}
)

// Spec is the complete, non-secret description of one intervention.
type Spec struct {
	Key       string           `json:"key"`
	Operation Operation        `json:"operation"`
	Slot      string           `json:"slot,omitempty"`
	Params    map[string]int64 `json:"params"`
	ExpiresAt time.Time        `json:"expires_at"`
	// ProviderKind is the provider family the caller asserts the slot is
	// backed by ("redis", "minio", "kafka", "rabbitmq", ...). The node
	// knows what each of its own slots really is, so it, not the caller,
	// decides whether the assertion holds: a Redis-latency fault must not
	// land on a MinIO slot, nor a RabbitMQ consumer slowdown on a Kafka
	// one, however the operator's target file describes them (DB5-011).
	ProviderKind string `json:"provider_kind,omitempty"`
}

type ErrorKind string

const (
	ErrKindInvalidSpec ErrorKind = "INVALID_SPEC"
	ErrKindUnsupported ErrorKind = "UNSUPPORTED_OPERATION"
	ErrKindKeyConflict ErrorKind = "KEY_CONFLICT"
	ErrKindBusy        ErrorKind = "OPERATION_BUSY"
	ErrKindExpired     ErrorKind = "ALREADY_EXPIRED"
	ErrKindMalformed   ErrorKind = "MALFORMED_REQUEST"
	ErrKindDisabled    ErrorKind = "CONTROL_DISABLED"
)

// Error is the typed intervention error; match a class with errors.Is
// against the Err* sentinels.
type Error struct {
	Kind   ErrorKind `json:"kind"`
	Detail string    `json:"detail,omitempty"`
}

var (
	ErrInvalidSpec = &Error{Kind: ErrKindInvalidSpec}
	ErrUnsupported = &Error{Kind: ErrKindUnsupported}
	ErrKeyConflict = &Error{Kind: ErrKindKeyConflict}
	ErrBusy        = &Error{Kind: ErrKindBusy}
	ErrExpired     = &Error{Kind: ErrKindExpired}
	ErrMalformed   = &Error{Kind: ErrKindMalformed}
	ErrDisabled    = &Error{Kind: ErrKindDisabled}
)

func (e *Error) Error() string { return fmt.Sprintf("intervention %s: %s", e.Kind, e.Detail) }

func (e *Error) Is(target error) bool {
	var t *Error
	if !errors.As(target, &t) {
		return false
	}

	return t.Kind == e.Kind
}

func fail(kind ErrorKind, format string, args ...any) error {
	return &Error{Kind: kind, Detail: fmt.Sprintf(format, args...)}
}

// Validate enforces the allowlist and strict bounds.
func (s Spec) Validate() error {
	if !keyPattern.MatchString(s.Key) {
		return fail(ErrKindInvalidSpec, "invalid key")
	}
	lower := strings.ToLower(s.Key)
	for _, m := range secretMarkers {
		if strings.Contains(lower, m) {
			return fail(ErrKindInvalidSpec, "key contains a secret marker")
		}
	}

	r, ok := rules[s.Operation]
	if !ok {
		return fail(ErrKindUnsupported, "operation %q is not allowlisted", s.Operation)
	}
	if r.needsSlot != (s.Slot != "") || (s.Slot != "" && !slotPatterns[r.slotPrefix].MatchString(s.Slot)) {
		return fail(ErrKindInvalidSpec, "slot must be a local slot of the operation's family iff the operation targets one")
	}
	if len(s.Params) != len(r.params) {
		return fail(ErrKindInvalidSpec, "params must be exactly the operation's parameters")
	}
	for name, b := range r.params {
		v, ok := s.Params[name]
		if !ok || v < b[0] || v > b[1] {
			return fail(ErrKindInvalidSpec, "param %q missing or outside [%d,%d]", name, b[0], b[1])
		}
	}
	if s.ExpiresAt.IsZero() {
		return fail(ErrKindInvalidSpec, "absolute expires_at is required")
	}

	return nil
}

func sameSpec(a, b Spec) bool {
	if a.Operation != b.Operation || a.Slot != b.Slot || a.ProviderKind != b.ProviderKind ||
		!a.ExpiresAt.Equal(b.ExpiresAt) || len(a.Params) != len(b.Params) {
		return false
	}
	for k, v := range a.Params {
		if bv, ok := b.Params[k]; !ok || bv != v {
			return false
		}
	}

	return true
}

// Cause records what ended an intervention.
type Cause string

const (
	CauseNone    Cause = ""
	CauseRemoved Cause = "REMOVED"
	CauseExpired Cause = "EXPIRED"
)

// Status is the private view of one intervention plus window counters.
type Status struct {
	Found     bool      `json:"found"`
	Active    bool      `json:"active"`
	AppliedAt time.Time `json:"applied_at,omitempty"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	Cause     Cause     `json:"cause,omitempty"`
	// Exercised counts operations that reached the affected path in the
	// window, with or without the intervention; Affected counts those that
	// had the intervention applied.
	Exercised int64 `json:"exercised"`
	Affected  int64 `json:"affected"`
}

// Decision is what the business-request hook must do for one request.
type Decision struct {
	Delay time.Duration
	Fail  bool
}

// bucketWidth is the counter resolution. A bucket belongs to a window when
// its start lies inside it, so a window never counts a bucket that began
// before it: a recovery window cannot inherit the tail of the fault.
const bucketWidth = 10 * time.Millisecond

type series map[int64]int64

func (s series) add(at time.Time) {
	k := at.UnixNano() / int64(bucketWidth)
	s[k]++
	if len(s) > retention+retention/4 {
		floor := k - retention
		for old := range s {
			if old < floor {
				delete(s, old)
			}
		}
	}
}

// sum counts buckets whose start lies in the half-open window [from, to).
func (s series) sum(from, to time.Time) int64 {
	var n int64
	for k, c := range s {
		start := time.Unix(0, k*int64(bucketWidth))
		if !start.Before(from) && start.Before(to) {
			n += c
		}
	}

	return n
}

type record struct {
	spec      Spec
	appliedAt time.Time
	endedAt   time.Time
	cause     Cause
	affected  series
}

// Registry owns idempotency, deadlines, inspection, application and removal.
// Deadlines are absolute: an intervention whose ExpiresAt has passed is never
// active, whether or not anyone has looked at it since.
type Registry struct {
	now func() time.Time

	mu    sync.Mutex
	recs  map[string]*record
	order []string
	// slotProviders is what each local slot is really backed by, as the
	// node's own world configuration says: "d0" -> "redis", "q1" ->
	// "kafka". It is the node's ground truth, never the caller's claim.
	slotProviders map[string]string
	// slotProvidersDeclared distinguishes legacy absence from an explicit
	// declaration that this workload owns zero provider-backed slots.
	slotProvidersDeclared bool
	exercised             map[string]series
	// failed counts, per observed path, the operations that completed
	// unsuccessfully. It is fed only by the passive observation hooks and is
	// never consulted to decide what a request does.
	failed map[string]series
	// inflight are the observed operations that have started and not yet
	// ended, so a wait that is still going on is observable while it lasts.
	inflight map[uint64]inflightOp
	opSeq    uint64
	seq      uint64
}

type inflightOp struct {
	path  string
	start time.Time
}

func NewRegistry(now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}

	return &Registry{now: now, recs: map[string]*record{}, exercised: map[string]series{}, failed: map[string]series{}, inflight: map[uint64]inflightOp{}}
}

// SetSlotProviders declares what this node's own slots are backed by. Once
// declared, an intervention on a slot must name the provider family that
// slot really has, so a provider-specific fault can never be applied to a
// slot of another provider (DB5-011). Calling this method with an empty map
// explicitly declares zero slots and therefore rejects every slot-targeted
// request. Only a registry for which the method was never called retains the
// legacy compatibility behaviour.
func (r *Registry) SetSlotProviders(providers map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.slotProvidersDeclared = true
	r.slotProviders = make(map[string]string, len(providers))
	for slot, kind := range providers {
		r.slotProviders[slot] = kind
	}
}

// checkSlotProviderLocked enforces the declared provider family of a slot.
func (r *Registry) checkSlotProviderLocked(s Spec) error {
	if !r.slotProvidersDeclared || s.Slot == "" {
		return nil
	}
	actual, known := r.slotProviders[s.Slot]
	if !known {
		return fail(ErrKindInvalidSpec, "slot %s is not a slot of this workload", s.Slot)
	}
	if s.ProviderKind == "" {
		return fail(ErrKindInvalidSpec, "an intervention on slot %s must name the provider family it targets", s.Slot)
	}
	if s.ProviderKind != actual {
		return fail(ErrKindInvalidSpec, "slot %s is not a %s slot", s.Slot, s.ProviderKind)
	}

	return nil
}

// expireLocked settles a lapsed deadline.
func (r *Registry) expireLocked(rec *record) {
	if rec.cause == CauseNone && !r.now().Before(rec.spec.ExpiresAt) {
		rec.cause = CauseExpired
		rec.endedAt = rec.spec.ExpiresAt
	}
}

func (r *Registry) statusLocked(rec *record, from, to time.Time) Status {
	r.expireLocked(rec)

	st := Status{
		Found: true, Active: rec.cause == CauseNone,
		AppliedAt: rec.appliedAt, EndedAt: rec.endedAt, Cause: rec.cause,
	}
	if !from.IsZero() && to.After(from) {
		st.Exercised = r.exercised[exerciseKey(rec.spec)].sum(from, to)
		st.Affected = rec.affected.sum(from, to)
	}

	return st
}

func exerciseKey(s Spec) string {
	if s.Operation == DatastoreLatency {
		return "ds/" + s.Slot
	}
	if s.Operation == ConsumerSlowdown {
		return "cn/" + s.Slot
	}

	return "req"
}

// Apply installs an intervention. The same key with the same spec returns the
// existing intervention (created=false, even after it ended: keys are
// single-use); the same key with a different spec is rejected. At most one
// intervention per operation and slot may be active, so a second
// application can never stack.
func (r *Registry) Apply(s Spec) (Status, bool, error) {
	if err := s.Validate(); err != nil {
		return Status{}, false, err
	}
	s.Params = cloneParams(s.Params)

	r.mu.Lock()
	defer r.mu.Unlock()

	// Fail closed before anything is recorded or applied.
	if err := r.checkSlotProviderLocked(s); err != nil {
		return Status{}, false, err
	}

	if rec, ok := r.recs[s.Key]; ok {
		if !sameSpec(rec.spec, s) {
			return Status{}, false, fail(ErrKindKeyConflict, "key already used for a different intervention")
		}

		return r.statusLocked(rec, time.Time{}, time.Time{}), false, nil
	}

	now := r.now()
	if !s.ExpiresAt.After(now) {
		return Status{}, false, fail(ErrKindExpired, "deadline has already passed")
	}
	if s.ExpiresAt.After(now.Add(MaxHorizon)) {
		return Status{}, false, fail(ErrKindInvalidSpec, "deadline beyond the %s horizon", MaxHorizon)
	}

	for _, other := range r.recs {
		r.expireLocked(other)
		if other.cause == CauseNone && other.spec.Operation == s.Operation && other.spec.Slot == s.Slot {
			return Status{}, false, fail(ErrKindBusy, "an intervention of this operation is already active")
		}
	}

	r.pruneLocked()
	rec := &record{spec: s, appliedAt: now, affected: series{}}
	r.recs[s.Key] = rec
	r.order = append(r.order, s.Key)

	return r.statusLocked(rec, time.Time{}, time.Time{}), true, nil
}

// pruneLocked drops the oldest finished records once the bound is reached.
func (r *Registry) pruneLocked() {
	for len(r.recs) >= maxRecords {
		dropped := false
		for i, k := range r.order {
			rec := r.recs[k]
			r.expireLocked(rec)
			if rec.cause != CauseNone {
				delete(r.recs, k)
				r.order = append(r.order[:i], r.order[i+1:]...)
				dropped = true

				break
			}
		}
		if !dropped {
			return
		}
	}
}

// Inspect reports one intervention and its counters over [from, to).
func (r *Registry) Inspect(key string, from, to time.Time) Status {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.recs[key]
	if !ok {
		return Status{}
	}

	return r.statusLocked(rec, from, to)
}

// Remove ends an intervention. Removing an absent, ended or expired
// intervention is a safe no-op.
func (r *Registry) Remove(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	rec, ok := r.recs[key]
	if !ok {
		return false
	}
	r.expireLocked(rec)
	if rec.cause != CauseNone {
		return false
	}
	rec.cause = CauseRemoved
	rec.endedAt = r.now()

	return true
}

func (r *Registry) activeLocked(op Operation, slot string) *record {
	for _, rec := range r.recs {
		r.expireLocked(rec)
		if rec.cause == CauseNone && rec.spec.Operation == op && rec.spec.Slot == slot {
			return rec
		}
	}

	return nil
}

// selected is the deterministic request selector: a stable hash of the
// intervention key and a request-local input, compared with the configured
// rate. The same key and input always give the same answer.
func selected(key, input string, ppm int64) bool {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(input))

	return int64(h.Sum64()%1000000) < ppm
}

// Request is the ordinary-business-request hook. The caller must never call
// it for health, readiness, metrics or control paths. input is a stable
// request-local value (for example a trace id); when empty a per-process
// sequence number is used.
func (r *Registry) Request(input string) Decision {
	r.mu.Lock()
	defer r.mu.Unlock()

	at := r.now()
	ser := r.exercised["req"]
	if ser == nil {
		ser = series{}
		r.exercised["req"] = ser
	}
	ser.add(at)

	if input == "" {
		r.seq++
		input = fmt.Sprintf("seq:%d", r.seq)
	}

	var d Decision
	if rec := r.activeLocked(ServiceLatency, ""); rec != nil {
		d.Delay = time.Duration(rec.spec.Params["latency_ms"]) * time.Millisecond
		rec.affected.add(at)
	}
	if rec := r.activeLocked(ServiceErrorRate, ""); rec != nil && selected(rec.spec.Key, input, rec.spec.Params["error_ppm"]) {
		d.Fail = true
		rec.affected.add(at)
	}

	return d
}

// Datastore is the datastore-operation hook for one local slot.
func (r *Registry) Datastore(slot string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	at := r.now()
	key := "ds/" + slot
	ser := r.exercised[key]
	if ser == nil {
		ser = series{}
		r.exercised[key] = ser
	}
	ser.add(at)

	rec := r.activeLocked(DatastoreLatency, slot)
	if rec == nil {
		return 0
	}
	rec.affected.add(at)

	return time.Duration(rec.spec.Params["latency_ms"]) * time.Millisecond
}

// Consumer is the per-message consumer hook for one local queue slot. It
// returns the delay to apply before the message is handled.
func (r *Registry) Consumer(slot string) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()

	at := r.now()
	key := "cn/" + slot
	ser := r.exercised[key]
	if ser == nil {
		ser = series{}
		r.exercised[key] = ser
	}
	ser.add(at)

	rec := r.activeLocked(ConsumerSlowdown, slot)
	if rec == nil {
		return 0
	}
	rec.affected.add(at)

	return time.Duration(rec.spec.Params["delay_ms"]) * time.Millisecond
}

func cloneParams(p map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(p))
	for k, v := range p {
		out[k] = v
	}

	return out
}

// callSlotPattern is the service-local call slot grammar (c<N>). Routing
// slots (r<N>) fan out to several targets, so Downstream never records a
// count on one of them: a routed call is recorded by Route, per target index.
var callSlotPattern = regexp.MustCompile(`^c[0-9]{1,3}$`)

// routeSlotPattern is the service-local routing slot grammar (r<N>).
var routeSlotPattern = regexp.MustCompile(`^r[0-9]{1,3}$`)

// maxRouteTarget bounds a routing slot's target index (route/r<N>/<i>).
const maxRouteTarget = 999

// observePathPattern is the complete grammar of observable paths: the
// synchronous calls on one call slot, the routed calls to one target index of
// one routing slot, and the contention-row updates on one local datastore slot.
var observePathPattern = regexp.MustCompile(`^((call/c|update/d)[0-9]{1,3}|route/r[0-9]{1,3}/[0-9]{1,3})$`)

var datastoreSlotPattern = regexp.MustCompile(`^d[0-9]{1,3}$`)

// LockWaitThreshold is how long a contention-row update must take, or have
// been waiting, to count as having waited behind a lock. A healthy
// autocommitted single-row update takes milliseconds.
const LockWaitThreshold = 250 * time.Millisecond

// BeginUpdate is the passive hook around one contention-row update on one
// local datastore slot: it records the start, and the returned func records
// the end. An update that took at least LockWaitThreshold is counted as
// waited, at its START instant, so it belongs to the window it began in and a
// recovery window never inherits a wait that began during the fault. Nothing
// here changes the operation.
func (r *Registry) BeginUpdate(slot string) func() {
	if !datastoreSlotPattern.MatchString(slot) {
		return func() {}
	}
	path := "update/" + slot

	r.mu.Lock()
	start := r.now()
	for _, m := range []map[string]series{r.exercised, r.failed} {
		if m[path] == nil {
			m[path] = series{}
		}
	}
	r.exercised[path].add(start)
	r.opSeq++
	id := r.opSeq
	r.inflight[id] = inflightOp{path: path, start: start}
	r.mu.Unlock()

	var once sync.Once

	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.inflight, id)
			if r.now().Sub(start) >= LockWaitThreshold {
				r.failed[path].add(start)
			}
		})
	}
}

// Downstream is the passive downstream-call hook for one local call slot: it
// records that one call on the slot completed, and whether it failed. It
// never changes what the call does, and nothing here is logged, labelled or
// exported: the counts are served only to the loopback control client.
func (r *Registry) Downstream(slot string, failed bool) {
	if !callSlotPattern.MatchString(slot) {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	at := r.now()
	key := "call/" + slot
	for _, m := range []map[string]series{r.exercised, r.failed} {
		if m[key] == nil {
			m[key] = series{}
		}
	}
	r.exercised[key].add(at)
	if failed {
		r.failed[key].add(at)
	}
}

// Route is the passive hook for one routed call: the request this service
// routed on routing slot `slot` to the target at index `target` of the slot's
// ordered target list completed, and whether it failed. It is recorded under
// route/<slot>/<target>, so the call is attributable to exactly one
// dependency (a front door routes most of a world's traffic to its first
// tier: without it, a crash of a routed-to service shows no failed in-world
// call on any call slot; F01 ep-8f2a8ab6a329a4bcdfb5). Like Downstream it
// never changes the call and nothing is logged, labelled or exported.
func (r *Registry) Route(slot string, target int, failed bool) {
	if !routeSlotPattern.MatchString(slot) || target < 0 || target > maxRouteTarget {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	at := r.now()
	key := fmt.Sprintf("route/%s/%d", slot, target)
	for _, m := range []map[string]series{r.exercised, r.failed} {
		if m[key] == nil {
			m[key] = series{}
		}
	}
	r.exercised[key].add(at)
	if failed {
		r.failed[key].add(at)
	}
}

// PathObservation is what the workload did on one observed path in a window:
// every operation that reached it, and those that failed.
type PathObservation struct {
	Exercised int64 `json:"exercised"`
	Failed    int64 `json:"failed"`
}

// ObserveRequest asks for one path's counters over [From, To).
type ObserveRequest struct {
	Path string    `json:"path"`
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Observe reports one path's passive counters over the half-open window
// [from, to). It is read-only: it cannot apply, change or remove anything.
func (r *Registry) Observe(path string, from, to time.Time) (PathObservation, error) {
	if !observePathPattern.MatchString(path) {
		return PathObservation{}, fail(ErrKindInvalidSpec, "path must be call/c<N>, route/r<N>/<i> or update/d<N>")
	}
	if from.IsZero() || !to.After(from) {
		return PathObservation{}, fail(ErrKindInvalidSpec, "window must be a non-empty absolute interval")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	o := PathObservation{Exercised: r.exercised[path].sum(from, to), Failed: r.failed[path].sum(from, to)}
	// An operation still waiting now has already waited, even though it has
	// not ended: F-PG-LOCK-CONTENTION holds its lock across the whole effect
	// window, so its waiters are typically still blocked when it is observed.
	now := r.now()
	for _, op := range r.inflight {
		if op.path == path && !op.start.Before(from) && op.start.Before(to) && now.Sub(op.start) >= LockWaitThreshold {
			o.Failed++
		}
	}

	return o, nil
}
