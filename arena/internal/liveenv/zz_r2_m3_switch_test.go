package liveenv

// R2 M3: the BRAIN_5S plane is OFF by default. The zero Options value (and
// so NewProduction, which sets no Brain field) never takes the dual-cadence
// read and records no Brain-plane status, even on a session that can take
// it: the runner then sees exactly what it sees on 72427b7. Only
// EnableBrainPlane5s turns it on.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/liveworld"
)

func TestR2BrainPlaneIsOffByDefault(t *testing.T) {
	legacyFake := healthySession()
	legacy, err := dcEnv(t, legacyFake, legacyFake, Options{}).Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}

	fake := healthySession()
	dual := &dcDualSession{fakeSession: fake, brain: dcBrain()}
	env := dcEnv(t, dual, fake, Options{})
	if env.BrainPlane5sEnabled() {
		t.Fatal("the zero Options value enables the Brain plane")
	}
	got, err := env.Collect(context.Background(), window())
	if err != nil {
		t.Fatal(err)
	}
	if len(dual.calls) != 0 {
		t.Fatalf("a default environment took the dual-cadence read: %+v", dual.calls)
	}
	// The one telemetry call is the 72427b7 CollectTelemetry, for the same
	// phases as the legacy session's.
	if !reflect.DeepEqual(fake.telemetryPhases, legacyFake.telemetryPhases) ||
		len(fake.telemetryPhases) != 1 || fake.telemetryPhases[0] != liveworld.EpisodeCaptureFinal {
		t.Fatalf("telemetry phases %v, legacy %v", fake.telemetryPhases, legacyFake.telemetryPhases)
	}
	// Each environment is its own episode with its own image salt.
	got.Kubernetes.ImageSalt = legacy.Kubernetes.ImageSalt
	if !reflect.DeepEqual(got, legacy) {
		t.Fatal("the default environment's collected input differs from the 72427b7 collection")
	}
	if _, _, ok := env.BrainPlane5s(window()); ok {
		t.Fatal("a default environment handed out a Brain plane")
	}
	// "" is what the runner treats as "no Brain plane at all": nothing is
	// archived and no brainview_5s_status is written (the 72427b7 record).
	if s := env.BrainPlane5sStatus(window()); s != "" {
		t.Fatalf("a default environment recorded Brain-plane status %q", s)
	}
	// Negative stays disabled too.
	if dcEnv(t, dual, fake, Options{BrainMetricStep: -time.Second}).BrainPlane5sEnabled() {
		t.Fatal("a negative Brain step enables the plane")
	}
}

func TestR2EnableBrainPlane5sTurnsItOn(t *testing.T) {
	fake := healthySession()
	dual := &dcDualSession{fakeSession: fake, brain: dcBrain()}
	env := dcEnv(t, dual, fake, Options{})
	env.EnableBrainPlane5s()
	if !env.BrainPlane5sEnabled() {
		t.Fatal("EnableBrainPlane5s did not enable the plane")
	}
	if _, err := env.Collect(context.Background(), window()); err != nil {
		t.Fatal(err)
	}
	want := []dcCall{{liveworld.EpisodeCaptureFinal, 15 * time.Second, BrainMetricStep, DefaultBrainMetricPreroll}}
	if !reflect.DeepEqual(dual.calls, want) {
		t.Fatalf("dual-cadence calls %+v, want %+v", dual.calls, want)
	}
	if _, _, ok := env.BrainPlane5s(window()); !ok {
		t.Fatal("an enabled environment has no Brain plane")
	}
	// An explicit positive step is kept.
	e2 := dcEnv(t, dual, fake, Options{BrainMetricStep: 3 * time.Second})
	e2.EnableBrainPlane5s()
	if e2.brainStep() != 3*time.Second {
		t.Fatalf("EnableBrainPlane5s replaced an explicit step: %v", e2.brainStep())
	}
}

// NewProduction must set no Brain-plane option: the production environment
// is OFF until arena-gate calls EnableBrainPlane5s.
func TestR2NewProductionSetsNoBrainPlaneOption(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "production.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		fn, ok := n.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "NewProduction" {
			return true
		}
		ast.Inspect(fn, func(m ast.Node) bool {
			if sel, ok := m.(*ast.SelectorExpr); ok && sel.Sel.Name == "EnableBrainPlane5s" {
				t.Fatal("NewProduction enables the Brain plane")
			}
			lit, ok := m.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := lit.Type.(*ast.Ident); ok && id.Name == "Options" {
				found = true
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && strings.HasPrefix(k.Name, "Brain") {
							t.Fatalf("NewProduction sets %s", k.Name)
						}
					}
				}
			}
			return true
		})
		return false
	})
	if !found {
		t.Fatal("NewProduction builds no Options literal")
	}
}
