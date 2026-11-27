package provider

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = t
}

var epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func world(t *testing.T) (*Fake, *clock, Handle) {
	t.Helper()

	c := &clock{t: epoch}
	f := NewFake(c.now)
	if err := f.AddTarget("redis/cache-a", KindRedis); err != nil {
		t.Fatal(err)
	}
	h, err := f.Resolve(context.Background(), "redis/cache-a")
	if err != nil {
		t.Fatal(err)
	}

	return f, c, h
}

func mutation(key MutationKey, expiry Expiry) Mutation {
	m := Mutation{Key: key, Operation: "latency", Params: map[string]int64{"latency_ms": 100}, Expiry: expiry}
	if expiry != ExpiryNone {
		m.ExpiresAt = epoch.Add(30 * time.Second)
	}

	return m
}

// The seam stays narrow: identity plus four target operations.
func TestHandleSeamIsNarrow(t *testing.T) {
	typ := reflect.TypeOf((*Handle)(nil)).Elem()
	var got []string
	for i := 0; i < typ.NumMethod(); i++ {
		got = append(got, typ.Method(i).Name)
	}
	want := []string{"Apply", "Inspect", "Kind", "Ref", "Revert", "Sample"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Handle methods %v, want %v", got, want)
	}
	if n := reflect.TypeOf((*Resolver)(nil)).Elem().NumMethod(); n != 1 {
		t.Fatalf("Resolver has %d methods", n)
	}
}

func TestRefIsOpaqueAndNonSecret(t *testing.T) {
	for _, ok := range []Ref{"redis/cache-a", "postgres/orders", "k8s/ns-a/deploy/checkout", "redis-streams/events.v1"} {
		if err := ValidateRef(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []Ref{
		"", "postgres://arena:pw@db:5432/orders", "redis://:pw@cache:6379", "cache:6379", "10.0.0.1:5432",
		"arena@db", "password=x", "redis/secret", "redis/api-key", "db/token", "Redis/Cache", "a b",
		"redis/", "/redis", "a/b/c/d/e", "redis?pw=1",
	} {
		if err := ValidateRef(bad); !errors.Is(err, ErrInvalidRef) {
			t.Errorf("%q: %v, want ErrInvalidRef", bad, err)
		}
	}
}

func TestMutationValidation(t *testing.T) {
	for name, m := range map[string]Mutation{
		"expiry without instant":  {Key: "k", Operation: "latency", Expiry: ExpiryTargetNative},
		"instant without expiry":  {Key: "k", Operation: "latency", Expiry: ExpiryNone, ExpiresAt: epoch},
		"unknown expiry":          {Key: "k", Operation: "latency", Expiry: "SOMETIMES"},
		"bad key":                 {Key: "", Operation: "latency", Expiry: ExpiryNone},
		"secret key":              {Key: "token", Operation: "latency", Expiry: ExpiryNone},
		"bad operation":           {Key: "k", Operation: "DROP TABLE", Expiry: ExpiryNone},
		"secret param name":       {Key: "k", Operation: "latency", Expiry: ExpiryNone, Params: map[string]int64{"password": 1}},
		"param name with symbols": {Key: "k", Operation: "latency", Expiry: ExpiryNone, Params: map[string]int64{"a=b": 1}},
	} {
		if err := m.Validate(); !errors.Is(err, ErrInvalidMutation) {
			t.Errorf("%s: %v, want ErrInvalidMutation", name, err)
		}
	}
}

func TestFakeApplyIsIdempotentAndKeysAreSingleUse(t *testing.T) {
	f, _, h := world(t)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		res, err := h.Apply(ctx, mutation("ep-1/F-A", ExpiryNone))
		if err != nil || res.Created != (i == 0) {
			t.Fatalf("apply %d: %+v %v", i, res, err)
		}
	}
	if c := f.Counters("redis/cache-a"); c.Created != 1 || c.ApplyCalls != 3 || c.Present != 1 {
		t.Fatalf("counters %+v", c)
	}

	conflicting := mutation("ep-1/F-A", ExpiryNone)
	conflicting.Params = map[string]int64{"latency_ms": 5000}
	if _, err := h.Apply(ctx, conflicting); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("key reuse: %v", err)
	}

	for i := 0; i < 2; i++ {
		res, err := h.Revert(ctx, "ep-1/F-A")
		if err != nil || res.Removed != (i == 0) {
			t.Fatalf("revert %d: %+v %v", i, res, err)
		}
	}

	// A stale retry after recovery never re-injects.
	if res, err := h.Apply(ctx, mutation("ep-1/F-A", ExpiryNone)); err != nil || res.Created {
		t.Fatalf("re-apply after revert: %+v %v", res, err)
	}
	in, _ := h.Inspect(ctx, "ep-1/F-A")
	if in.Presence != Absent || in.Cause != ClearedByRevert || !in.Applied {
		t.Fatalf("inspection %+v", in)
	}
	if c := f.Counters("redis/cache-a"); c.Created != 1 || c.Reverted != 1 || c.Present != 0 {
		t.Fatalf("counters %+v", c)
	}
}

func TestTargetNativeExpiryNeedsNoController(t *testing.T) {
	f, c, h := world(t)
	ctx := context.Background()

	if _, err := h.Apply(ctx, mutation("ep-1/F-A", ExpiryTargetNative)); err != nil {
		t.Fatal(err)
	}
	c.set(epoch.Add(30*time.Second - time.Nanosecond))
	if n := f.Counters("redis/cache-a").Present; n != 1 {
		t.Fatalf("cleared early: %d", n)
	}
	c.set(epoch.Add(30 * time.Second))
	in, _ := h.Inspect(ctx, "ep-1/F-A")
	if in.Presence != Absent || in.Cause != ClearedByTargetTTL || !in.ClearedAt.Equal(epoch.Add(30*time.Second)) {
		t.Fatalf("inspection %+v", in)
	}
	if f.ExpireLeases() != 0 {
		t.Fatal("lease holder touched a target-native mutation")
	}
}

func TestExternalLeaseExpiryIsNotTargetExpiry(t *testing.T) {
	f, c, h := world(t)
	ctx := context.Background()

	if _, err := h.Apply(ctx, mutation("ep-1/F-A", ExpiryExternalLease)); err != nil {
		t.Fatal(err)
	}
	c.set(epoch.Add(29 * time.Second))
	if f.ExpireLeases() != 0 {
		t.Fatal("lease cleared before it lapsed")
	}
	c.set(epoch.Add(time.Hour))
	if in, _ := h.Inspect(ctx, "ep-1/F-A"); in.Presence != Present {
		t.Fatal("the target cleared a lease-bound mutation by itself")
	}
	if f.ExpireLeases() != 1 {
		t.Fatal("lease holder did not clear the lapsed lease")
	}
	if in, _ := h.Inspect(ctx, "ep-1/F-A"); in.Presence != Absent || in.Cause != ClearedByLeaseLapse {
		t.Fatalf("inspection %+v", in)
	}
}

func TestSampleSeparatesExercisedFromAffected(t *testing.T) {
	f, c, h := world(t)
	ctx := context.Background()

	f.Exercise("redis/cache-a", 2) // before the mutation
	c.set(epoch.Add(time.Second))
	if _, err := h.Apply(ctx, mutation("ep-1/F-A", ExpiryNone)); err != nil {
		t.Fatal(err)
	}
	s, _ := h.Sample(ctx, "ep-1/F-A", epoch, epoch.Add(time.Minute))
	if s.Exercised != 2 || s.Affected != 0 {
		t.Fatalf("applied mutation with no traffic after it: %+v", s)
	}
	f.Exercise("redis/cache-a", 3)
	c.set(epoch.Add(2 * time.Second))
	_, _ = h.Revert(ctx, "ep-1/F-A")
	f.Exercise("redis/cache-a", 4)
	s, _ = h.Sample(ctx, "ep-1/F-A", epoch, epoch.Add(time.Minute))
	if s.Exercised != 9 || s.Affected != 3 {
		t.Fatalf("sample %+v, want 9 exercised, 3 affected", s)
	}
}

func TestUnreachableAndUnknownAreTyped(t *testing.T) {
	f, _, h := world(t)
	ctx := context.Background()

	f.SetReachable("redis/cache-a", false)
	if _, err := h.Apply(ctx, mutation("k", ExpiryNone)); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("apply: %v", err)
	}
	if _, err := h.Inspect(ctx, "k"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("inspect: %v", err)
	}
	if _, err := h.Revert(ctx, "k"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("revert: %v", err)
	}
	if _, err := h.Sample(ctx, "k", epoch, epoch.Add(time.Second)); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("sample: %v", err)
	}

	if _, err := f.Resolve(ctx, "redis/missing"); !errors.Is(err, ErrUnknownRef) {
		t.Fatalf("resolve unknown: %v", err)
	}
	if _, err := f.Resolve(ctx, "redis://x"); !errors.Is(err, ErrInvalidRef) {
		t.Fatalf("resolve invalid: %v", err)
	}

	sentinels := []error{ErrUnknownRef, ErrInvalidRef, ErrUnreachable, ErrInvalidMutation, ErrKeyConflict}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) = %v", a, b, errors.Is(a, b))
			}
		}
	}
}
