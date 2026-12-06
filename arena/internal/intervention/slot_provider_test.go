package intervention

import (
	"errors"
	"testing"
	"time"
)

// DB5-011 / T8. A provider-specific fault must land only on a slot of that
// provider. V6 checked nothing: a QUALIFIED Redis-latency fault fully
// qualified against a MinIO slot, and a RabbitMQ consumer slowdown was
// accepted and APPLIED on a Kafka-backed queue slot, because both reach the
// node through the same generic slot operation. The node knows what its own
// slots are; the caller's claim is checked against that, never trusted.

func v7Registry(t *testing.T) (*Registry, time.Time) {
	t.Helper()
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	r := NewRegistry(func() time.Time { return now })
	r.SetSlotProviders(map[string]string{
		"d0": "redis",
		"d1": "minio",
		"d2": "postgres",
		"q0": "kafka",
		"q1": "rabbitmq",
	})

	return r, now
}

func v7Spec(now time.Time, op Operation, slot, providerKind string, param string) Spec {
	return Spec{
		Key:          "ep-1/" + string(op) + "/" + slot,
		Operation:    op,
		Slot:         slot,
		ProviderKind: providerKind,
		Params:       map[string]int64{param: 100},
		ExpiresAt:    now.Add(time.Minute),
	}
}

func TestV7SlotProviderMismatchIsRefused(t *testing.T) {
	for name, tc := range map[string]struct {
		op                 Operation
		slot, providerKind string
		param              string
		ok                 bool
	}{
		"redis latency on its redis slot":          {DatastoreLatency, "d0", "redis", "latency_ms", true},
		"minio latency on its minio slot":          {DatastoreLatency, "d1", "minio", "latency_ms", true},
		"kafka slowdown on its kafka queue slot":   {ConsumerSlowdown, "q0", "kafka", "delay_ms", true},
		"rabbit slowdown on its rabbit queue slot": {ConsumerSlowdown, "q1", "rabbitmq", "delay_ms", true},

		"redis latency on a minio slot":     {DatastoreLatency, "d1", "redis", "latency_ms", false},
		"minio latency on a redis slot":     {DatastoreLatency, "d0", "minio", "latency_ms", false},
		"redis latency on a postgres slot":  {DatastoreLatency, "d2", "redis", "latency_ms", false},
		"rabbit slowdown on a kafka slot":   {ConsumerSlowdown, "q0", "rabbitmq", "delay_ms", false},
		"unknown provider on a known slot":  {ConsumerSlowdown, "q0", "nats", "delay_ms", false},
		"unclaimed provider on a slot":      {DatastoreLatency, "d0", "", "latency_ms", false},
		"a slot this workload does not own": {DatastoreLatency, "d9", "redis", "latency_ms", false},
	} {
		t.Run(name, func(t *testing.T) {
			r, now := v7Registry(t)

			_, created, err := r.Apply(v7Spec(now, tc.op, tc.slot, tc.providerKind, tc.param))
			if tc.ok {
				if err != nil || !created {
					t.Fatalf("a matching fault was refused: created=%v err=%v", created, err)
				}

				return
			}
			if err == nil {
				t.Fatal("a fault was applied to a slot of another provider")
			}
			if !errors.Is(err, ErrInvalidSpec) {
				t.Fatalf("err=%v, want an invalid-spec refusal", err)
			}
			// Fail closed: nothing was recorded, so nothing is active and no
			// later inspect can report it as applied.
			if st := r.Inspect(v7Spec(now, tc.op, tc.slot, tc.providerKind, tc.param).Key, time.Time{}, time.Time{}); st.Found {
				t.Fatalf("a refused fault left a record: %+v", st)
			}
		})
	}
}

// TestV7ServiceWideOperationsNeedNoProviderClaim: SERVICE_LATENCY and
// SERVICE_ERROR_RATE target the service itself, not a provider-backed slot.
func TestV7ServiceWideOperationsNeedNoProviderClaim(t *testing.T) {
	r, now := v7Registry(t)

	for _, op := range []struct {
		op    Operation
		param string
	}{{ServiceLatency, "latency_ms"}, {ServiceErrorRate, "error_ppm"}} {
		spec := Spec{
			Key:       "ep-1/" + string(op.op),
			Operation: op.op,
			Params:    map[string]int64{op.param: 100},
			ExpiresAt: now.Add(time.Minute),
		}
		if _, created, err := r.Apply(spec); err != nil || !created {
			t.Fatalf("%s refused: %v", op.op, err)
		}
	}
}

// TestV7RegistryWithoutDeclaredSlotsKeepsWorkingUnchanged: a registry built
// without a world configuration declares nothing and validates nothing
// extra, which is what the DAY4_FINAL unit tests build.
func TestV7RegistryWithoutDeclaredSlotsKeepsWorkingUnchanged(t *testing.T) {
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	r := NewRegistry(func() time.Time { return now })

	if _, created, err := r.Apply(v7Spec(now, DatastoreLatency, "d0", "", "latency_ms")); err != nil || !created {
		t.Fatalf("undeclared registry refused a slot fault: %v", err)
	}
}

func TestV7ExplicitEmptySlotDeclarationRejectsProviderMutation(t *testing.T) {
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	r := NewRegistry(func() time.Time { return now })
	r.SetSlotProviders(map[string]string{})
	spec := v7Spec(now, DatastoreLatency, "d0", "redis", "latency_ms")
	if _, created, err := r.Apply(spec); err == nil || created {
		t.Fatalf("explicit zero-slot declaration accepted mutation: created=%v err=%v", created, err)
	}
	if r.Inspect(spec.Key, time.Time{}, time.Time{}).Found {
		t.Fatal("refused empty-declaration mutation was recorded")
	}
}

// TestV7SlotProvidersAreACopy: the node's declaration cannot be mutated from
// outside after the fact.
func TestV7SlotProvidersAreACopy(t *testing.T) {
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	r := NewRegistry(func() time.Time { return now })
	declared := map[string]string{"d0": "redis"}
	r.SetSlotProviders(declared)
	declared["d0"] = "minio"

	if _, _, err := r.Apply(v7Spec(now, DatastoreLatency, "d0", "redis", "latency_ms")); err != nil {
		t.Fatalf("the declaration was mutated from outside: %v", err)
	}
}
