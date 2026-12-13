package quiescence

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Contract v3. The F01 fixture is the real anchored pod-crash shape (lr-case-p29
// E2): the crash at +0 s, the replacement Ready (the controller-dated
// removal) at +2 s, the EFFECT phase established at +75 s, RECOVERY from the
// effect end for 40 s, the journal RECOVERY_VERIFIED / RECOVERY_NOT_OBSERVED
// with its verdict 2 s after the recovery end, the harness's recorded
// confirmation and attribution reads, and the streaming log capture's watch
// of the crashed pod and its single replacement.

const (
	fxUIDCrashed = "56b6a057-7806-4bb7-bac9-bbe0a467c1fd"
	fxUIDNew     = "52e7ea67-b199-4a08-86b2-e992f8232e53"
	f01          = "F-POD-CRASH"
)

func boolPtr(b bool) *bool { return &b }

// v3Tolerances is v2Tolerances(20) as a v3 record with both members.
func v3Tolerances() Tolerances {
	t := v2Tolerances(20)
	t.Schema, t.Contract = TolerancesSchemaV3, ContractV3
	t.AnchoredRecovery = &AnchoredRecovery{Actuators: []string{f01}, MaxEffectAfterRemovalSeconds: 90, ConfirmationEvidence: ConfirmationRecorded}
	t.QueueDrain = &QueueDrain{DrainSeconds: 20, RequireConsumption: boolPtr(true)}

	return t
}

// f01Family is F01's family entry with the mandatory anchored recovery
// criterion (AnchoredRecoveryCriteria: target_non2xx_ratio_delta <= 0.05).
func f01Family() FamilyThresholds {
	f := v2Families[f01]
	f.Recovery = []Criterion{AnchoredRecoveryCriteria[f01]}

	return f
}

// withFamilies binds tol to family (and F01, which anchored_recovery names,
// with its mandatory recovery criterion).
func withFamilies(tol Tolerances, family string) Tolerances {
	tol.Families = map[string]FamilyThresholds{family: v2Families[family], f01: f01Family()}
	if family == fxActuator {
		tol.Families[family] = tolerances().Families[fxActuator]
	}

	return tol
}

func v3Input(dir, family string, tol Tolerances) Input {
	in := familyInput(dir, family, tol)
	in.Tolerances = withFamilies(tol, family)

	return in
}

// def033 is the F01 anchored pod-crash episode fixture.
func def033() *fixture {
	f := newFixture()
	f.errorRPS, f.podReplaced = 0, true
	f.applied, f.cleared = t0+500, t0+502
	f.effectStart, f.effectEnd = t0+500, t0+575
	f.recStart, f.recEnd = t0+575, t0+615.001
	f.diag = map[string]any{
		"totals": map[string]any{"containers_uncovered": 0, "containers_tainted": 0, "read_errors": 0, "pods_deleted": 1},
		"pods": []any{
			map[string]any{"name": fxPod000, "uid": "0f0f0f0f-0000-4000-8000-000000000000", "restarts": 0},
			map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0, "deleted": true},
			map[string]any{"name": fxPodNew, "uid": fxUIDNew, "restarts": 0},
		}}
	f.logs = map[string]any{"capture_status": "logs_incomplete", "reason": "pod_identity_discontinuity"}

	return f
}

// def033Build writes the stage: the generic fixture plus the anchored pod-crash
// manifest, journal and recorded reads.
func def033Build(t *testing.T, f *fixture, edit func(m, fault, conf, j map[string]any)) string {
	t.Helper()
	dir := familyBuild(t, f, f01)
	var conf map[string]any
	editJSON(t, filepath.Join(dir, "run", "dataset", fxEpisode+".json"), func(m map[string]any) {
		ph := m["phases"].(map[string]any)
		ph["policy"] = map[string]any{"effect_min_evidence_ns": 60e9, "effect_consecutive": 2, "recovery_min_evidence_ns": 20e9, "recovery_consecutive": 3}
		fault := ph["faults"].([]any)[0].(map[string]any)
		eff, rec := fault["effect"].(map[string]any), fault["recovery"].(map[string]any)
		eff["stop_reason"], eff["duration_ns"] = "EFFECT_ESTABLISHED", 75e9
		rec["stop_reason"], rec["duration_ns"] = "RECOVERY_ESTABLISHED", 40e9
		fault["recovery_anchor"], fault["recovery_mode"] = "EFFECT_END", "CONTROLLER_RECONCILE"
		conf = map[string]any{"window_start": iso(f.recStart), "window_end": iso(f.recEnd + 2.5), "after_verdict_at": iso(f.recEnd + 2),
			"outcome": "RECOVERED", "natural_evidence": true, "target_replaced": false,
			"observations":      map[string]any{"mutation_present": 0, "exercised_ops": 80, "crashed_path_ops": 0},
			"target_cleared_at": iso(f.cleared), "confirmed": true,
			"attribution": map[string]any{"window_start": iso(f.cleared), "window_end": iso(f.recStart), "outcome": "RECOVERY_NOT_OBSERVED",
				"natural_evidence": true, "target_replaced": false,
				"observations": map[string]any{"mutation_present": 0, "exercised_ops": 140, "crashed_path_ops": 16}}}
		fault["recovery_confirmation"] = conf
		var j map[string]any
		if edit != nil {
			j = map[string]any{}
			edit(m, fault, conf, j)
		}
		if j != nil && len(j) > 0 {
			jp := filepath.Join(dir, "run", "journal", fxEpisode, f01+".json")
			editJSON(t, jp, func(jj map[string]any) {
				for k, v := range j {
					if v == nil {
						delete(jj, k)
					} else {
						jj[k] = v
					}
				}
			})
		}
	})
	editJSON(t, filepath.Join(dir, "run", "journal", fxEpisode, f01+".json"), func(j map[string]any) {
		if _, set := j["recovery_mode"]; set {
			return // the edit above already set the anchored pod-crash journal
		}
		j["recovery"], j["recovery_mode"], j["last_progress_at"] = "RECOVERY_NOT_OBSERVED", "CONTROLLER_RECONCILE", iso(f.recEnd+2)
		j["target_identity"], j["target_identity_known"] = fxUIDCrashed, true
	})

	return dir
}

// def033Journal is the anchored pod-crash journal, for edits that change it.
func def033Journal(f *fixture, j map[string]any) {
	j["recovery"], j["recovery_mode"], j["last_progress_at"] = "RECOVERY_NOT_OBSERVED", "CONTROLLER_RECONCILE", iso(f.recEnd+2)
	j["target_identity"], j["target_identity_known"] = fxUIDCrashed, true
}

// The real anchored pod-crash shape PASSes under v3 with the marker detail and every
// measured value, every other check PASS, and the judged recovery window
// equal to R (it starts 73 s after the removal).
func TestQ01V3AnchoredPodCrashPasses(t *testing.T) {
	f := def033()
	v := Evaluate(v3Input(def033Build(t, f, nil), f01, v3Tolerances()))
	want(t, v, OutcomePass, "Q01-RECOVERY", StatusPass)
	if v.Contract != ContractV3 || v.Schema != VerdictSchemaV3 {
		t.Fatalf("contract %s schema %s", v.Contract, v.Schema)
	}
	r := check(v, "Q01-RECOVERY")
	if r.Detail != AnchoredRecoveryPassDetail {
		t.Fatalf("detail %q", r.Detail)
	}
	for k, w := range map[string]float64{"effect_end_after_removal_s": 73, "verdict_after_recovery_end_s": 2, "confirmation_affected_ops": 0,
		"attribution_affected_ops": 16, "replacement_ready_minus_removal_s": 0} {
		if got, ok := r.Values[k]; !ok || math.Abs(got-w) > 0.01 {
			t.Errorf("%s = %v (%t), want %v", k, got, ok, w)
		}
	}
	for _, k := range []string{"replacement_requests_judged", "replacement_first_scrape_after_applied_s", "confirmation_exercised_ops"} {
		if !(r.Values[k] > 0) {
			t.Errorf("%s = %v", k, r.Values[k])
		}
	}
	for _, c := range v.Checks {
		if c.Status != StatusPass {
			t.Errorf("%s %s %s", c.ID, c.Status, c.Detail)
		}
	}
	if w := check(v, "Q01-WINDOWS").Values; w["judged_recovery_s"] != w["recovery_s"] {
		t.Fatalf("RJ != R: %v", w)
	}
	if check(v, "Q01-QUEUE-DRAIN").Status != "ABSENT" {
		t.Fatal("Q01-QUEUE-DRAIN judged without a queue excess")
	}
}

// Non-retroactivity: the same stage under v2 and v1 REJECTs on
// Q01-RECOVERY with the unchanged v2 detail, exactly the sealed lr-case-p29
// E2 string.
func TestQ01V3SameStageUnderV2AndV1Rejects(t *testing.T) {
	dir := def033Build(t, def033(), nil)
	const sealed = `journal recovery "RECOVERY_NOT_OBSERVED" state "RECOVERY_VERIFIED", harness recovery "RECOVERED", recovery class "RECOVERED" (all must be RECOVERED / RECOVERY_VERIFIED)`
	for _, tol := range []Tolerances{tolerances(), v2Tolerances(20)} {
		v := Evaluate(v3Input(dir, f01, tol))
		want(t, v, OutcomeReject, "Q01-RECOVERY", StatusFail)
		if c := check(v, "Q01-RECOVERY"); c.Detail != sealed || c.Values != nil {
			t.Fatalf("%s detail %q values %v", tol.Contract, c.Detail, c.Values)
		}
		for _, c := range v.Checks {
			if c.ID != "Q01-RECOVERY" && c.Status != StatusPass {
				t.Errorf("%s: %s %s", tol.Contract, c.ID, c.Status)
			}
		}
	}
	// A v3 record without anchored_recovery (queue drain only) is v2 here.
	q := v3Tolerances()
	q.AnchoredRecovery = nil
	v := Evaluate(v3Input(dir, f01, q))
	if c := check(v, "Q01-RECOVERY"); c.Status != StatusFail || c.Detail != sealed {
		t.Fatalf("queue-only v3: %+v", c)
	}
}

// Every condition is required: each single mutation REJECTs on
// Q01-RECOVERY, names its condition, and keeps the v2 detail as its prefix.
func TestQ01V3EveryConditionIsRequired(t *testing.T) {
	type mut func(f *fixture, m, fault, conf, j map[string]any)
	setObs := func(conf map[string]any, k string, v int64) { conf["observations"].(map[string]any)[k] = v }
	attr := func(conf map[string]any) map[string]any { return conf["attribution"].(map[string]any) }
	cases := map[string]struct {
		cond string
		mut  mut
	}{
		"RECOVERY_NOT_OBSERVED without the EFFECT_END anchor": {"C2", func(f *fixture, m, fault, conf, j map[string]any) { delete(fault, "recovery_anchor") }},
		"an unknown anchor": {"C2", func(f *fixture, m, fault, conf, j map[string]any) { fault["recovery_anchor"] = "CLEARED" }},
		"manifest mode TTL": {"C3", func(f *fixture, m, fault, conf, j map[string]any) { fault["recovery_mode"] = "TARGET_NATIVE_TTL" }},
		"journal mode TTL": {"C3", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["recovery_mode"] = "TARGET_NATIVE_TTL"
		}},
		"journal RECOVERY_FAILED": {"C4", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["recovery"] = "RECOVERY_FAILED"
		}},
		"journal UNVERIFIABLE": {"C4", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["recovery"] = "UNVERIFIABLE"
		}},
		"journal state REMOVED": {"C4", func(f *fixture, m, fault, conf, j map[string]any) { def033Journal(f, j); j["state"] = "REMOVED" }},
		"no phase policy": {"C5", func(f *fixture, m, fault, conf, j map[string]any) {
			delete(m["phases"].(map[string]any), "policy")
		}},
		"effect timed out": {"C5", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["effect"].(map[string]any)["stop_reason"] = "PHASE_TIMEOUT"
		}},
		"effect under minimum evidence": {"C5", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["effect"].(map[string]any)["duration_ns"] = 59e9
		}},
		"effect one consecutive": {"C5", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["effect"].(map[string]any)["consecutive"] = 1
		}},
		"removal after the effect end": {"C6", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["removed_at"] = iso(f.effectEnd + 1)
		}},
		"effect ending 98 s after the removal": {"C6", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["removed_at"] = iso(f.effectEnd - 98)
			j["applied_at"] = iso(f.effectEnd - 99)
		}},
		"recovery not at the effect end": {"C7", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["recovery"].(map[string]any)["start"] = iso(f.recStart + 1)
		}},
		"harness recovery timed out": {"C8", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["recovery"].(map[string]any)["stop_reason"] = "PHASE_TIMEOUT"
		}},
		"recovery two consecutive": {"C8", func(f *fixture, m, fault, conf, j map[string]any) {
			fault["recovery"].(map[string]any)["consecutive"] = 2
		}},
		"class RECOVERY_INCOMPLETE": {"C9", func(f *fixture, m, fault, conf, j map[string]any) {
			m["decision"] = map[string]any{"disposition": "TRAINABLE", "recovery_class": "RECOVERY_INCOMPLETE"}
		}},
		"verdict before the recovery end": {"C10", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["last_progress_at"] = iso(f.recEnd - 5)
			conf["after_verdict_at"] = iso(f.recEnd - 5)
		}},
		"no verdict instant": {"C10", func(f *fixture, m, fault, conf, j map[string]any) { def033Journal(f, j); j["last_progress_at"] = nil }},
		"no confirmation record (a C12 manifest)": {"C11", func(f *fixture, m, fault, conf, j map[string]any) {
			delete(fault, "recovery_confirmation")
		}},
		"not confirmed":        {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["confirmed"] = false }},
		"replaced target":      {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["target_replaced"] = true }},
		"not natural":          {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["natural_evidence"] = false }},
		"outcome NOT_OBSERVED": {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["outcome"] = "RECOVERY_NOT_OBSERVED" }},
		"read error":           {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["reason"] = "VERIFY_ERROR" }},
		"an affected call":     {"C11", func(f *fixture, m, fault, conf, j map[string]any) { setObs(conf, "crashed_path_ops", 1) }},
		"nothing exercised":    {"C11", func(f *fixture, m, fault, conf, j map[string]any) { setObs(conf, "exercised_ops", 0) }},
		"mutation present":     {"C11", func(f *fixture, m, fault, conf, j map[string]any) { setObs(conf, "mutation_present", 1) }},
		"observation unrecorded": {"C11", func(f *fixture, m, fault, conf, j map[string]any) {
			delete(conf["observations"].(map[string]any), "crashed_path_ops")
		}},
		"window from the removal": {"C11", func(f *fixture, m, fault, conf, j map[string]any) {
			conf["window_start"] = iso(f.cleared)
		}},
		"read before the verdict": {"C11", func(f *fixture, m, fault, conf, j map[string]any) { conf["after_verdict_at"] = iso(f.recEnd + 1) }},
		"window ending before the verdict": {"C11", func(f *fixture, m, fault, conf, j map[string]any) {
			conf["window_end"] = iso(f.recEnd + 1)
		}},
		"no attribution read": {"C12", func(f *fixture, m, fault, conf, j map[string]any) { delete(conf, "attribution") }},
		"attribution shows no affected call (the disagreement is unexplained)": {"C12", func(f *fixture, m, fault, conf, j map[string]any) {
			attr(conf)["observations"].(map[string]any)["crashed_path_ops"] = 0
		}},
		"attribution not of [removal, recovery start)": {"C12", func(f *fixture, m, fault, conf, j map[string]any) {
			attr(conf)["window_start"] = iso(f.applied)
		}},
		"attribution read error": {"C12", func(f *fixture, m, fault, conf, j map[string]any) { attr(conf)["reason"] = "VERIFY_ERROR" }},
		"attribution with the mutation present": {"C12", func(f *fixture, m, fault, conf, j map[string]any) {
			attr(conf)["observations"].(map[string]any)["mutation_present"] = 1
		}},
		"the controller names no crashed pod": {"C13", func(f *fixture, m, fault, conf, j map[string]any) {
			def033Journal(f, j)
			j["target_identity_known"] = false
		}},
		"readiness transition far from the removal": {"C14", func(f *fixture, m, fault, conf, j map[string]any) {
			conf["target_cleared_at"] = iso(f.cleared + 5)
		}},
		"no readiness transition recorded": {"C14", func(f *fixture, m, fault, conf, j map[string]any) { delete(conf, "target_cleared_at") }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := def033()
			dir := def033Build(t, f, func(m, fault, conf, j map[string]any) { c.mut(f, m, fault, conf, j) })
			v := Evaluate(v3Input(dir, f01, v3Tolerances()))
			if v.Outcome == OutcomePass {
				t.Fatal("PASS")
			}
			r := check(v, "Q01-RECOVERY")
			if r.Status != StatusFail || !strings.Contains(r.Detail, "exception does not apply") || !strings.Contains(r.Detail, c.cond+" ") ||
				!strings.HasPrefix(r.Detail, "journal recovery ") {
				t.Fatalf("Q01-RECOVERY %s %q (want %s)", r.Status, r.Detail, c.cond)
			}
		})
	}
}

// The operator's negative cases: the pod restarted (a replacement became
// Ready) but the application did not recover, or the restart itself is not
// proven. None PASSes.
func TestQ01V3PodRestartedButServiceNotRecovered(t *testing.T) {
	type tc struct {
		fx     func(f *fixture)
		edit   func(f *fixture, m, fault, conf, j map[string]any)
		stage  func(t *testing.T, f *fixture, dir string)
		checks map[string]string // check id -> required status
		cond   string            // a Q01-RECOVERY condition that must be named ("" if Q01-RECOVERY may pass)
	}
	setPods := func(f *fixture, pods ...map[string]any) {
		var ps []any
		for _, p := range pods {
			ps = append(ps, p)
		}
		f.diag["pods"] = ps
	}
	cases := map[string]tc{
		// The replacement is Ready and up, but callers keep failing after the
		// effect phase: the harness's adaptive criterion never holds, so it
		// records no confirmation and no RECOVERED.
		"callers still failing after the effect end (harness criterion never held)": {
			fx: func(f *fixture) { f.errorRPS, f.errorUntil = 3, f.recEnd },
			edit: func(f *fixture, m, fault, conf, j map[string]any) {
				rec := fault["recovery"].(map[string]any)
				rec["stop_reason"], rec["criterion"] = "PHASE_TIMEOUT", "RECOVERY_NOT_OBSERVED"
				m["decision"] = map[string]any{"disposition": "TRAINABLE", "recovery_class": "RECOVERY_INCOMPLETE"}
				delete(fault, "recovery_confirmation")
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail, "Q01-POST-RECOVERY": StatusFail}, cond: "C8",
		},
		// A harness that wrongly claims RECOVERED (every recorded read clean)
		// while the replacement serves errors through the recovery window:
		// Prometheus, independent of the harness, REJECTs it.
		"replacement serves errors (harness claims recovered)": {
			fx:     func(f *fixture) { f.errorRPS, f.errorUntil = 3, f.recEnd },
			checks: map[string]string{"Q01-POST-RECOVERY": StatusFail},
		},
		// The replacement crash-loops: the watch records restarts.
		"replacement restarted (crash loop)": {
			fx: func(f *fixture) {
				setPods(f, map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0, "deleted": true},
					map[string]any{"name": fxPodNew, "uid": fxUIDNew, "restarts": 3})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C14",
		},
		// The replacement's restarts were not observed: never assumed zero.
		"replacement restarts unknown": {
			fx: func(f *fixture) {
				setPods(f, map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0, "deleted": true},
					map[string]any{"name": fxPodNew, "uid": fxUIDNew})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C14",
		},
		// The crashed pod was never seen terminated.
		"crashed pod not terminated": {
			fx: func(f *fixture) {
				setPods(f, map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0},
					map[string]any{"name": fxPodNew, "uid": fxUIDNew, "restarts": 0})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C13",
		},
		// The controller's crashed pod is not the one the watch saw deleted.
		"crashed pod identity mismatch": {
			edit: func(f *fixture, m, fault, conf, j map[string]any) {
				def033Journal(f, j)
				j["target_identity"] = "00000000-dead-4000-8000-000000000000"
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C13",
		},
		// Two replacement pods (no single, attributable replacement).
		"two replacement pods": {
			fx: func(f *fixture) {
				setPods(f, map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0, "deleted": true},
					map[string]any{"name": fxPodNew, "uid": fxUIDNew, "restarts": 0},
					map[string]any{"name": fxTarget + "-5f6d7c8b9-qqqqq", "uid": "11111111-0000-4000-8000-000000000000", "restarts": 0})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C14",
		},
		// No replacement pod at all in the watch.
		"no replacement pod": {
			fx: func(f *fixture) {
				setPods(f, map[string]any{"name": fxPodTarget, "uid": fxUIDCrashed, "restarts": 0, "deleted": true})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C14",
		},
		// The replacement is Ready and up but receives no traffic in the
		// judged recovery window (not in the request path).
		"replacement serves no traffic": {
			stage: func(t *testing.T, f *fixture, dir string) {
				p := filepath.Join(dir, "prometheus-export", "http_requests_total.json")
				editJSON(t, p, func(m map[string]any) {
					for _, r := range m["data"].(map[string]any)["result"].([]any) {
						rm := r.(map[string]any)
						if rm["metric"].(map[string]any)["pod"] != fxPodNew {
							continue
						}
						var last any
						for _, pv := range rm["values"].([]any) {
							p := pv.([]any)
							if p[0].(float64) > f.recStart-1 {
								p[1] = last
							} else {
								last = p[1]
							}
						}
					}
				})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C15",
		},
		// The replacement goes down inside the recovery window.
		"replacement down in the recovery window": {
			stage: func(t *testing.T, f *fixture, dir string) {
				editJSON(t, filepath.Join(dir, "prometheus-export", "up.json"), func(m map[string]any) {
					for _, r := range m["data"].(map[string]any)["result"].([]any) {
						rm := r.(map[string]any)
						if rm["metric"].(map[string]any)["pod"] != fxPodNew {
							continue
						}
						for _, pv := range rm["values"].([]any) {
							if ts := pv.([]any)[0].(float64); ts > f.recStart+10 && ts < f.recStart+20 {
								pv.([]any)[1] = "0"
							}
						}
					}
				})
			},
			checks: map[string]string{"Q01-RECOVERY": StatusFail, "Q01-POST-RECOVERY": StatusFail}, cond: "C14",
		},
		// The crashed pod still reports in the recovery window.
		"crashed pod still reporting": {
			fx:     func(f *fixture) { f.extraPods = []string{fxPodTarget} },
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C13",
		},
		// Missing telemetry is never a PASS.
		"no Prometheus export": {
			fx:     func(f *fixture) { f.noExport = true },
			checks: map[string]string{"Q01-RECOVERY": StatusFail, "Q01-TELEMETRY": StatusMissing}, cond: "C13",
		},
		"no scrape timestamps": {
			fx:     func(f *fixture) { f.noScrapes = true },
			checks: map[string]string{"Q01-RECOVERY": StatusFail, "Q01-RECOVERY-WINDOW": StatusMissing}, cond: "C14",
		},
		"no log capture diagnostics pods": {
			fx:     func(f *fixture) { delete(f.diag, "pods") },
			checks: map[string]string{"Q01-RECOVERY": StatusFail}, cond: "C13",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := def033()
			if c.fx != nil {
				c.fx(f)
			}
			var edit func(m, fault, conf, j map[string]any)
			if c.edit != nil {
				edit = func(m, fault, conf, j map[string]any) { c.edit(f, m, fault, conf, j) }
			}
			dir := def033Build(t, f, edit)
			if c.stage != nil {
				c.stage(t, f, dir)
			}
			v := Evaluate(v3Input(dir, f01, v3Tolerances()))
			if v.Outcome == OutcomePass || v.Established() {
				raw, _ := json.MarshalIndent(v, "", " ")
				t.Fatalf("PASS:\n%s", raw)
			}
			for id, st := range c.checks {
				if got := check(v, id); got.Status != st {
					t.Errorf("%s %s (want %s): %s", id, got.Status, st, got.Detail)
				}
			}
			if c.cond != "" {
				if r := check(v, "Q01-RECOVERY"); !strings.Contains(r.Detail, c.cond+" ") {
					t.Errorf("Q01-RECOVERY does not name %s: %q", c.cond, r.Detail)
				}
			}
		})
	}
}

// The pre-registered F01 recovery criterion (template option, a tightening):
// the replacement serving errors fails the target's own non-2xx bound in the
// judged recovery window (in a real world the target is a small share of the
// namespace's traffic, so the namespace-wide post-recovery stationarity
// alone may not see a partial failure; lr-case-p29: svc-012 was 7.4 %).
func TestQ01V3PodCrashRecoveryCriterion(t *testing.T) {
	tol := v3Tolerances()
	in := func(dir string) Input {
		x := v3Input(dir, f01, tol)
		fam := x.Tolerances.Families[f01]
		fam.Recovery = []Criterion{{Metric: MetricTargetNon2xxDelta, Op: OpAtMost, Value: 0.05}}
		x.Tolerances.Families = map[string]FamilyThresholds{f01: fam}
		return x
	}
	ok := def033()
	v := Evaluate(in(def033Build(t, ok, nil)))
	want(t, v, OutcomePass, "Q01-FAMILY-RECOVERY", StatusPass)
	bad := def033()
	bad.errorRPS, bad.errorUntil = 1, bad.recEnd // 10 % of the target's requests fail
	v = Evaluate(in(def033Build(t, bad, nil)))
	want(t, v, OutcomeReject, "Q01-FAMILY-RECOVERY", StatusFail)
}

// C1: only a pre-registered actuator, and only one the exception knows.
func TestQ01V3ActuatorMustBePreregistered(t *testing.T) {
	dir := def033Build(t, def033(), nil)
	tol := v3Tolerances()
	tol.AnchoredRecovery.Actuators = []string{"F-BAD-DEPLOY"}
	tol.Families = map[string]FamilyThresholds{f01: v2Families[f01], "F-BAD-DEPLOY": v2Families["F-BAD-DEPLOY"]}
	if err := tol.Validate(); err == nil {
		t.Fatal("an anchored_recovery for F-BAD-DEPLOY validated")
	}
	in := v3Input(dir, f01, v3Tolerances())
	in.Tolerances.AnchoredRecovery = &AnchoredRecovery{Actuators: []string{"F-BAD-DEPLOY"}, MaxEffectAfterRemovalSeconds: 90, ConfirmationEvidence: ConfirmationRecorded}
	v := Evaluate(in)
	if v.Established() || check(v, "Q01-TOL").Status != StatusMissing {
		t.Fatalf("%+v", check(v, "Q01-TOL"))
	}
	// A record naming F-POD-CRASH judges no other actuator's disagreement:
	// an error-rate journal NOT_OBSERVED keeps v2's FAIL and detail exactly.
	f := newFixture()
	f.journal = map[string]any{"recovery": "RECOVERY_NOT_OBSERVED"}
	d := f.build(t)
	v2 := Evaluate(v3Input(d, fxActuator, v2Tolerances(20)))
	v3 := Evaluate(v3Input(d, fxActuator, v3Tolerances()))
	if !reflect.DeepEqual(v2.Checks, v3.Checks) || v3.Outcome != OutcomeReject {
		t.Fatalf("v2 %+v\nv3 %+v", v2.Checks, v3.Checks)
	}
}

// Every v2 outcome without a queue excess or an anchored disagreement is
// identical under v3: the same checks, statuses, details and values; only
// the contract and schema strings differ.
func TestQ01V3EqualsV2WithoutAnException(t *testing.T) {
	type stage struct {
		family string
		dir    string
	}
	var stages []stage
	add := func(family string, f *fixture) {
		dir := f.build(t)
		if family != fxActuator {
			dir = familyBuild(t, f, family)
		}
		stages = append(stages, stage{family, dir})
	}
	add(fxActuator, newFixture())
	bd := newFixture()
	add("F-BAD-DEPLOY", bd)
	pc := newFixture()
	pc.errorRPS, pc.podReplaced = 0, true
	add(f01, pc)
	for _, fam := range latencyFamilies {
		add(fam, latencyCase(fam, newFixture().cleared+1, "0.5", "0.25"))
	}
	for _, fam := range []string{"F-KAFKA-CONSUMER-SLOWDOWN", "F-RABBIT-CONSUMER-SLOWDOWN"} {
		q := newFixture()
		q.errorRPS = 0
		add(fam, q)
	}
	// v2 FAILs and MISSINGs that the exceptions never touch.
	ttl := newFixture()
	ttl.journal = map[string]any{"recovery": "RECOVERY_NOT_OBSERVED"}
	add(fxActuator, ttl)
	persist := newFixture()
	persist.errorUntil = persist.recEnd
	add(fxActuator, persist)
	harness := newFixture()
	harness.manifest = map[string]any{"decision": map[string]any{"disposition": "TRAINABLE", "recovery_class": "RECOVERY_INCOMPLETE"}}
	add(fxActuator, harness)
	noScr := newFixture()
	noScr.noScrapes = true
	add(fxActuator, noScr)
	for _, s := range stages {
		v2 := Evaluate(v3Input(s.dir, s.family, v2Tolerances(20)))
		for _, x := range []Tolerances{v3Tolerances(), func() Tolerances { t := v3Tolerances(); t.QueueDrain.RequireConsumption = boolPtr(true); return t }()} {
			v3 := Evaluate(v3Input(s.dir, s.family, x))
			if v2.Outcome != v3.Outcome || !reflect.DeepEqual(v2.Checks, v3.Checks) || !reflect.DeepEqual(v2.Reasons, v3.Reasons) {
				a, _ := json.MarshalIndent(v2, "", " ")
				b, _ := json.MarshalIndent(v3, "", " ")
				t.Fatalf("%s: v2 and v3 differ:\n%s\n%s", s.family, a, b)
			}
			if v3.Contract != ContractV3 || v3.Schema != VerdictSchemaV3 {
				t.Fatalf("%s: %s %s", s.family, v3.Contract, v3.Schema)
			}
		}
	}
}

// Missing recovery evidence under v3 stays INCONCLUSIVE or REJECT, never
// PASS (the exception never fills in missing telemetry).
func TestQ01V3MissingRecoveryEvidenceIsNeverPass(t *testing.T) {
	for name, fx := range map[string]func(f *fixture){
		"no duration bound": func(f *fixture) { f.slow = []slowSpan{{svc: fxTarget, from: f.applied, to: f.recEnd, le: "+Inf"}} },
		"recovery series gap": func(f *fixture) {
			f.metricGapName, f.metricGap = "http_requests_total", [2]float64{f.recStart + 5, f.recEnd}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := def033()
			fx(f)
			v := Evaluate(v3Input(def033Build(t, f, nil), f01, v3Tolerances()))
			if v.Established() || v.Outcome == OutcomePass {
				t.Fatalf("%s: PASS", name)
			}
		})
	}
}

// Record refusals and identities.
func TestQ01V3ToleranceRefusals(t *testing.T) {
	if err := withFamilies(v3Tolerances(), fxActuator).Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Tolerances){
		"no member":                 func(x *Tolerances) { x.AnchoredRecovery, x.QueueDrain = nil, nil },
		"no recovery observation":   func(x *Tolerances) { x.RecoveryObservation = nil },
		"v2 with anchored_recovery": func(x *Tolerances) { x.Schema, x.Contract, x.QueueDrain = TolerancesSchemaV2, ContractV2, nil },
		"v2 with queue_drain":       func(x *Tolerances) { x.Schema, x.Contract, x.AnchoredRecovery = TolerancesSchemaV2, ContractV2, nil },
		"v1 with a member": func(x *Tolerances) {
			x.Schema, x.Contract, x.RecoveryObservation, x.QueueDrain = TolerancesSchemaV1, ContractV1, nil, nil
		},
		"v3 schema, v2 contract":           func(x *Tolerances) { x.Contract = ContractV2 },
		"inferred confirmation":            func(x *Tolerances) { x.AnchoredRecovery.ConfirmationEvidence = "INFERRED_FROM_PINNED_HARNESS" },
		"no confirmation evidence":         func(x *Tolerances) { x.AnchoredRecovery.ConfirmationEvidence = "" },
		"no actuator":                      func(x *Tolerances) { x.AnchoredRecovery.Actuators = nil },
		"actuator twice":                   func(x *Tolerances) { x.AnchoredRecovery.Actuators = []string{f01, f01} },
		"actuator without a family":        func(x *Tolerances) { delete(x.Families, f01) },
		"unknown actuator":                 func(x *Tolerances) { x.AnchoredRecovery.Actuators = []string{fxActuator} },
		"zero effect bound":                func(x *Tolerances) { x.AnchoredRecovery.MaxEffectAfterRemovalSeconds = 0 },
		"NaN effect bound":                 func(x *Tolerances) { x.AnchoredRecovery.MaxEffectAfterRemovalSeconds = math.NaN() },
		"infinite effect bound":            func(x *Tolerances) { x.AnchoredRecovery.MaxEffectAfterRemovalSeconds = math.Inf(1) },
		"drain = skew":                     func(x *Tolerances) { x.QueueDrain.DrainSeconds = 1 },
		"drain > offset":                   func(x *Tolerances) { x.QueueDrain.DrainSeconds = 21 },
		"NaN drain":                        func(x *Tolerances) { x.QueueDrain.DrainSeconds = math.NaN() },
		"infinite drain":                   func(x *Tolerances) { x.QueueDrain.DrainSeconds = math.Inf(1) },
		"consumption unstated":             func(x *Tolerances) { x.QueueDrain.RequireConsumption = nil },
		"unsigned":                         func(x *Tolerances) { x.Status = "UNSIGNED_DRAFT" },
		"no approver":                      func(x *Tolerances) { x.PreregisteredBy = "" },
		"v3 offset not exceeding the skew": func(x *Tolerances) { x.RecoveryObservation.StartOffsetSeconds = 1; x.QueueDrain.DrainSeconds = 1 },
	} {
		x := withFamilies(v3Tolerances(), fxActuator)
		ar, qd, ro := *x.AnchoredRecovery, *x.QueueDrain, *x.RecoveryObservation
		x.AnchoredRecovery, x.QueueDrain, x.RecoveryObservation = &ar, &qd, &ro
		edit(&x)
		if err := x.Validate(); err == nil {
			t.Errorf("%s: validated", name)
		}
		in := input(newFixture().build(t))
		in.Tolerances = x
		if v := Evaluate(in); v.Established() {
			t.Errorf("%s: PASS with a refused record", name)
		}
	}
	for _, raw := range []string{
		`{"schema":"arena.d9.q01-tolerances.v3","anchored_recovery":{"actuators":["F-POD-CRASH"],"harness_revisions":["x"]}}`,
		`{"schema":"arena.d9.q01-tolerances.v3","queue_drain":{"drain_seconds":20,"require_consumption":true,"tail_seconds":3}}`,
	} {
		if _, err := ParseTolerances([]byte(raw)); err == nil || !strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("unknown v3 field accepted: %v", err)
		}
	}
	if !KnownContract(ContractV3) || VerdictSchemaOf(ContractV3) != VerdictSchemaV3 || VerdictSchemaOf(ContractV2) != VerdictSchemaV2 ||
		ContractV3 != "arena.d9.q01.v3" || TolerancesSchemaV3 != "arena.d9.q01-tolerances.v3" || VerdictSchemaV3 != "arena.d9.q01-verdict.v3" {
		t.Fatal("v3 identities")
	}
}

// The UNSIGNED draft templates (Q01_C13_TEMPLATES, colon-separated) are
// refused as they stand and valid with only the human fields filled.
func TestQ01V3TemplatesValidExceptTheHumanFields(t *testing.T) {
	paths := os.Getenv("Q01_C13_TEMPLATES")
	if paths == "" {
		t.Skip("Q01_C13_TEMPLATES not set")
	}
	for _, p := range strings.Split(paths, ":") {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseTolerances(raw); err == nil {
			t.Fatalf("%s: the UNSIGNED template validated as it stands", p)
		} else if strings.Contains(err.Error(), "unknown field") {
			t.Fatalf("%s: %v", p, err)
		}
		var x Tolerances
		if err := json.Unmarshal(raw, &x); err != nil {
			t.Fatal(err)
		}
		x.Status, x.PreregisteredBy, x.PreregisteredAt = StatusPreregistered, "Template Check", "2026-10-24T00:00:00Z"
		if err := x.Validate(); err != nil {
			t.Fatalf("%s is not valid apart from the human fields: %v", p, err)
		}
		t.Logf("%s valid apart from the human fields", filepath.Base(p))
	}
}
