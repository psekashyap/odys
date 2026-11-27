package productionrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Day 9 A1, H27 receipt-handling regression (audit section B, matrix #1).
// All cases use the original R4 canonical credentials (testdata/r4).

func totalRuns(h *harness) int {
	n := 0
	for _, v := range h.sim.Runs {
		n += v
	}
	return n
}

// firstFaultSlot is the first runnable CONTROLLED_FAULT slot of epoch 1.
func firstFaultSlot(t *testing.T, h *harness) production.Slot {
	t.Helper()
	sched, err := production.Derive(production.DeriveInput{Sealed: h.s, Runtime: h.auth.Runtime, Params: h.params, Epoch: 1, Judge: fakeJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sched.Slots {
		if s.Fault != nil && s.Runnable() {
			return s
		}
	}
	t.Fatal("no fault slot in epoch 1")
	return production.Slot{}
}

func compactFile(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(path, 0o600)
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// projectionOnlyStore replaces every credential with its compact JSON
// projection: exactly the R4 receipt directory that caused H27.
func projectionOnlyStore(t *testing.T, h *harness) {
	t.Helper()
	for _, f := range h.params.Params.Families {
		compactFile(t, filepath.Join(h.recDir, f.ActuatorID+".json"))
	}
}

// repin re-authorizes mutated credential bytes (canonical pin, projection
// pin and sealed parameters), so the refusal must come from the canonical
// binding checks, not from a raw hash mismatch.
func repin(t *testing.T, h *harness, id string, raw []byte) {
	t.Helper()
	p := filepath.Join(h.recDir, id+".json")
	_ = os.Chmod(p, 0o600)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	h.auth.QualificationReceipts[id] = hx2(raw)
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatal(err)
	}
	h.auth.GateAReceipts[id] = hx2(compact.Bytes())
	for i := range h.params.Params.Families {
		if h.params.Params.Families[i].ActuatorID == id {
			h.params.Params.Families[i].ReceiptSHA256 = h.auth.GateAReceipts[id]
		}
	}
	praw, _ := json.Marshal(h.params.Params)
	params, err := production.DecodeSealedParameters(praw, h.s)
	if err != nil {
		t.Fatal(err)
	}
	h.params = &params
	h.auth.SealedParametersSHA256 = params.SHA256
	h.raw, _ = json.Marshal(h.auth)
	h.sha = hx2(h.raw)
}

// assertDetectedThenF01 runs a CONTROLLED_FAULT authorization over a bad
// credential store and requires (1) the run-start audit to record the
// rejection before any slot (GATE_A_CREDENTIAL_AUDIT, state and watchdog),
// and (2) F01 (PAUSE) at the first fault slot's PREFLIGHT: the gate
// (runner) never invoked for it and the slot not consumed.
func assertDetectedThenF01(t *testing.T, h *harness, cfg func(*Config), wantDetail string) {
	t.Helper()
	first := firstFaultSlot(t, h)
	_, err := h.run(48, cfg)
	if !errors.Is(err, ErrStopped) {
		t.Fatalf("not stopped: %v", err)
	}
	st := h.state()
	s := lastStop(st)
	if s.Rule != "F01" || s.Class != ClassPause || s.Phase != "PREFLIGHT" || s.Sequence != first.Sequence || !strings.Contains(s.Detail, wantDetail) {
		t.Fatalf("stop %+v, want F01 PREFLIGHT at P%06d %q", s, first.Sequence, wantDetail)
	}
	g := st.Gen(first.Sequence)
	if h.sim.Runs[first.Sequence] != 0 || g == nil || g.Closed || phaseOrder[g.Phase] >= phaseOrder[PhaseStarted] || st.NextSequence() != first.Sequence {
		t.Fatalf("fault slot consumed or gate invoked: runs=%d gen=%+v next=%d", h.sim.Runs[first.Sequence], g, st.NextSequence())
	}
	if len(st.CredentialsRejected) == 0 {
		t.Fatal("the run-start audit did not record the rejected credential store")
	}
	_, l, _ := Status(h.root, ModeDryRun)
	audit, selected := -1, -1
	for i, e := range l.Entries() {
		if e.Kind == KindCredentialAudit && audit < 0 {
			audit = i
		}
		if e.Kind == KindSlotSelected && selected < 0 {
			selected = i
		}
	}
	if audit < 0 || (selected >= 0 && audit > selected) {
		t.Fatalf("audit record at %d, first SLOT_SELECTED at %d: not detected before the first slot", audit, selected)
	}
	rep := Watch(context.Background(), WatchConfig{Root: h.root, Mode: ModeDryRun}, WatchDeps{Processes: func() ([]Proc, error) { return nil, nil }}, func(campaignrun.LockInfo) bool { return false })
	if !strings.Contains(strings.Join(rep.Alerts, "\n"), "GATE_A_CREDENTIALS_REJECTED") {
		t.Fatalf("watchdog does not alert on the rejected store: %v", rep.Alerts)
	}
}

// Projection-only receipt store under a CONTROLLED_FAULT authorization
// (the R4 H27 state): detected and recorded before the first slot (it hid
// behind P000001/P000002 in R4), then F01 at the fault slot's PREFLIGHT, the
// gate never invoked, the slot not consumed.
func TestDay9A1H27ProjectionOnlyStoreDetectedAndRefused(t *testing.T) {
	h, cfg := r4Harness(t)
	projectionOnlyStore(t, h)
	assertDetectedThenF01(t, h, cfg, "absent or not the authorized")
}

// The per-slot PREFLIGHT check still guards a store that turns
// projection-only after the run started: F01 at PREFLIGHT of the fault
// slot, runner never invoked for it, slot not consumed.
func TestDay9A1H27ProjectionStoreMidRunStopsAtSlotPreflight(t *testing.T) {
	h, cfg := r4Harness(t)
	first := firstFaultSlot(t, h)
	if first.Sequence == 1 {
		t.Fatal("fixture: the first fault slot has no earlier HEALTHY slot")
	}
	// OnRun runs on the runner goroutine: no t.Fatal there.
	swap := func() {
		for _, f := range h.params.Params.Families {
			p := filepath.Join(h.recDir, f.ActuatorID+".json")
			raw, err := os.ReadFile(p)
			var b bytes.Buffer
			if err == nil {
				err = json.Compact(&b, raw)
			}
			if err == nil {
				err = os.WriteFile(p, b.Bytes(), 0o600)
			}
			if err != nil {
				t.Errorf("swap %s: %v", p, err)
			}
		}
	}
	for seq := int64(1); seq < first.Sequence; seq++ {
		h.sim.Outcomes[seq] = SimOutcome{OnRun: swap}
	}
	_, err := h.run(48, cfg)
	st := h.state()
	s := lastStop(st)
	if !errors.Is(err, ErrStopped) || s.Rule != "F01" || s.Phase != "PREFLIGHT" || s.Sequence != first.Sequence {
		t.Fatalf("stop %v %+v, want F01 PREFLIGHT at P%06d", err, s, first.Sequence)
	}
	g := st.Gen(first.Sequence)
	if h.sim.Runs[first.Sequence] != 0 || g == nil || g.Closed || phaseOrder[g.Phase] >= phaseOrder[PhaseStarted] || st.NextSequence() != first.Sequence {
		t.Fatalf("fault slot consumed: runs=%d gen=%+v next=%d", h.sim.Runs[first.Sequence], g, st.NextSequence())
	}
}

// A canonical pin equal to the projection pin conflates the two and is
// refused by the authorization (and independently by the preflight).
func TestDay9A1H27CanonicalPinEqualToProjectionPinRefused(t *testing.T) {
	h, cfg := r4Harness(t)
	first := firstFaultSlot(t, h)
	id := first.Fault.ActuatorID
	h.auth.QualificationReceipts[id] = h.auth.GateAReceipts[id]
	h.raw, _ = json.Marshal(h.auth)
	h.sha = hx2(h.raw)
	if err := h.controller(cfg).checkReceipt(first.Sequence, first, h.auth); err == nil {
		t.Fatal("preflight accepted a canonical pin equal to the projection pin")
	}
	_, err := h.run(48, cfg)
	if !errors.Is(err, ErrAuthorization) || !strings.Contains(err.Error(), "distinct canonical") {
		t.Fatalf("authorization accepted conflated pins: %v", err)
	}
	if totalRuns(h) != 0 || h.state().NextSequence() != 1 {
		t.Fatal("slot ran under conflated pins")
	}
}

// A credential bound to another build, revision, cluster UID or a dirty
// (vcs_modified) build, or a controller whose measured gate differs, is a
// stale or incorrectly bound qualification: refused before any slot.
func TestDay9A1H27StaleOrMisboundQualificationRefused(t *testing.T) {
	const otherUID = "00000000-0000-4000-8000-000000000000"
	receiptCases := map[string]func([]byte) []byte{
		"other-build": func(r []byte) []byte {
			return bytes.Replace(r, []byte(r4GateBuild.ExecutableSHA256), []byte(strings.Repeat("0", 64)), 1)
		},
		"other-revision": func(r []byte) []byte {
			return bytes.Replace(r, []byte(r4GateBuild.VCSRevision), []byte(strings.Repeat("0", 40)), 1)
		},
		"other-cluster-uid": func(r []byte) []byte {
			return bytes.Replace(r, []byte("5e5e0006-0000-4000-8000-5e5e00000006"), []byte(otherUID), 1)
		},
		"vcs-modified": func(r []byte) []byte {
			return bytes.Replace(r, []byte(`"vcs_modified": false`), []byte(`"vcs_modified": true`), 1)
		},
	}
	for name, mutate := range receiptCases {
		t.Run("receipt-"+name, func(t *testing.T) {
			h, cfg := r4Harness(t)
			id := firstFaultSlot(t, h).Fault.ActuatorID
			raw, err := os.ReadFile(filepath.Join(h.recDir, id+".json"))
			if err != nil {
				t.Fatal(err)
			}
			mut := mutate(raw)
			if bytes.Equal(mut, raw) {
				t.Fatalf("fixture: mutation %s did not change the credential", name)
			}
			repin(t, h, id, mut)
			assertDetectedThenF01(t, h, cfg, "credential admission refused")
		})
	}
}

// A7-F5: the measured arena-gate is bound to the authorization for every
// slot, HEALTHY included: another executable, a vcs_modified build or
// another revision stops the run with H22 at RUN_PREFLIGHT before any slot.
func TestDay9A1MeasuredGateBindingIsModeIndependent(t *testing.T) {
	cases := map[string]func(*Config){
		"other-executable": func(c *Config) { c.GateBuild.ExecutableSHA256 = strings.Repeat("c", 64) },
		"vcs-modified":     func(c *Config) { c.GateBuild.VCSModified = true },
		"other-revision":   func(c *Config) { c.GateBuild.VCSRevision = strings.Repeat("c", 40) },
		"unmeasured":       func(c *Config) { c.GateBuild = qualification.BuildIdentity{} },
	}
	for name, mutate := range cases {
		for _, mode := range []string{"healthy-only", "all-modes"} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				h := fullHarness(t)
				if mode == "healthy-only" {
					h = newHarness(t, []factory.EpisodeMode{factory.EpisodeModeHealthy}, nil, production.SlotPolicySkipRecorded)
				}
				_, err := h.run(4, mutate)
				st := h.state()
				s := lastStop(st)
				if !errors.Is(err, ErrStopped) || s.Rule != "H22" || s.Phase != "RUN_PREFLIGHT" || !st.Aborted {
					t.Fatalf("measured gate %s accepted: %v %+v", name, err, s)
				}
				if totalRuns(h) != 0 || st.NextSequence() != 1 || len(st.Gens) != 0 {
					t.Fatalf("slot ran with an unauthorized measured gate: runs=%d next=%d", totalRuns(h), st.NextSequence())
				}
			})
		}
	}
}

// A missing credential (file absent, or no receipt directory) under a
// CONTROLLED_FAULT authorization is refused before any slot.
func TestDay9A1H27MissingReceiptUnderControlledFaultRefused(t *testing.T) {
	t.Run("file-absent", func(t *testing.T) {
		h, cfg := r4Harness(t)
		id := firstFaultSlot(t, h).Fault.ActuatorID
		if err := os.Remove(filepath.Join(h.recDir, id+".json")); err != nil {
			t.Fatal(err)
		}
		assertDetectedThenF01(t, h, cfg, "absent or not the authorized")
	})
	t.Run("no-receipt-dir", func(t *testing.T) {
		h, cfg := r4Harness(t)
		assertDetectedThenF01(t, h, func(c *Config) { cfg(c); c.ReceiptDir = "" }, "no Gate-A receipt pinned")
	})
}

// Boundary of the run-start check: a HEALTHY-only authorization names no
// receipt (Validate refuses one), so a rejected store is irrelevant to it
// and HEALTHY slots run; no fault slot can run under it.
func TestDay9A1H27HealthyOnlyAuthorizationIgnoresTheReceiptStore(t *testing.T) {
	h := newHarness(t, []factory.EpisodeMode{factory.EpisodeModeHealthy}, nil, production.SlotPolicySkipRecorded)
	if err := os.WriteFile(filepath.Join(h.recDir, "F-SERVICE-LATENCY.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.run(6, nil); err != nil {
		t.Fatal(err)
	}
	for _, g := range h.state().Gens {
		if g.Selected != nil && g.Selected.EpisodeMode == factory.EpisodeModeControlledFault && h.sim.Runs[g.Sequence] != 0 {
			t.Fatalf("fault slot P%06d ran under a HEALTHY-only authorization", g.Sequence)
		}
	}
}
