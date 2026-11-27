package live

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// R11 (Day 8 C7, DIAGNOSTIC/UNQUALIFIED): early parameter refusal.

func TestR11QualificationParamsIsWhatTheHarnessRunsWith(t *testing.T) {
	w := newWorld()
	w.cfg.Params = map[string]map[string]int64{actuator.ActuatorErrorRate: {"error_ppm": 50000}}
	r := w.resolver()
	for _, id := range allActuators {
		env, err := r.QualificationEnv(id, fault.NewRegistry())
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(env.Params, w.cfg.QualificationParams(id)) {
			t.Errorf("%s: env params %v != QualificationParams %v", id, env.Params, w.cfg.QualificationParams(id))
		}
	}
	if got := w.cfg.QualificationParams(actuator.ActuatorErrorRate)["error_ppm"]; got != 50000 {
		t.Fatalf("override not applied: %d", got)
	}
}

func TestR11ValidateQualificationParams(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]map[string]int64
		extra  map[string]provider.Ref
		ok     bool
	}{
		{"defaults_only", nil, nil, true},
		{"ferr_valid_1", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 1}}, nil, true},
		{"ferr_valid_1000000", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 1000000}}, nil, true},
		{"ferr_valid_50000", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 50000}}, nil, true},
		{"ferr_zero", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 0}}, nil, false},
		{"ferr_negative", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": -1}}, nil, false},
		{"ferr_above_max", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 1000001}}, nil, false},
		{"ferr_unknown_extra", map[string]map[string]int64{"F-ERROR-RATE": {"error_ppm": 50000, "extra_knob": 1}}, nil, false},
		{"ferr_other_actuators_param", map[string]map[string]int64{"F-ERROR-RATE": {"latency_ms": 200}}, nil, false},
		{"params_for_unqualified_actuator", map[string]map[string]int64{"F-MINIO-LATENCY": {"latency_ms": 200}}, nil, false},
		{"params_for_unknown_actuator", map[string]map[string]int64{"F-NO-SUCH": {"error_ppm": 1}}, nil, false},
		{"qualify_unknown_actuator", nil, map[string]provider.Ref{"F-NO-SUCH": refCtl}, false},
		{"ferr_on_a_redis_target_kind_mismatch", nil, map[string]provider.Ref{"F-ERROR-RATE": refRedis}, false},
	}
	for _, c := range cases {
		cfg := newWorld().cfg
		cfg.Params = c.params
		for id, ref := range c.extra {
			cfg.Qualify[id] = ref
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("%s: structural Validate must stay unchanged and accept it: %v", c.name, err)
		}
		if err := cfg.ValidateQualificationParams(); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func mutatingCalls(w *world) []string {
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	var out []string
	for _, c := range w.k.calls {
		switch c[0] {
		case "set", "annotate", "label", "patch", "delete", "exec", "apply", "create", "scale", "rollout", "replace", "edit":
			out = append(out, strings.Join(c, " "))
		}
	}

	return out
}

// Before R11 an out-of-range parameter on an opted-in runtime-control target
// first enabled ARENA_RUNTIME_CONTROL on the workload (a mutation), then failed
// in Prepare and restored it. Now nothing is touched.
func TestR11OutOfRangeParamsRefusedBeforeRuntimeControlSetup(t *testing.T) {
	for _, bad := range []map[string]int64{{"error_ppm": 1000001}, {"error_ppm": 0}, {"error_ppm": 50000, "extra_knob": 1}} {
		w := dynWorld(true)
		w.cfg.Params = map[string]map[string]int64{actuator.ActuatorErrorRate: bad}
		rep, err := RunQualification(context.Background(), actuator.ActuatorErrorRate, w.resolver())
		if err == nil || rep.Passed {
			t.Fatalf("%v: accepted", bad)
		}
		if !strings.Contains(err.Error(), "before any mutation") {
			t.Errorf("%v: refusal is not the early one: %v", bad, err)
		}
		if len(rep.Steps) != 0 {
			t.Errorf("%v: steps ran: %+v", bad, rep.Steps)
		}
		if n := envSetCalls(w); n != 0 {
			t.Errorf("%v: workload env mutated %d times before the refusal", bad, n)
		}
		if m := mutatingCalls(w); len(m) != 0 {
			t.Errorf("%v: mutating kubectl calls before the refusal: %v", bad, m)
		}
	}
}

// Control: a valid configuration still qualifies through the same path.
func TestR11ValidParamsStillQualify(t *testing.T) {
	w := dynWorld(true)
	rep, err := RunQualification(context.Background(), actuator.ActuatorErrorRate, w.resolver())
	if err != nil || !rep.Passed {
		t.Fatalf("%v %+v", err, rep)
	}
}
