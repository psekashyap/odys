package provider

import (
	"context"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Fake is an in-memory provider world for contract tests. It stands for the
// external targets themselves, so it outlives any controller: a "restarted"
// controller resolves the same Fake through a fresh Resolver.
//
// Target-native expiry is enforced by the target (lazily, on every access
// once the clock passes ExpiresAt). External-lease expiry is enforced only
// when ExpireLeases runs, standing for the external lease holder; the target
// itself never clears a lease-bound mutation.
type Fake struct {
	now func() time.Time

	mu        sync.Mutex
	targets   map[Ref]*fakeTarget
	mutations map[MutationKey]*fakeMutation
}

type fakeTarget struct {
	kind        Kind
	unreachable bool
	// refuse, when set, is returned by every Apply before anything is
	// mutated (RefuseApply).
	refuse error
	ops         []time.Time
	applyCalls  int
	created     int
	reverted    int
	// identity is the current instance of the target, for targets whose
	// mutation lives inside one instance. It is empty until ReplaceInstance
	// or SetInstance is used, so every existing test sees the earlier
	// behaviour of a target that reports no identity.
	identity string
	// generation counts replacements, for a readable default identity.
	generation int
}

type fakeMutation struct {
	ref       Ref
	m         Mutation
	appliedAt time.Time
	clearedAt time.Time
	cause     ClearCause
}

func NewFake(now func() time.Time) *Fake {
	return &Fake{
		now:       now,
		targets:   map[Ref]*fakeTarget{},
		mutations: map[MutationKey]*fakeMutation{},
	}
}

func (f *Fake) AddTarget(ref Ref, kind Kind) error {
	if err := ValidateRef(ref); err != nil {
		return err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.targets[ref] = &fakeTarget{kind: kind}

	return nil
}

// SetInstance gives ref an instance identity, standing for a target whose
// mutation lives inside one process (a runtime intervention in one pod).
func (f *Fake) SetInstance(ref Ref, identity string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, ok := f.targets[ref]; ok {
		t.identity = identity
	}
}

// ReplaceInstance stands for the target's process being replaced: the new
// instance has a new identity and none of the old one's mutations, exactly
// as a restarted pod has an empty intervention registry. Mutations applied
// to the old instance are forgotten here, not reverted: nobody removed
// them, the process that held them is simply gone.
func (f *Fake) ReplaceInstance(ref Ref) {
	f.mu.Lock()
	defer f.mu.Unlock()

	t, ok := f.targets[ref]
	if !ok {
		return
	}
	t.generation++
	t.identity = "instance-" + strconv.Itoa(t.generation)
	for key, fm := range f.mutations {
		if fm.ref == ref {
			delete(f.mutations, key)
		}
	}
}

// SetReachable makes every Handle call on ref fail with ErrUnreachable.
func (f *Fake) SetReachable(ref Ref, reachable bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, ok := f.targets[ref]; ok {
		t.unreachable = !reachable
	}
}

// RefuseApply makes every Apply on ref fail with err before anything is
// mutated, standing for a target that rejects the mutation itself (a failed
// precondition, as the F6 binding check does) rather than being unreachable.
// A nil err clears it.
func (f *Fake) RefuseApply(ref Ref, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, ok := f.targets[ref]; ok {
		t.refuse = err
	}
}

// Exercise records n operations reaching ref at the current instant.
func (f *Fake) Exercise(ref Ref, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if t, ok := f.targets[ref]; ok {
		at := f.now()
		for i := 0; i < n; i++ {
			t.ops = append(t.ops, at)
		}
	}
}

// ExpireLeases runs the external lease holder once: every lease-bound
// mutation whose lease has lapsed is cleared. It returns how many it cleared.
func (f *Fake) ExpireLeases() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	now := f.now()
	n := 0
	for _, fm := range f.mutations {
		if fm.m.Expiry == ExpiryExternalLease && fm.cause == ClearedNotApplied && !now.Before(fm.m.ExpiresAt) {
			fm.clearedAt = now
			fm.cause = ClearedByLeaseLapse
			n++
		}
	}

	return n
}

// Counters reports how often ref was really mutated. ApplyCalls counts every
// Apply call; Created counts mutations that actually landed; Reverted counts
// Reverts that actually removed something.
type Counters struct {
	ApplyCalls int
	Created    int
	Reverted   int
	Present    int
}

func (f *Fake) Counters(ref Ref) Counters {
	f.mu.Lock()
	defer f.mu.Unlock()

	t, ok := f.targets[ref]
	if !ok {
		return Counters{}
	}

	c := Counters{ApplyCalls: t.applyCalls, Created: t.created, Reverted: t.reverted}
	for _, fm := range f.mutations {
		f.expireLocked(fm)
		if fm.ref == ref && fm.cause == ClearedNotApplied {
			c.Present++
		}
	}

	return c
}

// Keys lists every mutation key ever applied to ref, sorted.
func (f *Fake) Keys(ref Ref) []MutationKey {
	f.mu.Lock()
	defer f.mu.Unlock()

	var keys []MutationKey
	for k, fm := range f.mutations {
		if fm.ref == ref {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })

	return keys
}

// Resolve implements Resolver. Every call returns a fresh Handle value, so a
// handle never carries state across a controller restart.
func (f *Fake) Resolve(ctx context.Context, ref Ref) (Handle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateRef(ref); err != nil {
		return nil, err
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	t, ok := f.targets[ref]
	if !ok {
		return nil, &Error{Kind: ErrorUnknownRef, Ref: ref, Detail: "no such target"}
	}

	return &fakeHandle{f: f, ref: ref, kind: t.kind}, nil
}

// expireLocked applies target-native expiry. The target clears the mutation
// at exactly ExpiresAt, with no controller involvement.
func (f *Fake) expireLocked(fm *fakeMutation) {
	if fm.m.Expiry == ExpiryTargetNative && fm.cause == ClearedNotApplied && !f.now().Before(fm.m.ExpiresAt) {
		fm.clearedAt = fm.m.ExpiresAt
		fm.cause = ClearedByTargetTTL
	}
}

type fakeHandle struct {
	f    *Fake
	ref  Ref
	kind Kind
}

func (h *fakeHandle) Ref() Ref   { return h.ref }
func (h *fakeHandle) Kind() Kind { return h.kind }

func (h *fakeHandle) target(ctx context.Context) (*fakeTarget, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	t, ok := h.f.targets[h.ref]
	if !ok {
		return nil, &Error{Kind: ErrorUnknownRef, Ref: h.ref, Detail: "no such target"}
	}
	if t.unreachable {
		return nil, &Error{Kind: ErrorUnreachable, Ref: h.ref, Detail: "target unreachable"}
	}

	return t, nil
}

func (h *fakeHandle) Apply(ctx context.Context, m Mutation) (ApplyResult, error) {
	if err := m.Validate(); err != nil {
		return ApplyResult{}, err
	}

	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	t, err := h.target(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	t.applyCalls++
	if t.refuse != nil {
		return ApplyResult{}, t.refuse
	}

	if fm, ok := h.f.mutations[m.Key]; ok {
		if fm.ref != h.ref || !sameMutation(fm.m, m) {
			return ApplyResult{}, &Error{Kind: ErrorKeyConflict, Ref: h.ref, Detail: "key reused for a different mutation"}
		}

		return ApplyResult{Created: false, AppliedAt: fm.appliedAt, TargetIdentity: t.identity, TargetIdentityKnown: true}, nil
	}

	fm := &fakeMutation{ref: h.ref, m: cloneMutation(m), appliedAt: h.f.now()}
	h.f.mutations[m.Key] = fm
	t.created++
	h.f.expireLocked(fm)

	return ApplyResult{Created: true, AppliedAt: fm.appliedAt, TargetIdentity: t.identity, TargetIdentityKnown: true}, nil
}

func (h *fakeHandle) Inspect(ctx context.Context, key MutationKey) (Inspection, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	t, err := h.target(ctx)
	if err != nil {
		return Inspection{}, err
	}

	fm, ok := h.f.mutations[key]
	if !ok || fm.ref != h.ref {
		return Inspection{Presence: Absent, TargetIdentity: t.identity}, nil
	}
	h.f.expireLocked(fm)

	in := Inspection{
		Presence: Absent, Applied: true, AppliedAt: fm.appliedAt,
		ClearedAt: fm.clearedAt, Cause: fm.cause, TargetIdentity: t.identity,
	}
	if fm.cause == ClearedNotApplied {
		in.Presence = Present
	}

	return in, nil
}

func (h *fakeHandle) Revert(ctx context.Context, key MutationKey) (RevertResult, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	t, err := h.target(ctx)
	if err != nil {
		return RevertResult{}, err
	}

	fm, ok := h.f.mutations[key]
	if !ok || fm.ref != h.ref {
		return RevertResult{}, nil
	}
	h.f.expireLocked(fm)
	if fm.cause != ClearedNotApplied {
		return RevertResult{}, nil
	}

	fm.clearedAt = h.f.now()
	fm.cause = ClearedByRevert
	t.reverted++

	return RevertResult{Removed: true}, nil
}

func (h *fakeHandle) Sample(ctx context.Context, key MutationKey, from, to time.Time) (Sample, error) {
	h.f.mu.Lock()
	defer h.f.mu.Unlock()

	t, err := h.target(ctx)
	if err != nil {
		return Sample{}, err
	}

	fm, ok := h.f.mutations[key]
	if ok {
		h.f.expireLocked(fm)
	}

	s := Sample{TargetIdentity: t.identity}
	for _, at := range t.ops {
		if at.Before(from) || !at.Before(to) {
			continue
		}
		s.Exercised++
		if ok && fm.ref == h.ref && !at.Before(fm.appliedAt) && (fm.cause == ClearedNotApplied || at.Before(fm.clearedAt)) {
			s.Affected++
		}
	}

	return s, nil
}

func sameMutation(a, b Mutation) bool {
	if a.Operation != b.Operation || a.Expiry != b.Expiry || !a.ExpiresAt.Equal(b.ExpiresAt) || len(a.Params) != len(b.Params) {
		return false
	}
	for k, v := range a.Params {
		if bv, ok := b.Params[k]; !ok || bv != v {
			return false
		}
	}

	return true
}

func cloneMutation(m Mutation) Mutation {
	params := make(map[string]int64, len(m.Params))
	for k, v := range m.Params {
		params[k] = v
	}
	m.Params = params

	return m
}
