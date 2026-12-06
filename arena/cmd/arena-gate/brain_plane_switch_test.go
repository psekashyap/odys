package main

// R2 M3: ARENA_BRAIN_PLANE_5S is the explicit BRAIN_5S control. Unset, empty
// or "off" is OFF (the 72427b7 run, byte for byte on stdout too); "on" is
// ON; anything else refuses before any cluster call.

import (
	"bytes"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

func TestR2BrainPlane5sControlParse(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		on, err bool
	}{
		{"", false, false}, {"off", false, false}, {"on", true, false},
		{"ON", false, true}, {"true", false, true}, {"1", false, true}, {" on", false, true}, {"off ", false, true}, {"5s", false, true},
	} {
		on, err := brainPlane5sRequested(func(k string) string {
			if k == EnvBrainPlane5s {
				return tc.raw
			}
			return ""
		})
		if on != tc.on || (err != nil) != tc.err {
			t.Fatalf("%q: on=%v err=%v", tc.raw, on, err)
		}
	}
}

type r2FakeBrainEnv struct{ enabled bool }

func (e *r2FakeBrainEnv) EnableBrainPlane5s()       { e.enabled = true }
func (e *r2FakeBrainEnv) BrainPlane5sEnabled() bool { return e.enabled }

func TestR2ApplyBrainPlane5sPrintsOnlyWhenOn(t *testing.T) {
	var out bytes.Buffer
	off := &r2FakeBrainEnv{}
	applyBrainPlane5s(false, off, &out)
	if off.enabled || out.Len() != 0 {
		t.Fatalf("OFF enabled=%v stdout=%q: OFF must neither enable nor print", off.enabled, out.String())
	}
	on := &r2FakeBrainEnv{}
	applyBrainPlane5s(true, on, &out)
	if !on.enabled || out.String() != "brain_plane_5s\tENABLED\tARENA_BRAIN_PLANE_5S=on\tenabled=true\n" {
		t.Fatalf("ON enabled=%v stdout=%q", on.enabled, out.String())
	}
}

// An invalid value refuses factory-run before kubectl is called; unset,
// empty, off and on all pass the control and reach the same read-only
// cluster refusal with identical stdout (the ON line is printed only after
// the production environment exists, which this offline run never reaches).
func TestR2FactoryRunBrainPlane5sControl(t *testing.T) {
	cfg := factoryWorldConfig()
	for _, bad := range []string{"yes", "ON", "on\n"} {
		d, k, _ := factoryRunDeps(t, cfg, map[string]string{EnvBrainPlane5s: bad})
		code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-f-3", "7", actuator.ActuatorPodCrash)
		if code != exitUsage || !strings.Contains(errOut, EnvBrainPlane5s) || len(k.calls) != 0 ||
			!strings.HasPrefix(errOut, "arena-gate: factory-run refused: ") {
			t.Fatalf("%q: exit=%d stdout=%q stderr=%q kubectl=%v", bad, code, out, errOut, k.calls)
		}
	}
	var first string
	for i, env := range []map[string]string{nil, {EnvBrainPlane5s: ""}, {EnvBrainPlane5s: "off"}, {EnvBrainPlane5s: "on"}} {
		v := env[EnvBrainPlane5s]
		d, k, _ := factoryRunDeps(t, cfg, env)
		k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
		code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-f-3", "7", actuator.ActuatorPodCrash)
		if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") || strings.Contains(errOut, EnvBrainPlane5s) {
			t.Fatalf("%q: exit=%d stderr=%q", v, code, errOut)
		}
		if i == 0 {
			first = out
		} else if out != first {
			t.Fatalf("%q: stdout differs from the unset run:\n%s\n---\n%s", v, out, first)
		}
	}
}
