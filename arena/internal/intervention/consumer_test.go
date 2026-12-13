package intervention

import (
	"errors"
	"testing"
	"time"
)

func consumerSpec(c *clock, key, slot string, ms int64) Spec {
	return Spec{Key: key, Operation: ConsumerSlowdown, Slot: slot, Params: map[string]int64{"delay_ms": ms}, ExpiresAt: c.now().Add(time.Minute)}
}

func TestConsumerSlowdownSlotAndBounds(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)

	for i, s := range []Spec{
		consumerSpec(c, "k", "", 5),
		consumerSpec(c, "k", "d0", 5),
		consumerSpec(c, "k", "kafka", 5),
		consumerSpec(c, "k", "q0", 0),
		consumerSpec(c, "k", "q0", 10001),
	} {
		if _, _, err := r.Apply(s); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("case %d accepted or wrong error: %v", i, err)
		}
	}
	// a datastore operation may not take a queue slot
	bad := Spec{Key: "k", Operation: DatastoreLatency, Slot: "q0", Params: map[string]int64{"latency_ms": 5}, ExpiresAt: c.now().Add(time.Minute)}
	if _, _, err := r.Apply(bad); !errors.Is(err, ErrInvalidSpec) {
		t.Errorf("datastore op accepted a queue slot: %v", err)
	}
}

func TestConsumerHookDelaysOnlyAppliedSlotAndExpires(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)
	start := c.now()

	if d := r.Consumer("q0"); d != 0 {
		t.Fatalf("delay %v with no intervention", d)
	}
	if _, created, err := r.Apply(consumerSpec(c, "k", "q0", 50)); err != nil || !created {
		t.Fatalf("apply: %v %v", created, err)
	}
	if _, created, err := r.Apply(consumerSpec(c, "k", "q0", 50)); err != nil || created {
		t.Fatalf("duplicate apply: %v %v", created, err)
	}
	if _, _, err := r.Apply(consumerSpec(c, "k2", "q0", 60)); !errors.Is(err, ErrBusy) {
		t.Fatalf("stacked apply: %v", err)
	}

	if d := r.Consumer("q0"); d != 50*time.Millisecond {
		t.Errorf("q0 delay %v", d)
	}
	if d := r.Consumer("q1"); d != 0 {
		t.Errorf("q1 delayed %v", d)
	}

	c.t = c.t.Add(time.Second)
	st := r.Inspect("k", start, c.now().Add(time.Second))
	if st.Exercised != 2 || st.Affected != 1 {
		t.Errorf("exercised=%d affected=%d, want 2/1", st.Exercised, st.Affected)
	}

	c.t = c.t.Add(2 * time.Minute)
	if d := r.Consumer("q0"); d != 0 {
		t.Errorf("delay %v after expiry", d)
	}
}

func TestConsumerSlowdownKeySemanticsAndDuplicateRemove(t *testing.T) {
	c := newClock()
	r := NewRegistry(c.now)

	if _, created, err := r.Apply(consumerSpec(c, "k", "q0", 50)); err != nil || !created {
		t.Fatal(created, err)
	}
	// Same key, different spec: rejected.
	if _, _, err := r.Apply(consumerSpec(c, "k", "q0", 60)); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("same key different spec: %v", err)
	}
	if _, _, err := r.Apply(consumerSpec(c, "k", "q1", 50)); !errors.Is(err, ErrKeyConflict) {
		t.Fatalf("same key different slot: %v", err)
	}
	// Another slot is independent (no cross-slot stacking rule).
	if _, created, err := r.Apply(consumerSpec(c, "k2", "q1", 50)); err != nil || !created {
		t.Fatal(created, err)
	}

	if !r.Remove("k") {
		t.Fatal("first remove found nothing")
	}
	if r.Remove("k") {
		t.Fatal("duplicate remove reported a removal")
	}
	if r.Remove("never") {
		t.Fatal("removing an unknown key reported a removal")
	}
	if d := r.Consumer("q0"); d != 0 {
		t.Fatalf("delay after remove %v", d)
	}
	// Keys are single-use even after removal.
	if _, created, err := r.Apply(consumerSpec(c, "k", "q0", 50)); err != nil || created {
		t.Fatalf("re-apply after remove: %v %v", created, err)
	}
	if d := r.Consumer("q0"); d != 0 {
		t.Fatalf("stale re-apply re-armed the delay: %v", d)
	}
}
