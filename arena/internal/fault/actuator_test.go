package fault

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// The frozen contract has exactly these six methods.
func TestActuatorContractIsFrozen(t *testing.T) {
	typ := reflect.TypeOf((*Actuator)(nil)).Elem()
	want := map[string]string{
		"Prepare":          "func(context.Context, fault.FaultSpec, provider.Handle) (fault.FaultHandle, error)",
		"Inject":           "func(context.Context, fault.FaultHandle) (episode.ActuationStatus, error)",
		"ObserveActuation": "func(context.Context, fault.FaultHandle) (episode.ActuationStatus, fault.Evidence, error)",
		"ObserveEffect":    "func(context.Context, fault.FaultHandle, fault.ObservationWindow) (episode.EffectStatus, fault.Evidence, error)",
		"Recover":          "func(context.Context, fault.FaultHandle) error",
		"VerifyRecovery":   "func(context.Context, fault.FaultHandle, fault.ObservationWindow) (episode.RecoveryOutcome, fault.Evidence, error)",
	}
	if typ.NumMethod() != len(want) {
		t.Fatalf("Actuator has %d methods, want %d", typ.NumMethod(), len(want))
	}
	for name, sig := range want {
		m, ok := typ.MethodByName(name)
		if !ok || m.Type.String() != sig {
			t.Errorf("%s: got %v, want %s", name, m.Type, sig)
		}
	}
}

// The FaultHandle carries only plain, persistable, non-secret values.
func TestFaultHandleIsPlainData(t *testing.T) {
	typ := reflect.TypeOf(FaultHandle{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		switch f.Type.Kind() {
		case reflect.Func, reflect.Chan, reflect.Interface, reflect.Pointer, reflect.UnsafePointer:
			t.Errorf("FaultHandle.%s is process-local (%s)", f.Name, f.Type)
		}
		if f.Type == reflect.TypeOf(time.Duration(0)) {
			t.Errorf("FaultHandle.%s is a relative duration", f.Name)
		}
	}
}

func validEvidence() Evidence {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	return Evidence{
		Kind:           EvidenceEffect,
		FaultID:        "F-TEST",
		IdempotencyKey: "ep-1/F-TEST",
		ObservedAt:     start.Add(time.Minute),
		Window:         ObservationWindow{Start: start, End: start.Add(time.Minute)},
		Observations:   []Observation{{Signal: "affected_ops", Value: 3, Unit: UnitCount}},
	}
}

func TestEvidenceIsStructuredAndCompact(t *testing.T) {
	if err := validEvidence().Validate(); err != nil {
		t.Fatal(err)
	}

	mutate := map[string]func(*Evidence){
		"unknown kind":             func(e *Evidence) { e.Kind = "NOTES" },
		"missing fault":            func(e *Evidence) { e.FaultID = "" },
		"missing instant":          func(e *Evidence) { e.ObservedAt = time.Time{} },
		"effect without window":    func(e *Evidence) { e.Window = ObservationWindow{} },
		"actuation with window":    func(e *Evidence) { e.Kind = EvidenceActuation },
		"no observations":          func(e *Evidence) { e.Observations = nil },
		"free text signal":         func(e *Evidence) { e.Observations[0].Signal = "the redis got slow at 10:02" },
		"duplicate signal":         func(e *Evidence) { e.Observations = append(e.Observations, e.Observations[0]) },
		"unknown unit":             func(e *Evidence) { e.Observations[0].Unit = "FURLONGS" },
		"non-boolean bool":         func(e *Evidence) { e.Observations[0] = Observation{Signal: "present", Value: 2, Unit: UnitBool} },
		"too many observations":    func(e *Evidence) { e.Observations = manyObservations(MaxObservations + 1) },
		"window with end <= start": func(e *Evidence) { e.Window.End = e.Window.Start },
	}
	for name, m := range mutate {
		e := validEvidence()
		e.Observations = append([]Observation(nil), e.Observations...)
		m(&e)
		if err := e.Validate(); !errors.Is(err, ErrInvalidEvidence) {
			t.Errorf("%s: %v, want ErrInvalidEvidence", name, err)
		}
	}

	// No field of Evidence or Observation can hold free text beyond the
	// pattern-checked identifiers.
	for _, typ := range []reflect.Type{reflect.TypeOf(Evidence{}), reflect.TypeOf(Observation{})} {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if f.Type.Kind() == reflect.Map || f.Type.Kind() == reflect.Interface {
				t.Errorf("%s.%s is an unstructured container", typ.Name(), f.Name)
			}
		}
	}
}

func manyObservations(n int) []Observation {
	out := make([]Observation, n)
	for i := range out {
		out[i] = Observation{Signal: "s" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Value: 1, Unit: UnitCount}
	}

	return out
}

func TestFaultSpecValidation(t *testing.T) {
	good := FaultSpec{
		EpisodeID:      "ep-1",
		FaultID:        "F-TEST",
		IdempotencyKey: IdempotencyKeyFor("ep-1", "F-TEST"),
		Params:         map[string]int64{"latency_ms": 100},
		Deadline:       time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}

	mutate := map[string]func(*FaultSpec){
		"episode":         func(s *FaultSpec) { s.EpisodeID = "" },
		"fault":           func(s *FaultSpec) { s.FaultID = "redis-latency" },
		"key":             func(s *FaultSpec) { s.IdempotencyKey = "" },
		"secret key":      func(s *FaultSpec) { s.IdempotencyKey = "ep-1/token-abc" },
		"secret param":    func(s *FaultSpec) { s.Params = map[string]int64{"password": 1} },
		"relative only":   func(s *FaultSpec) { s.Deadline = time.Time{} },
		"episode secret":  func(s *FaultSpec) { s.EpisodeID = "secret-ep" },
		"episode has url": func(s *FaultSpec) { s.EpisodeID = "http://x" },
	}
	for name, m := range mutate {
		s := good
		m(&s)
		if err := s.Validate(); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("%s: %v, want ErrInvalidSpec", name, err)
		}
	}
}

func TestContractErrorClassesAreDistinct(t *testing.T) {
	sentinels := []error{
		ErrInvalidSpec, ErrInvalidHandle, ErrInvalidWindow, ErrInvalidEvidence,
		ErrProviderMismatch, ErrModeMismatch, ErrNotResolved, ErrIllegalReport,
	}
	for i, a := range sentinels {
		for j, b := range sentinels {
			if (i == j) != errors.Is(a, b) {
				t.Fatalf("errors.Is(%v, %v) = %v", a, b, errors.Is(a, b))
			}
		}
	}
	if errors.Is(ErrInvalidSpec, provider.ErrInvalidRef) || errors.Is(ErrInvalidSpec, episode.ErrIllegalTransition) {
		t.Fatal("contract error matches a foreign class")
	}
}

func TestHandleFromRecordRoundTrip(t *testing.T) {
	h := FaultHandle{
		EpisodeID:      "ep-1",
		FaultID:        "F-TEST",
		IdempotencyKey: IdempotencyKeyFor("ep-1", "F-TEST"),
		ProviderKind:   provider.KindPostgreSQL,
		ProviderRef:    "postgres/orders",
		RecoveryMode:   ControllerReconcile,
		Params:         map[string]int64{"lock_ms": 500},
		Deadline:       time.Date(2026, 1, 1, 0, 0, 30, 0, time.UTC),
	}
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	got := HandleFromRecord(journalRecord(h, "", h.Deadline.Add(-time.Minute), time.Minute))
	if !reflect.DeepEqual(got, h) {
		t.Fatalf("round trip %+v, want %+v", got, h)
	}
}
