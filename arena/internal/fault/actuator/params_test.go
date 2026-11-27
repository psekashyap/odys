package actuator

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
)

// R11 (Day 8 C7, DIAGNOSTIC/UNQUALIFIED): the early parameter check is the
// registry's own Definition and the same checkParams Prepare runs.

func allRegistrations() []Registration {
	return append(Registrations(), UnverifiedRegistrations()...)
}

func TestR11DefinitionForIsTheRegisteredDefinition(t *testing.T) {
	for _, r := range allRegistrations() {
		d, ok := DefinitionFor(r.Definition.ID)
		if !ok || !reflect.DeepEqual(d, r.Definition) {
			t.Errorf("%s: DefinitionFor differs from the registration", r.Definition.ID)
		}
	}
	d, ok := DefinitionFor(ActuatorErrorRate)
	if !ok || d.Requirements.Params["error_ppm"] != (ParamBound{Min: 1, Max: 1000000}) || len(d.Requirements.Params) != 1 {
		t.Fatalf("F-ERROR-RATE schema %+v", d.Requirements.Params)
	}
	if _, ok := DefinitionFor("F-NO-SUCH"); ok {
		t.Fatal("unknown actuator resolved")
	}
}

// Every registration is the shared impl over its own Definition, so
// ValidateParams (newImpl(def).checkParams) is exactly what its Prepare runs.
func TestR11EveryRegistrationIsTheSharedImplOverItsDefinition(t *testing.T) {
	for _, r := range allRegistrations() {
		a, ok := r.New(Env{}).(*impl)
		if !ok || !reflect.DeepEqual(a.def, r.Definition) {
			t.Errorf("%s: registration is not the shared impl over its Definition; ValidateParams could drift from Prepare", r.Definition.ID)
		}
	}
}

func TestR11ValidateParamsFErrorRateBoundaries(t *testing.T) {
	cases := []struct {
		name string
		p    map[string]int64
		ok   bool
	}{
		{"valid_min_1", map[string]int64{"error_ppm": 1}, true},
		{"valid_max_1000000", map[string]int64{"error_ppm": 1000000}, true},
		{"valid_50000", map[string]int64{"error_ppm": 50000}, true},
		{"zero", map[string]int64{"error_ppm": 0}, false},
		{"negative", map[string]int64{"error_ppm": -1}, false},
		{"above_max", map[string]int64{"error_ppm": 1000001}, false},
		{"int64_max", map[string]int64{"error_ppm": math.MaxInt64}, false},
		{"int64_min", map[string]int64{"error_ppm": math.MinInt64}, false},
		{"missing_empty", map[string]int64{}, false},
		{"missing_nil", nil, false},
		{"unknown_extra", map[string]int64{"error_ppm": 50000, "extra_knob": 1}, false},
		{"other_actuators_param", map[string]int64{"latency_ms": 200}, false},
		{"bad_name", map[string]int64{"error_ppm": 50000, "Error-PPM": 1}, false},
	}
	for _, c := range cases {
		err := ValidateParams(ActuatorErrorRate, c.p)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok=%v", c.name, err, c.ok)
		}
	}
	if err := ValidateParams("F-NO-SUCH", map[string]int64{"error_ppm": 1}); err == nil {
		t.Fatal("unknown actuator accepted")
	}
	if err := ValidateParams("", map[string]int64{"error_ppm": 1}); err == nil {
		t.Fatal("empty actuator id accepted")
	}
}

// For every registered actuator and a boundary table derived from its own
// declared bounds, ValidateParams accepts exactly what Prepare accepts and
// Prepare keeps refusing the rest with ErrInvalidSpec (defence in depth).
func TestR11ValidateParamsAgreesWithPrepare(t *testing.T) {
	for _, r := range allRegistrations() {
		r := r
		t.Run(r.Definition.ID, func(t *testing.T) {
			ph := newFakeHandle(t, r)
			act := r.New(Env{Resolver: ph.f, Now: ph.now})
			base := defaultParams(r.Definition)
			table := []map[string]int64{base, nil, {}}
			extra := clone(base)
			extra["extra_knob"] = 1
			table = append(table, extra)
			for n, b := range r.Definition.Requirements.Params {
				for _, v := range []int64{b.Min - 1, b.Min, b.Max, b.Max + 1, math.MaxInt64, math.MinInt64} {
					p := clone(base)
					p[n] = v
					table = append(table, p)
				}
				miss := clone(base)
				delete(miss, n)
				table = append(table, miss)
			}
			for i, p := range table {
				spec := fault.FaultSpec{EpisodeID: "ep-1", FaultID: r.Definition.ID, IdempotencyKey: fault.IdempotencyKeyFor("ep-1", r.Definition.ID),
					Params: p, Deadline: ph.now().Add(time.Minute)}
				_, perr := act.Prepare(context.Background(), spec, ph.h)
				verr := ValidateParams(r.Definition.ID, p)
				if (perr == nil) != (verr == nil) {
					t.Errorf("case %d %v: Prepare=%v ValidateParams=%v", i, p, perr, verr)
				}
				if verr != nil && !errors.Is(perr, fault.ErrInvalidSpec) {
					t.Errorf("case %d %v: Prepare must still refuse with ErrInvalidSpec, got %v", i, p, perr)
				}
			}
		})
	}
}
