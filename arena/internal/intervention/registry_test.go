package intervention

import (
	"errors"
	"fmt"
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

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)} }

func latencySpec(c *clock, key string, ms int64) Spec {
	return Spec{Key: key, Operation: ServiceLatency, Params: map[string]int64{"latency_ms": ms}, ExpiresAt: c.now().Add(time.Minute)}
}

func TestSameKeySameSpecReturnsExisting(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := latencySpec(c, "k1", 100)

	_, created, err := r.Apply(s)
	if err != nil || !created {
		t.Fatalf("first apply: %v %v", created, err)
	}
	st, created, err := r.Apply(s)
	if err != nil || created || !st.Active {
		t.Fatalf("second apply: %+v %v %v", st, created, err)
	}
}

func TestSameKeyDifferentSpecRejected(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	if _, _, err := r.Apply(latencySpec(c, "k1", 100)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Apply(latencySpec(c, "k1", 200)); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("got %v", err)
	}
}

func TestKeyIsSingleUseAfterRemoval(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := latencySpec(c, "k1", 100)
	_, _, _ = r.Apply(s)
	r.Remove("k1")

	st, created, err := r.Apply(s)
	if err != nil || created || st.Active {
		t.Fatalf("stale retry re-injected: %+v %v %v", st, created, err)
	}
}

func TestDuplicateRemoveIsSafe(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	_, _, _ = r.Apply(latencySpec(c, "k1", 100))

	if !r.Remove("k1") {
		t.Fatal("first remove should remove")
	}
	if r.Remove("k1") || r.Remove("never-existed") {
		t.Fatal("duplicate/absent remove must be a no-op")
	}
}

func TestAbsoluteExpiryRemovesAutomatically(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := latencySpec(c, "k1", 100)
	_, _, _ = r.Apply(s)

	if d := r.Request("a").Delay; d != 100*time.Millisecond {
		t.Fatalf("active delay %v", d)
	}
	c.t = s.ExpiresAt
	if d := r.Request("a").Delay; d != 0 {
		t.Fatalf("expired intervention still delays %v", d)
	}
	st := r.Inspect("k1", time.Time{}, time.Time{})
	if st.Active || st.Cause != CauseExpired || !st.EndedAt.Equal(s.ExpiresAt) {
		t.Fatalf("expired status %+v", st)
	}
	if r.Remove("k1") {
		t.Fatal("removing an expired intervention must be a no-op")
	}
}

func TestExpiredNeverActiveWithoutAnyoneLooking(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := latencySpec(c, "k1", 100)
	_, _, _ = r.Apply(s)
	c.add(time.Hour) // nothing touched the registry meanwhile

	if r.Inspect("k1", time.Time{}, time.Time{}).Active {
		t.Fatal("lapsed deadline treated as active")
	}
}

func TestPastAndFarDeadlinesRejected(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := latencySpec(c, "k1", 100)
	s.ExpiresAt = c.now()
	if _, _, err := r.Apply(s); !errors.Is(err, ErrExpired) {
		t.Fatalf("past deadline: %v", err)
	}
	s.ExpiresAt = c.now().Add(MaxHorizon + time.Second)
	if _, _, err := r.Apply(s); !errors.Is(err, ErrInvalidSpec) {
		t.Fatalf("far deadline: %v", err)
	}
}

func TestBoundedParametersAndAllowlist(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	exp := c.now().Add(time.Minute)
	bad := []Spec{
		{Key: "k", Operation: ServiceLatency, Params: map[string]int64{"latency_ms": 0}, ExpiresAt: exp},
		{Key: "k", Operation: ServiceLatency, Params: map[string]int64{"latency_ms": 30001}, ExpiresAt: exp},
		{Key: "k", Operation: ServiceLatency, Params: map[string]int64{"latency_ms": 5, "extra": 1}, ExpiresAt: exp},
		{Key: "k", Operation: ServiceLatency, Params: map[string]int64{}, ExpiresAt: exp},
		{Key: "k", Operation: ServiceErrorRate, Params: map[string]int64{"error_ppm": 1000001}, ExpiresAt: exp},
		{Key: "k", Operation: DatastoreLatency, Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp},                // slot required
		{Key: "k", Operation: DatastoreLatency, Slot: "redis", Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp}, // slot must be dN
		{Key: "k", Operation: ServiceLatency, Slot: "d0", Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp},      // slot forbidden
		{Key: "k", Operation: DatastoreLatency, Slot: "d0", Params: map[string]int64{"latency_ms": 10001}, ExpiresAt: exp},
	}
	for i, s := range bad {
		if _, _, err := r.Apply(s); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("case %d accepted or wrong error: %v", i, err)
		}
	}

	for _, op := range []Operation{"RUN_COMMAND", "REDIS_FLUSHALL", "POD_KILL", "", "service_latency"} {
		s := Spec{Key: "k", Operation: op, Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp}
		if _, _, err := r.Apply(s); !errors.Is(err, ErrUnsupported) {
			t.Errorf("operation %q: %v", op, err)
		}
	}
	// The consumer-slowdown extension adds exactly one operation (CONSUMER_SLOWDOWN) to F5's three.
	if len(rules) != 4 {
		t.Errorf("allowlist has %d operations, want exactly 4", len(rules))
	}
}

func TestSecretBearingKeysRejected(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	for _, k := range []string{"my-password", "TOKEN-1", "a b", "k:v", "k@h", "k=v", ""} {
		if _, _, err := r.Apply(latencySpec(c, k, 5)); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
}

func TestSecondApplicationNeverStacks(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	_, _, _ = r.Apply(latencySpec(c, "k1", 100))

	if _, _, err := r.Apply(latencySpec(c, "k2", 100)); !errors.Is(err, ErrBusy) {
		t.Fatalf("second key on same operation: %v", err)
	}
	if d := r.Request("x").Delay; d != 100*time.Millisecond {
		t.Fatalf("stacked delay %v", d)
	}

	// Different slots are independent targets.
	exp := c.now().Add(time.Minute)
	a := Spec{Key: "d0k", Operation: DatastoreLatency, Slot: "d0", Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp}
	b := Spec{Key: "d1k", Operation: DatastoreLatency, Slot: "d1", Params: map[string]int64{"latency_ms": 5}, ExpiresAt: exp}
	if _, _, err := r.Apply(a); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Apply(b); err != nil {
		t.Fatal(err)
	}
	// After removal a new key may be applied.
	r.Remove("k1")
	if _, _, err := r.Apply(latencySpec(c, "k3", 50)); err != nil {
		t.Fatal(err)
	}
}

func TestErrorSelectorDeterministicAndBounded(t *testing.T) {
	for _, ppm := range []int64{1, 100000, 500000, 1000000} {
		hits := 0
		const n = 20000
		for i := 0; i < n; i++ {
			in := fmt.Sprintf("trace-%d", i)
			a, b := selected("key", in, ppm), selected("key", in, ppm)
			if a != b {
				t.Fatalf("selector not reproducible for %s", in)
			}
			if a {
				hits++
			}
		}
		want := float64(n) * float64(ppm) / 1e6
		tol := 0.03*float64(n) + 1
		if ppm == 1000000 && hits != n || ppm == 1 && hits > 5 || float64(hits) < want-tol || float64(hits) > want+tol {
			t.Errorf("ppm %d: %d hits of %d, want about %.0f", ppm, hits, n, want)
		}
	}
}

func TestErrorRateHonouredAndNoMultiplication(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	s := Spec{Key: "k1", Operation: ServiceErrorRate, Params: map[string]int64{"error_ppm": 200000}, ExpiresAt: c.now().Add(time.Minute)}
	_, _, _ = r.Apply(s)
	_, _, _ = r.Apply(s) // duplicate application
	if _, _, err := r.Apply(Spec{Key: "k2", Operation: ServiceErrorRate, Params: map[string]int64{"error_ppm": 200000}, ExpiresAt: s.ExpiresAt}); !errors.Is(err, ErrBusy) {
		t.Fatalf("second key: %v", err)
	}

	const n = 10000
	fails := 0
	for i := 0; i < n; i++ {
		if r.Request(fmt.Sprintf("t%d", i)).Fail {
			fails++
		}
	}
	if fails < 1700 || fails > 2300 {
		t.Fatalf("%d failures of %d at 20%%", fails, n)
	}

	c.t = s.ExpiresAt
	for i := 0; i < 100; i++ {
		if r.Request(fmt.Sprintf("t%d", i)).Fail {
			t.Fatal("failure after expiry")
		}
	}
}

func TestSequenceFallbackIsDeterministic(t *testing.T) {
	run := func() []bool {
		c := newClock()
		r := NewRegistry(c.now)
		_, _, _ = r.Apply(Spec{Key: "k1", Operation: ServiceErrorRate, Params: map[string]int64{"error_ppm": 300000}, ExpiresAt: c.now().Add(time.Minute)})
		var out []bool
		for i := 0; i < 200; i++ {
			out = append(out, r.Request("").Fail)
		}

		return out
	}
	a, b := run(), run()
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("sequence-based selection is not reproducible")
		}
	}
}

func TestWindowCountersSeparateExercisedFromAffected(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	start := c.now()
	for i := 0; i < 3; i++ { // healthy traffic before the intervention
		r.Request("h")
	}
	c.add(2 * time.Second)
	mid := c.now()
	_, _, _ = r.Apply(latencySpec(c, "k1", 10))
	for i := 0; i < 5; i++ {
		r.Request("x")
	}
	c.add(2 * time.Second)
	end := c.now()

	before := r.Inspect("k1", start, mid)
	during := r.Inspect("k1", mid, end)
	if before.Exercised != 3 || before.Affected != 0 {
		t.Errorf("before: %+v", before)
	}
	if during.Exercised != 5 || during.Affected != 5 {
		t.Errorf("during: %+v", during)
	}
	r.Remove("k1")
	for i := 0; i < 4; i++ {
		r.Request("y")
	}
	c.add(2 * time.Second)
	after := r.Inspect("k1", end, c.now())
	if after.Exercised != 4 || after.Affected != 0 {
		t.Errorf("after: %+v", after)
	}
}

func TestDatastoreLatencyOnlyTargetsItsSlot(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	_, _, _ = r.Apply(Spec{Key: "k1", Operation: DatastoreLatency, Slot: "d1", Params: map[string]int64{"latency_ms": 40}, ExpiresAt: c.now().Add(time.Minute)})

	if d := r.Datastore("d0"); d != 0 {
		t.Errorf("d0 delayed %v", d)
	}
	if d := r.Datastore("d1"); d != 40*time.Millisecond {
		t.Errorf("d1 delay %v", d)
	}
	if d := r.Request("x").Delay; d != 0 {
		t.Errorf("business hook delayed by a datastore intervention: %v", d)
	}
}

func TestConcurrentApplyInspectRemoveRaceSafe(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 300; i++ {
				key := fmt.Sprintf("k%d", i%5)
				switch (g + i) % 5 {
				case 0:
					_, _, _ = r.Apply(latencySpec(c, key, 10))
				case 1:
					r.Inspect(key, c.now().Add(-time.Minute), c.now().Add(time.Minute))
				case 2:
					r.Remove(key)
				case 3:
					r.Request("x")
				default:
					c.add(time.Millisecond)
					r.Datastore("d0")
				}
			}
		}()
	}
	wg.Wait()
}

func TestRegistryMemoryBounded(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	for i := 0; i < 500; i++ {
		s := latencySpec(c, fmt.Sprintf("k%d", i), 10)
		if _, _, err := r.Apply(s); err != nil {
			t.Fatal(err)
		}
		r.Remove(s.Key)
	}
	if len(r.recs) > maxRecords {
		t.Fatalf("%d records retained", len(r.recs))
	}
}
