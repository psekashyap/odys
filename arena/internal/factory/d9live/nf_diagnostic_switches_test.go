package d9live_test

import (
	"context"
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Review M1: the nine-family DIAGNOSTIC switches never reach a scientific
// command: d9live refuses to build while either is set.
func TestNFScientificBuildRefusesDiagnosticSwitches(t *testing.T) {
	if d9live.DiagnosticSwitches[0] != liveworld.EnvDiagnosticMinIOImage || d9live.DiagnosticSwitches[1] != live.EnvEpisodePGRoute {
		t.Fatalf("switch names drifted: %v", d9live.DiagnosticSwitches)
	}
	for _, k := range d9live.DiagnosticSwitches {
		t.Run(k, func(t *testing.T) {
			f := d9livetest.New(t)
			inv := f.Invocation(d9live.ScopeCheck)
			inv.Getenv = func(name string) string {
				if name == k {
					return "set"
				}
				return ""
			}
			b, err := d9live.Build(context.Background(), inv)
			if !errors.Is(err, d9live.ErrRefused) {
				t.Fatalf("not refused: %v", err)
			}
			checkStatus(t, b, "diagnostic_switches", "REFUSED")
		})
	}
	// Unset: the positive control still builds.
	f := d9livetest.New(t)
	inv := f.Invocation(d9live.ScopeCheck)
	inv.Getenv = func(string) string { return "" }
	if _, err := d9live.Build(context.Background(), inv); err != nil {
		t.Fatalf("clean environment refused: %v", err)
	}
}
