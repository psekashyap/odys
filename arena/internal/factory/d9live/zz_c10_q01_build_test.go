package d9live_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// C10 Q01: a pinned, PREREGISTERED record bound to the run's campaign and
// cluster reaches the controller; an UNSIGNED, unbound or drifted record
// refuses the build.
func TestC10Q01ToleranceRecordReachesTheController(t *testing.T) {
	record := func(f *d9livetest.Fixture, edit func(*q01.Tolerances)) d9live.FileRef {
		tol := q01.Tolerances{Schema: q01.TolerancesSchemaV1, Contract: q01.ContractV1, Status: q01.StatusPreregistered, PreregisteredBy: "Test Operator",
			PreregisteredAt: "2026-10-23T00:00:00Z", CampaignID: f.Pilot.Authority.CampaignID, ClusterUID: f.Cfg.Environment.ClusterUID,
			BaselineReference: q01.BaselineReferenceEpisodeInternalV1, Telemetry: q01.TelemetryTolerances{MinSamples: 4, MaxGapSeconds: 15},
			Timing: q01.TimingTolerances{MinBaselineSeconds: 120, MinPreInjectionSeconds: 60, PreInjectionSeconds: 180, MinEffectSeconds: 20,
				MinRecoverySeconds: 20, MaxClockSkewSeconds: 1, MinGateAGapSeconds: 120},
			Baseline: q01.BaselineTolerances{MinRequestsPerSec: 0.5}, PreInjection: q01.Stationarity{QueueDepthFactor: 2}, PostRecovery: q01.Stationarity{QueueDepthFactor: 2},
			Families: map[string]q01.FamilyThresholds{"F-SERVICE-LATENCY": {EffectWindow: q01.Window{From: q01.AnchorApplied, To: q01.AnchorCleared},
				Effect: []q01.Criterion{{Metric: q01.MetricTargetP95DeltaS, Op: q01.OpAtLeast, Value: 0.24}}}}}
		if edit != nil {
			edit(&tol)
		}
		raw, _ := json.Marshal(tol)
		p := filepath.Join(f.Dir, "q01-tolerances.json")
		if err := os.WriteFile(p, raw, 0o444); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(raw)
		return d9live.FileRef{Path: p, SHA256: hex.EncodeToString(s[:])}
	}
	build := func(f *d9livetest.Fixture) (*d9live.Built, error) {
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(string) string { return "" }
		return d9live.Build(context.Background(), inv)
	}
	f := d9livetest.New(t)
	ref := record(f, nil)
	f.Cfg.QuiescenceTolerances, f.Cfg.Stage.ExportProm = &ref, true
	b, err := build(f)
	if err != nil {
		t.Fatalf("a valid record was refused: %v", err)
	}
	checkStatus(t, b, "q01_tolerances", "PASS")
	if q := b.Controller.Cfg.D9.QuiescenceTolerances; q == nil || q.PreRegistrationSHA256 != ref.SHA256 || q.Record.CampaignID != f.Pilot.Authority.CampaignID {
		t.Fatalf("controller record %+v", q)
	}
	// C12: a pinned v2 record (recovery observation rule) reaches the
	// controller with its contract; a v2 record without the rule, or a v1
	// record carrying it, refuses.
	v2 := func(x *q01.Tolerances) {
		x.Schema, x.Contract = q01.TolerancesSchemaV2, q01.ContractV2
		x.RecoveryObservation = &q01.RecoveryObservation{StartOffsetSeconds: 20}
	}
	fv2 := d9livetest.New(t)
	rv2 := record(fv2, v2)
	fv2.Cfg.QuiescenceTolerances, fv2.Cfg.Stage.ExportProm = &rv2, true
	if b2, err := build(fv2); err != nil {
		t.Fatalf("a valid v2 record was refused: %v", err)
	} else if q := b2.Controller.Cfg.D9.QuiescenceTolerances; q == nil || q.Record.Contract != q01.ContractV2 || q.Record.RecoveryObservation == nil {
		t.Fatalf("v2 controller record %+v", q)
	} else {
		checkStatus(t, b2, "q01_tolerances", "PASS")
	}
	for name, edit := range map[string]func(*q01.Tolerances){
		"v2 without the rule": func(x *q01.Tolerances) { v2(x); x.RecoveryObservation = nil },
		"v1 with the rule":    func(x *q01.Tolerances) { v2(x); x.Schema, x.Contract = q01.TolerancesSchemaV1, q01.ContractV1 },
		"unsigned":            func(x *q01.Tolerances) { x.Status = "UNSIGNED_PROPOSAL" },
		"other campaign":      func(x *q01.Tolerances) { x.CampaignID = "another" },
		"other cluster":       func(x *q01.Tolerances) { x.ClusterUID = "00000000-0000-0000-0000-000000000000" },
	} {
		g := d9livetest.New(t)
		r := record(g, edit)
		g.Cfg.QuiescenceTolerances, g.Cfg.Stage.ExportProm = &r, true
		b, err := build(g)
		if !errors.Is(err, d9live.ErrRefused) {
			t.Fatalf("%s: accepted", name)
		}
		checkStatus(t, b, "q01_tolerances", "REFUSED")
	}
	// The pinned bytes must not drift.
	h := d9livetest.New(t)
	r := record(h, nil)
	r.SHA256 = ref.SHA256[:63] + "0"
	if r.SHA256 == ref.SHA256 {
		r.SHA256 = ref.SHA256[:63] + "1"
	}
	h.Cfg.QuiescenceTolerances, h.Cfg.Stage.ExportProm = &r, true
	if _, err := build(h); !errors.Is(err, d9live.ErrRefused) {
		t.Fatal("a drifted record was accepted")
	}
}
