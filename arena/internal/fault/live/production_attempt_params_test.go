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

// R11b (Day 9 A2; H27 audit §D.4 row 8): on the production Gate-A path a
// missing parameter must never silently become the live default (for
// F-ERROR-RATE, 500000 ppm). Offline, simulated cluster only.

const r11bAttempt = "gatea-" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestR11bProductionAttemptMissingParamRefusedBeforeMutation(t *testing.T) {
	for _, params := range []map[string]map[string]int64{nil, {}, {actuator.ActuatorErrorRate: {}}} {
		w := dynWorld(true)
		w.cfg.QualificationAttemptID = r11bAttempt
		// The production attempt path qualifies one exact actuator; an
		// F-BAD-DEPLOY entry would additionally need the DEF-010 binding.
		w.cfg.Qualify = map[string]provider.Ref{actuator.ActuatorErrorRate: refCtl}
		w.cfg.Params = params
		if got := w.cfg.QualificationParams(actuator.ActuatorErrorRate); len(got) != 0 {
			t.Fatalf("%v: production attempt params filled from defaults: %v", params, got)
		}
		rep, err := RunQualification(context.Background(), actuator.ActuatorErrorRate, w.resolver())
		if err == nil || rep.Passed {
			t.Fatalf("%v: missing error_ppm accepted", params)
		}
		if !strings.Contains(err.Error(), "before any mutation") || !strings.Contains(err.Error(), `missing param "error_ppm"`) {
			t.Fatalf("%v: refusal is not the early missing-param one: %v", params, err)
		}
		if len(rep.Steps) != 0 || envSetCalls(w) != 0 || len(mutatingCalls(w)) != 0 {
			t.Fatalf("%v: something ran or mutated before the refusal: steps=%v env=%d calls=%v", params, rep.Steps, envSetCalls(w), mutatingCalls(w))
		}
		if err := w.cfg.ValidateQualificationParams(); err == nil {
			t.Fatalf("%v: pre-flight accepted a production attempt without params", params)
		}
	}
}

func TestR11bProductionAttemptRunsExactlyTheConfiguredParams(t *testing.T) {
	w := dynWorld(true)
	w.cfg.QualificationAttemptID = r11bAttempt
	w.cfg.Qualify = map[string]provider.Ref{actuator.ActuatorErrorRate: refCtl}
	w.cfg.Params = map[string]map[string]int64{actuator.ActuatorErrorRate: {"error_ppm": 50000}}
	env, err := w.resolver().QualificationEnv(actuator.ActuatorErrorRate, fault.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(env.Params, map[string]int64{"error_ppm": 50000}) || env.EpisodeID != r11bAttempt {
		t.Fatalf("env params %v episode %q", env.Params, env.EpisodeID)
	}
	rep, err := RunQualification(context.Background(), actuator.ActuatorErrorRate, w.resolver())
	if err != nil || !rep.Passed {
		t.Fatalf("explicit params did not qualify on the simulated cluster: %v", err)
	}

	// A two-parameter actuator with one parameter configured is refused too.
	w = newWorld()
	w.cfg.QualificationAttemptID = r11bAttempt
	w.cfg.Qualify = map[string]provider.Ref{actuator.ActuatorPostgresLock: refPG}
	w.cfg.Params = map[string]map[string]int64{actuator.ActuatorPostgresLock: {"hold_ms": 120000}}
	if err := w.cfg.ValidateQualificationParams(); err == nil || !strings.Contains(err.Error(), `missing param "lock_rows"`) {
		t.Fatalf("partial F4 params accepted: %v", err)
	}
}

// The legacy operator path (no attempt identity) is unchanged and still
// fills defaults. Recorded as residual, never used by the Day 9 Gate-A path.
func TestR11bLegacyPathStillDefaults(t *testing.T) {
	w := newWorld()
	if got := w.cfg.QualificationParams(actuator.ActuatorErrorRate); got["error_ppm"] != 500000 {
		t.Fatalf("legacy default changed: %v", got)
	}
}
