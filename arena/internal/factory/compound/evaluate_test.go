package compound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// --- positive ---------------------------------------------------------

func TestQ01CValidCompoundEpisodePasses(t *testing.T) {
	f := newFixture(t)
	v := Evaluate(f.inputs(f.build()))
	if v.Outcome != OutcomePass || !v.Established() {
		raw, _ := json.MarshalIndent(v, "", "  ")
		t.Fatalf("outcome %s:\n%s", v.Outcome, raw)
	}
	for _, h := range Hypotheses {
		if v.Hypotheses[h.ID] != StatusPass {
			t.Errorf("hypothesis %s %s", h.ID, v.Hypotheses[h.ID])
		}
	}
	if len(v.Checks) != len(RequiredChecks()) {
		t.Errorf("%d checks, %d required", len(v.Checks), len(RequiredChecks()))
	}
	if c := check(v, "Q01C-RECOVERY-B"); c.Detail != AnchoredMemberPassDetail {
		t.Errorf("the anchored member marker is not recorded: %q", c.Detail)
	}
	if v.Schema != VerdictSchema || v.Contract != Contract || v.Scenario != Scenario || v.TolerancesSHA256 == "" || len(v.Reasons) != 0 {
		t.Errorf("verdict identity %+v", v)
	}
	a, _ := json.Marshal(v)
	b, _ := json.Marshal(Evaluate(f.inputs(f.build())))
	if string(a) != string(b) {
		t.Error("the verdict is not deterministic")
	}
}

func TestQ01CRecoveredMemberWithoutExceptionPasses(t *testing.T) {
	f := newFixture(t)
	f.jRecoveryB = "RECOVERED"
	v := Evaluate(f.inputs(f.build()))
	want(t, v, OutcomePass, "Q01C-RECOVERY-B", StatusPass)
	if c := check(v, "Q01C-RECOVERY-B"); c.Detail != "" {
		t.Errorf("no exception used, but detail %q", c.Detail)
	}
}

func TestQ01CUserFacingEitherArm(t *testing.T) {
	f := newFixture(t)
	f.fdErrors = false
	v := Evaluate(f.inputs(f.build()))
	want(t, v, OutcomePass, "Q01C-USER-FACING", StatusPass)
	if c := check(v, "Q01C-USER-FACING"); !strings.HasPrefix(c.Detail, "latency arm") {
		t.Errorf("detail %q", c.Detail)
	}
	g := newFixture(t)
	g.fdSlow = false
	v = Evaluate(g.inputs(g.build()))
	want(t, v, OutcomePass, "Q01C-USER-FACING", StatusPass)
	if c := check(v, "Q01C-USER-FACING"); !strings.HasPrefix(c.Detail, "error arm") {
		t.Errorf("detail %q", c.Detail)
	}
}

// --- negative and adversarial: every criterion --------------------------

type tcase struct {
	name    string
	fix     func(f *fixture)
	in      func(in *Inputs)
	outcome string
	id      string
	status  string
}

func faultMap(m map[string]any, i int) map[string]any {
	return m["phases"].(map[string]any)["faults"].([]any)[i].(map[string]any)
}

func runCases(t *testing.T, cases []tcase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			if c.fix != nil {
				c.fix(f)
			}
			in := f.inputs(f.build())
			if c.in != nil {
				c.in(&in)
			}
			want(t, Evaluate(in), c.outcome, c.id, c.status)
		})
	}
}

func templatePath() string {
	return filepath.Join("..", "..", "..", "..", "ops", "factory", "compound", "q01c", "Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json")
}

func TestQ01CValidityChecks(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: simulates the qualification corpus for every validity check")
	}
	runCases(t, []tcase{
		{name: "tolerances sha mismatch", in: func(in *Inputs) { in.TolerancesSHA256 = strings.Repeat("0", 64) }, outcome: OutcomeReject, id: "Q01C-TOL", status: StatusFail},
		{name: "tolerances bytes tampered after pinning", in: func(in *Inputs) {
			in.TolerancesRecord = []byte(strings.Replace(string(in.TolerancesRecord), `"min_ratio_excess":0.005`, `"min_ratio_excess":0.0001`, 1))
		}, outcome: OutcomeReject, id: "Q01C-TOL", status: StatusFail},
		{name: "tuned record pinned consistently", in: func(in *Inputs) {
			in.TolerancesRecord = []byte(strings.Replace(string(in.TolerancesRecord), `"min_ratio_excess":0.005`, `"min_ratio_excess":0.0001`, 1))
			in.TolerancesSHA256 = shaHex(in.TolerancesRecord)
		}, outcome: OutcomeInconclusive, id: "Q01C-TOL", status: StatusMissing},
		{name: "unsigned template as record", in: func(in *Inputs) {
			raw, _ := os.ReadFile(templatePath())
			in.TolerancesRecord, in.TolerancesSHA256 = raw, shaHex(raw)
		}, outcome: OutcomeInconclusive, id: "Q01C-TOL", status: StatusMissing},
		{name: "record of another campaign", in: func(in *Inputs) { in.CampaignID = "other" }, outcome: OutcomeReject, id: "Q01C-TOL", status: StatusFail},
		{name: "wrong scenario", in: func(in *Inputs) { in.Scenario = "S-INDEPENDENT-COMPOUND/IC-6" }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "swapped faults (roots)", in: func(in *Inputs) { in.A, in.B = in.B, in.A }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "swapped faults (manifest order)", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) {
				fs := m["phases"].(map[string]any)["faults"].([]any)
				fs[0], fs[1] = fs[1], fs[0]
			}
		}, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "only one fault", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) {
				ph := m["phases"].(map[string]any)
				ph["faults"] = ph["faults"].([]any)[:1]
			}
		}, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "single-fault E2 shape", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { m["scenario_shape"], m["catalogue_id"], m["scenario_version"] = "E2", "E2", 5 }
		}, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "independent E3 shape", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { m["scenario_shape"], m["catalogue_id"] = "E3", "E3" }
		}, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "same target twice", in: func(in *Inputs) { in.B.TargetService = in.A.TargetService }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "two pods crashed", in: func(in *Inputs) { in.B.Params["pod_count"] = 2 }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "wrong seed", in: func(in *Inputs) { in.Seed++ }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "journal of another fault", fix: func(f *fixture) { f.editJournalB = func(j map[string]any) { j["fault_id"] = ActuatorA } }, outcome: OutcomeReject, id: "Q01C-ID", status: StatusFail},
		{name: "journal missing", in: func(in *Inputs) {
			_ = os.Remove(filepath.Join(in.StageDir, "run", "journal", fxEpisode, ActuatorB+".json"))
		}, outcome: OutcomeInconclusive, id: "Q01C-ID", status: StatusMissing},
		{name: "gate-a missing for B", in: func(in *Inputs) { in.GateAB = GateAVerdict{} }, outcome: OutcomeInconclusive, id: "Q01C-GATE-A", status: StatusMissing},
		{name: "gate-a B not qualified", in: func(in *Inputs) { in.GateAB.State = "NOT_QUALIFIED" }, outcome: OutcomeReject, id: "Q01C-GATE-A", status: StatusFail},
		{name: "gate-a B before A", in: func(in *Inputs) { in.GateA.At, in.GateAB.At = in.GateAB.At, in.GateA.At }, outcome: OutcomeReject, id: "Q01C-GATE-A", status: StatusFail},
		{name: "gate-a receipt reused across roots", in: func(in *Inputs) { in.GateAB.ReceiptSHA256 = in.GateA.ReceiptSHA256 }, outcome: OutcomeReject, id: "Q01C-GATE-A", status: StatusFail},
		{name: "gate-a B bound to A's target", in: func(in *Inputs) { in.GateAB.TargetService = fxX }, outcome: OutcomeReject, id: "Q01C-GATE-A", status: StatusFail},
		{name: "gate-a stage copy differs from ledger", in: func(in *Inputs) { in.GateAB.SealSHA256 = strings.Repeat("9", 64) }, outcome: OutcomeReject, id: "Q01C-GATE-A", status: StatusFail},
		{name: "gate-a gap too short", in: func(in *Inputs) { in.GateAB.At = fxTime(fxT0 - 10) }, outcome: OutcomeReject, id: "Q01C-GATE-A-GAP", status: StatusFail},
		{name: "cleanup incomplete", fix: func(f *fixture) { f.editManifest = func(m map[string]any) { m["cleanup_state"] = "FAILED" } }, outcome: OutcomeReject, id: "Q01C-DISPOSITION", status: StatusFail},
		{name: "log capture incomplete", fix: func(f *fixture) { f.editDiag = func(d map[string]any) { d["complete"] = false } }, outcome: OutcomeInconclusive, id: "Q01C-CAPTURE", status: StatusMissing},
		{name: "baseline too short", fix: func(f *fixture) { f.bl0 = f.bl1 - 60 }, outcome: OutcomeInconclusive, id: "Q01C-WINDOWS", status: StatusMissing},
		{name: "caller-side series not exported", fix: func(f *fixture) { f.dropMetric["downstream_calls_total"] = true }, outcome: OutcomeInconclusive, id: "Q01C-TELEMETRY", status: StatusMissing},
		{name: "baseline with errors", fix: func(f *fixture) { f.blErrors = true }, outcome: OutcomeReject, id: "Q01C-BASELINE", status: StatusFail},
		{name: "latency already before A (pre-injection not stationary)", fix: func(f *fixture) { f.latencyFrom = f.aA - 120 }, outcome: OutcomeReject, id: "Q01C-PRE-INJECTION", status: StatusFail},
	})
}

func TestQ01CTopology(t *testing.T) {
	setCalls := func(w map[string]any, name string, calls []any) {
		for _, s := range w["services"].([]any) {
			if sm := s.(map[string]any); sm["name"] == name {
				sm["slots"].(map[string]any)["calls"] = calls
			}
		}
	}
	runCases(t, []tcase{
		{name: "X->Y call not required (absorbed by X)", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) { c[fxX] = fxYAML(fxX, "mid", []string{fxCall(fxY, false)}) }
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "F01 target consumes a queue", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				c[fxY] = strings.Replace(fxYAML(fxY, "worker", nil), "consumers: []\n",
					"consumers:\n    - queue: queue-001\n      concurrency: 1\n      work:\n        cpu_ms:\n            dist: fixed\n            value: 1\n        alloc_kb:\n            dist: fixed\n            value: 1\n      on_error:\n        retry: 1\n        dlq: true\n", 1)
			}
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "wrong topology: Y is not X's callee", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) { setCalls(w, fxX, []any{}) }
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "cycle: Y calls X", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				setCalls(w, fxY, []any{map[string]any{"slot": "c0", "target": fxX}})
			}
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "X is an entry service", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) { w["entry_services"] = []any{fxEntry, fxX} }
		}, in: func(in *Inputs) { in.Dependency.EntryServices = []string{fxEntry, fxX} }, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "proof lists a route slot as X's caller", in: func(in *Inputs) {
			in.Dependency.XCallers = append(in.Dependency.XCallers, Edge{fxFD, "r0"})
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "proof names another callee", in: func(in *Inputs) { in.Dependency.CalleeY = "svc-004" }, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "X not on a synchronous path from the front door", fix: func(f *fixture) {
			f.editWorld = func(w map[string]any, c map[string]string) {
				for _, sv := range w["services"].([]any) {
					if sm := sv.(map[string]any); sm["name"] == fxFD {
						sm["slots"].(map[string]any)["routes"] = []any{map[string]any{"slot": "r0", "targets": []any{"svc-004"}}}
					}
				}
			}
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "proof of another rule", in: func(in *Inputs) { in.Dependency.Rule = "DOWNSTREAM_DISJOINT_V1" }, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "proof of the superseded V1 pair rule (no required clause)", in: func(in *Inputs) {
			in.Dependency.Rule = "DOWN1_DIRECT_SYNC_CALLEE_NO_QUEUE_CONSUMER_ACYCLIC_V1"
		}, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
		{name: "B's target not in the world", in: func(in *Inputs) { in.B.TargetService, in.GateAB.TargetService = "svc-099", "svc-099" }, outcome: OutcomeReject, id: "Q01C-TOPOLOGY", status: StatusFail},
	})
}

func TestQ01CActivationAndReads(t *testing.T) {
	runCases(t, []tcase{
		{name: "A never actuated (read)", fix: func(f *fixture) { f.reads[ActuatorA][WindowAOnly][SignalA] = 0 }, outcome: OutcomeReject, id: "Q01C-APPLY-A", status: StatusFail},
		{name: "A journal not applied", fix: func(f *fixture) { f.editJournalA = func(j map[string]any) { j["actuation"] = "FAILED" } }, outcome: OutcomeReject, id: "Q01C-APPLY-A", status: StatusFail},
		{name: "B harness effect not observed", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { faultMap(m, 1)["effect"].(map[string]any)["criterion"] = "NOT_OBSERVED" }
		}, outcome: OutcomeReject, id: "Q01C-APPLY-B", status: StatusFail},
		{name: "B never actuated (read)", fix: func(f *fixture) { f.reads[ActuatorB][WindowBEffect][SignalB] = 0 }, outcome: OutcomeReject, id: "Q01C-APPLY-B", status: StatusFail},
		{name: "B applied before its pre-registered instant (compressed schedule)", fix: func(f *fixture) {
			f.aB = f.w0 + 250
			f.rB, f.eBEnd, f.rB0 = f.aB+1.8, f.aB+75, f.aB+75
		}, outcome: OutcomeReject, id: "Q01C-APPLY-B", status: StatusFail},
		{name: "journal and manifest disagree on A's removal", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { faultMap(m, 0)["cleared_at"] = iso(f.rA + 5) }
		}, outcome: OutcomeReject, id: "Q01C-REMOVE-A", status: StatusFail},
		{name: "missing window read", fix: func(f *fixture) { f.skipRead[ActuatorB+"/"+WindowBEffect] = true }, outcome: OutcomeInconclusive, id: "Q01C-READS", status: StatusMissing},
		{name: "missing call-slot read", fix: func(f *fixture) { f.skipRead["edges/"+WindowAOnly] = true }, outcome: OutcomeInconclusive, id: "Q01C-READS", status: StatusMissing},
		{name: "call-slot read lacks X's caller", fix: func(f *fixture) {
			for _, w := range ReadWindows {
				delete(f.edges[w], fxEntry+"/c0")
			}
		}, outcome: OutcomeInconclusive, id: "Q01C-READS", status: StatusMissing},
		{name: "read of a shifted window", fix: func(f *fixture) { f.readShift = 30 }, outcome: OutcomeReject, id: "Q01C-READS", status: StatusFail},
		{name: "read without an observation", fix: func(f *fixture) { delete(f.reads[ActuatorA][WindowPost], "mutation_present") }, outcome: OutcomeInconclusive, id: "Q01C-READS", status: StatusMissing},
		{name: "unreadable read", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) {
				faultMap(m, 0)["compound_reads"].([]any)[0].(map[string]any)["reason"] = "caller unreachable"
			}
		}, outcome: OutcomeInconclusive, id: "Q01C-READS", status: StatusMissing},
	})
}

func TestQ01CWindowOrder(t *testing.T) {
	runCases(t, []tcase{
		{name: "B before A", fix: func(f *fixture) {
			f.aA, f.aB = f.w0+300.4, f.w0+180.5
			f.rB, f.eBEnd = f.aB+1.8, f.aB+75
		}, outcome: OutcomeReject, id: "Q01C-WINDOWS", status: StatusFail},
		{name: "B after A's removal (no overlap)", fix: func(f *fixture) {
			f.aB = f.rA + 10
			f.rB, f.eBEnd = f.aB+1.8, f.aB+75
		}, outcome: OutcomeReject, id: "Q01C-WINDOWS", status: StatusFail},
	})
}

func TestQ01CEffects(t *testing.T) {
	runCases(t, []tcase{
		{name: "no latency effect", fix: func(f *fixture) { f.latencyOn = false }, outcome: OutcomeReject, id: "Q01C-EFFECT-A", status: StatusFail},
		{name: "A's effect only in the overlap", fix: func(f *fixture) {
			f.latencyFrom = f.aB
			f.reads[ActuatorA][WindowAOnly][SignalA] = 0
		}, outcome: OutcomeReject, id: "Q01C-EFFECT-A", status: StatusFail},
		{name: "A's effect only in the overlap (actuator read still positive)", fix: func(f *fixture) { f.latencyFrom = f.aB }, outcome: OutcomeReject, id: "Q01C-EFFECT-A", status: StatusFail},
		{name: "pod not replaced", fix: func(f *fixture) { f.podReplaced = false }, outcome: OutcomeReject, id: "Q01C-EFFECT-B", status: StatusFail},
		{name: "B's crash did not reach the X->Y edge", fix: func(f *fixture) {
			for _, w := range []string{WindowBEffect, WindowOverlap} {
				f.edges[w][fxX+"/c0"] = [2]int64{240, 0}
			}
		}, outcome: OutcomeReject, id: "Q01C-EFFECT-B", status: StatusFail},
		{name: "A ended before B's effect", fix: func(f *fixture) {
			f.latencyUntil = f.aB + 20
			f.reads[ActuatorA][WindowBEffect][SignalA] = 80
		}, outcome: OutcomeReject, id: "Q01C-OVERLAP", status: StatusFail},
		{name: "A's actuator idle during B's effect", fix: func(f *fixture) { f.reads[ActuatorA][WindowBEffect][SignalA] = 0 }, outcome: OutcomeReject, id: "Q01C-OVERLAP", status: StatusFail},
		{name: "effect phases do not intersect", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) { faultMap(m, 0)["effect"].(map[string]any)["end"] = iso(f.aB + 5) }
		}, outcome: OutcomeReject, id: "Q01C-OVERLAP", status: StatusFail},
		{name: "X->Y failures before B (effects not distinct)", fix: func(f *fixture) { f.refFailureAt = f.aA + 60 }, outcome: OutcomeReject, id: "Q01C-DISTINCT", status: StatusFail},
		{name: "B's actuator sees failures before B", fix: func(f *fixture) { f.reads[ActuatorB][WindowAOnly][SignalB] = 3 }, outcome: OutcomeReject, id: "Q01C-DISTINCT", status: StatusFail},
		{name: "Y's pod replaced before B", fix: func(f *fixture) { f.yReplaceEarly = f.aA + 30 }, outcome: OutcomeReject, id: "Q01C-DISTINCT", status: StatusFail},
		{name: "no propagation through X", fix: func(f *fixture) {
			f.propagate, f.fdErrors = false, false
			for _, w := range []string{WindowBEffect, WindowOverlap} {
				f.edges[w][fxEntry+"/c0"] = [2]int64{240, 0}
			}
		}, outcome: OutcomeReject, id: "Q01C-PROPAGATION", status: StatusFail},
		{name: "A-induced caller failures in the reference (unattributable)", fix: func(f *fixture) { f.callerRefAt = f.aA + 60 }, outcome: OutcomeInconclusive, id: "Q01C-PROPAGATION", status: StatusMissing},
		{name: "harness caller read fails in A-only", fix: func(f *fixture) { f.edges[WindowAOnly][fxEntry+"/c0"] = [2]int64{480, 2} }, outcome: OutcomeInconclusive, id: "Q01C-PROPAGATION", status: StatusMissing},
		{name: "no user-facing degradation", fix: func(f *fixture) { f.fdSlow, f.fdErrors = false, false }, outcome: OutcomeReject, id: "Q01C-USER-FACING", status: StatusFail},
	})
}

func TestQ01CRecovery(t *testing.T) {
	runCases(t, []tcase{
		{name: "A not recovered (journal)", fix: func(f *fixture) { f.editJournalA = func(j map[string]any) { j["recovery"] = "RECOVERY_NOT_OBSERVED" } }, outcome: OutcomeReject, id: "Q01C-RECOVERY-A", status: StatusFail},
		{name: "not the compound grace", fix: func(f *fixture) {
			f.editJournalA = func(j map[string]any) { j["recovery_deadline"] = iso(f.aA + 240 + 180) }
		}, outcome: OutcomeReject, id: "Q01C-RECOVERY-A", status: StatusFail},
		{name: "B recovery failed", fix: func(f *fixture) { f.jRecoveryB = "RECOVERY_FAILED" }, outcome: OutcomeReject, id: "Q01C-RECOVERY-B", status: StatusFail},
		{name: "anchored member without confirmation", fix: func(f *fixture) { f.noConfirmation = true }, outcome: OutcomeReject, id: "Q01C-RECOVERY-B", status: StatusFail},
		{name: "anchored member: unexplained disagreement", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) {
				c := faultMap(m, 1)["recovery_confirmation"].(map[string]any)
				c["attribution"].(map[string]any)["observations"] = map[string]any{SignalB: 0, "exercised_ops": 106, "mutation_present": 0}
			}
		}, outcome: OutcomeReject, id: "Q01C-RECOVERY-B", status: StatusFail},
		{name: "anchored member: replacement restarted", fix: func(f *fixture) {
			f.editDiag = func(d map[string]any) {
				for _, p := range d["pods"].([]any) {
					if pm := p.(map[string]any); pm["name"] == fxYNew {
						pm["restarts"] = 1
					}
				}
			}
		}, outcome: OutcomeReject, id: "Q01C-RECOVERY-B", status: StatusFail},
		{name: "anchored member: effect stretched past the bound", fix: func(f *fixture) {
			f.eBEnd, f.rB0 = f.aB+95, f.aB+95
		}, outcome: OutcomeReject, id: "Q01C-RECOVERY-B", status: StatusFail},
		{name: "drain credited while the other fault was active (contaminated)", fix: func(f *fixture) {
			f.editManifest = func(m map[string]any) {
				faultMap(m, 1)["drain_checks"] = []any{map[string]any{"at": iso(f.eBEnd + 10), "drained": true, "deferred": false}}
			}
		}, outcome: OutcomeReject, id: "Q01C-DRAIN", status: StatusFail},
		{name: "no drain record", fix: func(f *fixture) { f.editManifest = func(m map[string]any) { delete(faultMap(m, 0), "drain_checks") } }, outcome: OutcomeInconclusive, id: "Q01C-DRAIN", status: StatusMissing},
		{name: "contaminated recovery: X still slow after removal", fix: func(f *fixture) { f.latencyUntil = f.rA + 40 }, outcome: OutcomeReject, id: "Q01C-FAMILY-RECOVERY-A", status: StatusFail},
		{name: "contaminated recovery: Y failing after removal", fix: func(f *fixture) { f.yErrorsInRec = 1 }, outcome: OutcomeReject, id: "Q01C-FAMILY-RECOVERY-B", status: StatusFail},
		{name: "no scrape instants (in-flight unprovable)", fix: func(f *fixture) { f.jRecoveryB = "RECOVERED" }, in: func(in *Inputs) {
			_ = os.Remove(filepath.Join(in.StageDir, "prometheus-export", ScrapeTimestampsFile))
		}, outcome: OutcomeInconclusive, id: "Q01C-RECOVERY-WINDOW", status: StatusMissing},
		{name: "mutation still present after removal", fix: func(f *fixture) { f.reads[ActuatorA][WindowPost]["mutation_present"] = 1 }, outcome: OutcomeReject, id: "Q01C-POST-READS", status: StatusFail},
		{name: "X->Y still failing after removal", fix: func(f *fixture) { f.edges[WindowPost][fxX+"/c0"] = [2]int64{1100, 2} }, outcome: OutcomeReject, id: "Q01C-POST-READS", status: StatusFail},
	})
}

// Every sealed file removed in turn: never PASS.
func TestQ01CMissingEvidenceIsNeverPass(t *testing.T) {
	f := newFixture(t)
	dir := f.build()
	var files []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	if len(files) < 15 {
		t.Fatalf("only %d files", len(files))
	}
	for _, p := range files {
		g := newFixture(t)
		d := g.build()
		rel, _ := filepath.Rel(dir, p)
		if err := os.Remove(filepath.Join(d, rel)); err != nil {
			t.Fatal(err)
		}
		if v := Evaluate(g.inputs(d)); v.Outcome == OutcomePass {
			t.Errorf("without %s the verdict is PASS", rel)
		}
	}
	rec := testRecord(t)
	for _, in := range []Inputs{{}, {StageDir: t.TempDir(), TolerancesRecord: rec, TolerancesSHA256: shaHex(rec)}} {
		if v := Evaluate(in); v.Outcome == OutcomePass {
			t.Errorf("empty input PASS")
		}
	}
}

// An absent required check, or an unknown status, is INCONCLUSIVE even when
// every present check passes (finish).
func TestQ01CAbsentCheckIsInconclusive(t *testing.T) {
	var cs []Check
	for _, id := range RequiredChecks()[1:] {
		cs = append(cs, Check{ID: id, Status: StatusPass})
	}
	v := finish(Verdict{}, cs)
	if v.Outcome != OutcomeInconclusive || v.Hypotheses[HValid] != StatusMissing {
		t.Fatalf("%s %v", v.Outcome, v.Hypotheses)
	}
	cs = append(cs, Check{ID: RequiredChecks()[0], Status: "NOT_APPLICABLE"})
	if v := finish(Verdict{}, cs); v.Outcome != OutcomeInconclusive {
		t.Fatalf("an unknown status is %s", v.Outcome)
	}
	cs = append(cs, Check{ID: RequiredChecks()[0], Status: StatusPass})
	if v := finish(Verdict{}, cs); v.Outcome != OutcomeInconclusive {
		t.Fatalf("a repeated PASS hides a worse status: %s", v.Outcome)
	}
}

// q01 (single-family) keeps refusing the compound stage.
func TestQ01RefusesTheCompoundStage(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(approvedDir(t), "C13", "Q01-V3-TOLERANCES.json"))
	if err != nil {
		t.Fatal(err)
	}
	tol, err := quiescence.ParseTolerances(raw)
	if err != nil {
		t.Fatal(err)
	}
	tol.CampaignID, tol.ClusterUID = fxCampaign, fxCluster
	f := newFixture(t)
	dir := f.build()
	for _, id := range []string{ActuatorA, ActuatorB} {
		v := quiescence.Evaluate(quiescence.Input{StageDir: dir, EpisodeID: fxEpisode, Seed: fxSeed, ActuatorID: id, TargetService: fxX, CampaignID: fxCampaign,
			ClusterUID: fxCluster, GateAEnd: time.Unix(int64(fxT0-300), 0), Tolerances: tol, TolerancesSHA256: shaHex(raw)})
		if v.Outcome != quiescence.OutcomeReject {
			t.Errorf("q01 %s on the compound stage: %s", id, v.Outcome)
		}
		for _, c := range v.Checks {
			if c.ID == "Q01-ID" && c.Status != quiescence.StatusFail {
				t.Errorf("q01 Q01-ID %s", c.Status)
			}
		}
	}
}
