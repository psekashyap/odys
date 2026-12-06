package slotadmission_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

const (
	q   = slotadmission.GateAQualified
	g01 = slotadmission.NotQualified
	g02 = slotadmission.BindingMismatch
	g03 = slotadmission.Forged
)

// SYNTHETIC happy path for every one of the nine families.
func TestSyntheticQualifiedHappyPathAllNineFamilies(t *testing.T) {
	for _, sf := range synFamilies {
		t.Run(sf.id, func(t *testing.T) {
			want := synWant(t, sf.id)
			s := newStage(t, want, synIssued)
			env := s.envelope()
			v := slotadmission.Admit(env, want, policyFor(sf.id), synNow)
			expect(t, v, q, "")
			if v.ReceiptSHA256 != sha(env) || v.QualificationReceiptSHA256 != sha(s.docs[s.receiptPath()]) ||
				v.SealSHA256 != sha(s.docs[slotadmission.DocSeal]) || v.AttemptID != attemptFor(want) {
				t.Fatalf("verdict identities wrong: %+v", v)
			}
			// Deterministic.
			if v2 := slotadmission.Admit(env, want, policyFor(sf.id), synNow); v2.State != v.State || v2.ReceiptSHA256 != v.ReceiptSHA256 {
				t.Fatal("Admit is not deterministic")
			}
		})
	}
}

func TestEmptyReceiptIsNotQualified(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	expect(t, slotadmission.Admit(nil, want, slotadmission.DefaultPolicy(), synNow), g01, "G01", "no slot Gate-A receipt")
	expect(t, slotadmission.Admit([]byte("  \n"), want, slotadmission.DefaultPolicy(), synNow), g01, "G01")
}

// ---- forged / non-canonical / projection-only (G03) ----

func TestForgedAndNonCanonical(t *testing.T) {
	id := actuator.ActuatorRedisLatency
	want := synWant(t, id)
	pol := slotadmission.DefaultPolicy()
	cases := []struct {
		name string
		mut  func(s *stage) []byte
		sub  string
	}{
		{"receipt_tampered_after_seal", func(s *stage) []byte {
			s.docs[s.receiptPath()] = bytes.Replace(s.docs[s.receiptPath()], []byte(`"value": 300`), []byte(`"value": 301`), 1)
			return s.envelope()
		}, "changed after sealing"},
		{"receipt_reindented_and_resealed", func(s *stage) []byte {
			var m map[string]any
			_ = json.Unmarshal(s.docs[s.receiptPath()], &m)
			b, _ := json.MarshalIndent(m, "", "    ")
			s.docs[s.receiptPath()] = append(b, '\n')
			s.reseal()
			return s.envelope()
		}, "canonical"},
		{"receipt_evidence_edited_and_resealed", func(s *stage) []byte {
			s.docs[s.receiptPath()] = bytes.Replace(s.docs[s.receiptPath()], []byte(`"status": "RECOVERED"`), []byte(`"status": "NOT_OBSERVED"`), 1)
			s.reseal()
			return s.envelope()
		}, "canonical validation"},
		{"result_doc_tampered_after_seal", func(s *stage) []byte {
			s.edit(slotadmission.DocResult, func(m map[string]any) { m["note"] = "x" })
			return s.envelope()
		}, "changed after sealing"},
		{"envelope_garbage", func(s *stage) []byte { return []byte("{not json") }, "not a slot Gate-A receipt envelope"},
		{"envelope_unknown_field", func(s *stage) []byte {
			return bytes.Replace(s.envelope(), []byte(`"schema"`), []byte(`"extra": 1, "schema"`), 1)
		}, "not a slot Gate-A receipt envelope"},
		{"envelope_wrong_schema", func(s *stage) []byte {
			return bytes.Replace(s.envelope(), []byte(slotadmission.SlotReceiptSchema), []byte("arena.day9.slot-gate-a.receipt.v0"), 1)
		}, "schema"},
		{"envelope_reindented", func(s *stage) []byte {
			var m map[string]any
			_ = json.Unmarshal(s.envelope(), &m)
			b, _ := json.MarshalIndent(m, "", "\t")
			return append(b, '\n')
		}, "canonical encoding"},
		{"envelope_trailing_content", func(s *stage) []byte { return append(s.envelope(), []byte("{}")...) }, "trailing"},
		{"unexpected_document", func(s *stage) []byte {
			s.docs["qual/extra.json"] = []byte("{}\n")
			s.reseal()
			return s.envelope()
		}, "unexpected document"},
		{"two_receipts", func(s *stage) []byte {
			s.docs[slotadmission.ReceiptDoc(actuator.ActuatorServiceLatency)] = s.docs[s.receiptPath()]
			s.reseal()
			return s.envelope()
		}, "2 qualification receipts"},
		{"receipt_filed_under_other_id", func(s *stage) []byte {
			s.docs[slotadmission.ReceiptDoc(actuator.ActuatorServiceLatency)] = s.docs[s.receiptPath()]
			delete(s.docs, s.receiptPath())
			s.reseal()
			return s.envelope()
		}, "is filed as"},
		{"step_log_names_other_receipt", func(s *stage) []byte {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				for _, st := range m["steps"].([]any) {
					if st.(map[string]any)["name"] == "RECEIPT" {
						st.(map[string]any)["sha256"] = strings.Repeat("ab", 32)
					}
				}
			})
			s.reseal()
			return s.envelope()
		}, "is not this receipt"},
		{"attempt_id_not_receipt_episode", func(s *stage) []byte {
			other := "gatea-" + strings.Repeat("cd", 32)
			s.edit(slotadmission.DocAttemptBinding, func(m map[string]any) {
				m["attempt_id"] = other
				m["binding"].(map[string]any)["attempt_id"] = other
			})
			s.reseal()
			return s.envelope()
		}, "is not the receipt's qualification episode"},
		{"target_ref_inconsistent", func(s *stage) []byte {
			s.edit(slotadmission.DocTarget, func(m map[string]any) { m["ref"] = "target/other" })
			s.reseal()
			return s.envelope()
		}, "target document ref"},
		{"world_identity_step_disagrees", func(s *stage) []byte {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				m["steps"].([]any)[0].(map[string]any)["world_bundle_sha256"] = strings.Repeat("44", 32)
			})
			s.reseal()
			return s.envelope()
		}, "WORLD_IDENTITY step world bundle"},
		{"seal_malformed", func(s *stage) []byte {
			s.docs[slotadmission.DocSeal] = []byte("not a seal\n")
			return s.envelope()
		}, "seal unreadable"},
		{"seal_path_escape", func(s *stage) []byte {
			s.docs[slotadmission.DocSeal] = append(s.docs[slotadmission.DocSeal], []byte(strings.Repeat("0", 64)+"  ../outside\n")...)
			return s.envelope()
		}, "seal unreadable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStage(t, want, synIssued)
			expect(t, slotadmission.Admit(c.mut(s), want, pol, synNow), g03, "G03", c.sub)
		})
	}
}

func TestFutureIssuedReceiptIsForged(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	s := newStage(t, want, synNow.Add(10*time.Minute))
	expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g03, "G03", "after now")
	// Within skew is fine.
	s = newStage(t, want, synNow.Add(30*time.Second))
	expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), q, "")
}

func TestProjectionOnlyEncodingsAreForged(t *testing.T) {
	id := actuator.ActuatorServiceLatency
	want := synWant(t, id)
	pol := slotadmission.DefaultPolicy()

	t.Run("bare_compact_receipt", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		expect(t, slotadmission.Admit(compact(t, s.docs[s.receiptPath()]), want, pol, synNow), g03, "G03", "projection-only")
	})
	t.Run("compact_receipt_inside_resealed_envelope", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		s.docs[s.receiptPath()] = compact(t, s.docs[s.receiptPath()])
		s.reseal()
		expect(t, slotadmission.Admit(s.envelope(), want, pol, synNow), g03, "G03", "projection-only")
	})
	t.Run("compact_envelope", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		expect(t, slotadmission.Admit(compact(t, s.envelope()), want, pol, synNow), g03, "G03", "projection-only")
	})
	// A bare canonical receipt is genuine but binds no world or target.
	t.Run("bare_canonical_receipt", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		expect(t, slotadmission.Admit(s.docs[s.receiptPath()], want, pol, synNow), g02, "G02", "binds no world bundle or target")
	})
}

// ---- stale or other binding (G02) ----

func TestStaleAndOtherBindingAreMismatch(t *testing.T) {
	id := actuator.ActuatorServiceLatency
	cases := []struct {
		name string
		got  func(b *slotadmission.Binding)
		sub  string
	}{
		{"other_build", func(b *slotadmission.Binding) { b.BuildSHA256 = strings.Repeat("9", 64) }, "other build"},
		{"other_revision", func(b *slotadmission.Binding) { b.Revision = strings.Repeat("8", 40) }, "other revision"},
		{"vcs_modified_true", func(b *slotadmission.Binding) { b.VCSModified = true }, "vcs_modified=true"},
		{"other_cluster_uid", func(b *slotadmission.Binding) { b.ClusterUID = "11111111-2222-3333-4444-555555555555" }, "other cluster"},
		{"other_kube_context", func(b *slotadmission.Binding) { b.KubeContext = "kind-arena-day6" }, "kube context"},
		{"other_go_version", func(b *slotadmission.Binding) { b.GoVersion = "go1.22.11" }, "go version"},
		{"other_world_bundle", func(b *slotadmission.Binding) { b.WorldBundleSHA256 = strings.Repeat("5", 64) }, "world bundle"},
		{"other_target_service", func(b *slotadmission.Binding) { b.Target.Service = "svc-013" }, "qualified target"},
		{"other_params", func(b *slotadmission.Binding) { b.Params = map[string]int64{"latency_ms": 1500} }, "params"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := synWant(t, id)
			got := synWant(t, id)
			c.got(&got)
			s := newStage(t, got, synIssued)
			expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g02, "G02", c.sub)
		})
	}
}

func TestOtherTargetSlotAndKind(t *testing.T) {
	want := synWant(t, actuator.ActuatorRedisLatency)
	got := synWant(t, actuator.ActuatorRedisLatency)
	got.Target.Slot = "d1"
	expect(t, slotadmission.Admit(newStage(t, got, synIssued).envelope(), want, slotadmission.DefaultPolicy(), synNow), g02, "G02", "qualified target")
}

func TestOtherActuatorOrFamily(t *testing.T) {
	// The stage qualified F-SERVICE-LATENCY; the slot wants F-ERROR-RATE on
	// the same service.
	got := synWant(t, actuator.ActuatorServiceLatency)
	want := synWant(t, actuator.ActuatorErrorRate)
	want.Target = got.Target
	expect(t, slotadmission.Admit(newStage(t, got, synIssued).envelope(), want, slotadmission.DefaultPolicy(), synNow), g02, "G02",
		"receipt qualifies actuator", "attempt binding qualifies family")

	// Family name that is not the actuator's family: refused at preflight.
	w := synWant(t, actuator.ActuatorServiceLatency)
	w.Family = "SERVICE_ERROR"
	expect(t, slotadmission.Admit(newStage(t, synWant(t, actuator.ActuatorServiceLatency), synIssued).envelope(), w, slotadmission.DefaultPolicy(), synNow),
		g02, "G02", "is not the family of")

	// Family label in the stage disagrees with the slot.
	s := newStage(t, synWant(t, actuator.ActuatorServiceLatency), synIssued)
	s.edit(slotadmission.DocAttemptBinding, func(m map[string]any) { m["binding"].(map[string]any)["family"] = "REDIS_SLOW" })
	s.reseal()
	expect(t, slotadmission.Admit(s.envelope(), synWant(t, actuator.ActuatorServiceLatency), slotadmission.DefaultPolicy(), synNow), g02, "G02", "qualifies family")
}

// R11b regression: a missing param must never default. The stage ran
// F-ERROR-RATE at the live default 500000 ppm; a slot binding that omits
// error_ppm is refused, and a slot that wants 50000 is refused too.
func TestMissingParamNeverDefaults(t *testing.T) {
	id := actuator.ActuatorErrorRate
	got := synWant(t, id)
	got.Params = map[string]int64{"error_ppm": 500000}
	env := newStage(t, got, synIssued).envelope()

	missing := synWant(t, id)
	missing.Params = map[string]int64{}
	expect(t, slotadmission.Admit(env, missing, slotadmission.DefaultPolicy(), synNow), g02, "G02", `missing declared param "error_ppm"`, "no default")
	missing.Params = nil
	expect(t, slotadmission.Admit(env, missing, slotadmission.DefaultPolicy(), synNow), g02, "G02", "no default")

	expect(t, slotadmission.Admit(env, synWant(t, id), slotadmission.DefaultPolicy(), synNow), g02, "G02", "params")

	// A two-param family missing one of its params.
	pg := synWant(t, actuator.ActuatorPostgresLock)
	pgEnv := newStage(t, pg, synIssued).envelope()
	pg.Params = map[string]int64{"hold_ms": 240000}
	expect(t, slotadmission.Admit(pgEnv, pg, slotadmission.DefaultPolicy(), synNow), g02, "G02", `missing declared param "lock_rows"`)

	// Out-of-bound and unknown params in the want.
	bad := synWant(t, id)
	bad.Params = map[string]int64{"error_ppm": 0}
	expect(t, slotadmission.Admit(env, bad, slotadmission.DefaultPolicy(), synNow), g02, "G02", "outside its declared bound")
	bad.Params = map[string]int64{"error_ppm": 50000, "extra_knob": 1}
	expect(t, slotadmission.Admit(env, bad, slotadmission.DefaultPolicy(), synNow), g02, "G02", "does not declare")
}

func TestExpiredAge(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	pol := slotadmission.DefaultPolicy()
	old := newStage(t, want, synNow.Add(-pol.MaxAge-time.Second)).envelope()
	expect(t, slotadmission.Admit(old, want, pol, synNow), g02, "G02", "stale")
	edge := newStage(t, want, synNow.Add(-pol.MaxAge)).envelope()
	expect(t, slotadmission.Admit(edge, want, pol, synNow), q, "")
}

func TestPreflightRefusals(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	env := newStage(t, want, synIssued).envelope()

	dirty := want
	dirty.VCSModified = true
	expect(t, slotadmission.Admit(env, dirty, slotadmission.DefaultPolicy(), synNow), g02, "G02", "dirty candidate")

	for name, mut := range map[string]func(b *slotadmission.Binding){
		"no_build":         func(b *slotadmission.Binding) { b.BuildSHA256 = "" },
		"no_go_version":    func(b *slotadmission.Binding) { b.GoVersion = "" },
		"no_revision":      func(b *slotadmission.Binding) { b.Revision = "" },
		"no_context":       func(b *slotadmission.Binding) { b.KubeContext = "" },
		"no_cluster":       func(b *slotadmission.Binding) { b.ClusterUID = "" },
		"no_world":         func(b *slotadmission.Binding) { b.WorldBundleSHA256 = "" },
		"unknown_actuator": func(b *slotadmission.Binding) { b.ActuatorID = "F-NO-SUCH" },
		"wrong_kind":       func(b *slotadmission.Binding) { b.Target.Kind = "redis" },
		"no_service":       func(b *slotadmission.Binding) { b.Target.Service = "" },
		"slot_on_workload": func(b *slotadmission.Binding) { b.Target.Slot = "d0" },
	} {
		t.Run(name, func(t *testing.T) {
			w := synWant(t, actuator.ActuatorServiceLatency)
			mut(&w)
			expect(t, slotadmission.Admit(env, w, slotadmission.DefaultPolicy(), synNow), g02, "G02")
		})
	}

	expect(t, slotadmission.Admit(env, want, slotadmission.Policy{}, synNow), g02, "G02", "max_age")
	expect(t, slotadmission.Admit(env, want, slotadmission.Policy{MaxAge: time.Hour, MaxFutureSkew: time.Hour}, synNow), g02, "G02", "max_future_skew")

	// Redis without a datastore slot.
	r := synWant(t, actuator.ActuatorRedisLatency)
	r.Target.Slot = ""
	expect(t, slotadmission.Preflight(r, slotadmission.DefaultPolicy()), g02, "G02", "datastore slot")
}

// The three IMPLEMENTED_UNVERIFIED families stay refused under the default
// policy even with a (synthetic) QUALIFIED receipt.
func TestUnverifiedFamiliesRefusedByDefault(t *testing.T) {
	for _, id := range []string{actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency} {
		want := synWant(t, id)
		env := newStage(t, want, synIssued).envelope()
		expect(t, slotadmission.Admit(env, want, slotadmission.DefaultPolicy(), synNow), g02, "G02", "IMPLEMENTED_UNVERIFIED")
	}
}

// ---- NOT_QUALIFIED (G01) ----

func TestNotQualifiedEvidence(t *testing.T) {
	id := actuator.ActuatorServiceLatency
	want := synWant(t, id)
	cases := []struct {
		name string
		mut  func(s *stage)
		sub  string
	}{
		{"result_not_complete", func(s *stage) { s.edit(slotadmission.DocResult, func(m map[string]any) { m["result"] = "ABORTED" }) }, "did not complete cleanly"},
		{"guard_not_exited", func(s *stage) {
			s.edit(slotadmission.DocResult, func(m map[string]any) { m["guard"].(map[string]any)["outcome"] = "BREACH" })
		}, "did not complete cleanly"},
		{"cleanup_unverified", func(s *stage) {
			s.edit(slotadmission.DocResult, func(m map[string]any) { delete(m["guard"].(map[string]any), "cleanup_verified") })
		}, "did not complete cleanly"},
		{"namespace_presence_missing", func(s *stage) {
			s.edit(slotadmission.DocResult, func(m map[string]any) { delete(m, "namespace_present_after") })
		}, "did not complete cleanly"},
		{"namespace_still_present", func(s *stage) {
			s.edit(slotadmission.DocResult, func(m map[string]any) { m["namespace_present_after"] = true })
		}, "did not complete cleanly"},
		{"steps_not_done", func(s *stage) {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				st := m["steps"].([]any)
				m["steps"] = st[:len(st)-1]
			})
		}, "DONE/0"},
		{"done_exit_nonzero", func(s *stage) {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				st := m["steps"].([]any)
				st[len(st)-1].(map[string]any)["exit"] = 3
			})
		}, "DONE/0"},
		{"done_exit_missing", func(s *stage) {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				st := m["steps"].([]any)
				delete(st[len(st)-1].(map[string]any), "exit")
			})
		}, "DONE/0"},
		{"no_receipt_step", func(s *stage) {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) {
				st := m["steps"].([]any)
				m["steps"] = append(append([]any{}, st[:2]...), st[3:]...)
			})
		}, "no RECEIPT step"},
		{"no_world_identity_step", func(s *stage) {
			s.edit(slotadmission.DocQualSteps, func(m map[string]any) { m["steps"] = m["steps"].([]any)[1:] })
		}, "no WORLD_IDENTITY step"},
		{"result_missing", func(s *stage) { delete(s.docs, slotadmission.DocResult) }, "qualification evidence missing"},
		{"target_missing", func(s *stage) { delete(s.docs, slotadmission.DocTarget) }, "qualification evidence missing"},
		{"receipt_missing", func(s *stage) { delete(s.docs, s.receiptPath()) }, "qualification evidence missing"},
		{"attempt_binding_has_no_binding", func(s *stage) {
			s.edit(slotadmission.DocAttemptBinding, func(m map[string]any) { delete(m, "binding") })
		}, "has no binding"},
		{"steps_unreadable", func(s *stage) { s.docs[slotadmission.DocQualSteps] = []byte("{\"steps\": 7}\n") }, "unreadable"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStage(t, want, synIssued)
			c.mut(s)
			s.reseal()
			expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g01, "G01", c.sub)
		})
	}

	t.Run("unsealed", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		delete(s.docs, slotadmission.DocSeal)
		expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g01, "G01", "not sealed")
	})
	t.Run("document_not_covered_by_seal", func(t *testing.T) {
		s := newStage(t, want, synIssued)
		lines := strings.Split(strings.TrimSpace(string(s.docs[slotadmission.DocSeal])), "\n")
		var kept []string
		for _, l := range lines {
			if !strings.HasSuffix(l, slotadmission.DocResult) {
				kept = append(kept, l)
			}
		}
		s.docs[slotadmission.DocSeal] = []byte(strings.Join(kept, "\n") + "\n")
		expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g01, "G01", "not covered by")
	})
}

// A forged finding outranks a mismatch, which outranks NOT_QUALIFIED.
func TestSeverityOrdering(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	got := want
	got.WorldBundleSHA256 = strings.Repeat("6", 64)
	s := newStage(t, got, synIssued)
	s.edit(slotadmission.DocResult, func(m map[string]any) { m["result"] = "ABORTED" })
	s.reseal()
	v := slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow)
	expect(t, v, g02, "G02", "world bundle", "did not complete cleanly")
	if !strings.HasPrefix(v.Reasons[0], "G02") {
		t.Fatalf("reasons not worst-first: %v", v.Reasons)
	}
	s.edit(slotadmission.DocTarget, func(m map[string]any) { m["ref"] = "target/other" })
	s.reseal()
	expect(t, slotadmission.Admit(s.envelope(), want, slotadmission.DefaultPolicy(), synNow), g03, "G03", "target document ref")
}

// ---- stage directory and the Qualifier seam ----

func TestAdmitStageDir(t *testing.T) {
	want := synWant(t, actuator.ActuatorRedisLatency)
	pol := slotadmission.DefaultPolicy()

	dir := t.TempDir()
	s := newStage(t, want, synIssued)
	// An extra sealed file outside the required set (Day 8 stages seal
	// logs and exports too) is verified on disk but not carried.
	s.docs["export.log"] = []byte("synthetic\n")
	s.reseal()
	s.writeDir(dir)
	expect(t, slotadmission.AdmitStageDir(dir, want, pol, synNow), q, "")

	if err := os.WriteFile(filepath.Join(dir, "export.log"), []byte("changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := slotadmission.LoadStageDir(dir, want.ActuatorID); !errors.Is(err, slotadmission.ErrStageSealMismatch) {
		t.Fatalf("tampered stage dir: %v", err)
	}
	expect(t, slotadmission.AdmitStageDir(dir, want, pol, synNow), g03, "G03", "seal does not verify")

	if err := os.Remove(filepath.Join(dir, slotadmission.DocSeal)); err != nil {
		t.Fatal(err)
	}
	if _, err := slotadmission.LoadStageDir(dir, want.ActuatorID); !errors.Is(err, slotadmission.ErrStageUnsealed) {
		t.Fatalf("unsealed stage dir: %v", err)
	}
	expect(t, slotadmission.AdmitStageDir(dir, want, pol, synNow), g01, "G01", "not sealed")

	expect(t, slotadmission.AdmitStageDir(t.TempDir(), want, pol, synNow), g01, "G01")

	// A stage that qualified another actuator, admitted for this one.
	other := synWant(t, actuator.ActuatorServiceLatency)
	odir := t.TempDir()
	newStage(t, other, synIssued).writeDir(odir)
	w := other
	w.ActuatorID, w.Family, w.Params = actuator.ActuatorErrorRate, "SERVICE_ERROR", map[string]int64{"error_ppm": 50000}
	expect(t, slotadmission.AdmitStageDir(odir, w, pol, synNow), g02, "G02", "receipt qualifies actuator")
}

type fakeQualifier struct {
	calls int
	stage *stage
	err   error
}

func (f *fakeQualifier) Qualify(_ context.Context, req slotadmission.Request) error {
	f.calls++
	if f.stage != nil {
		f.stage.writeDir(req.EvidenceDir)
	}

	return f.err
}

func TestRunSlotSingleAttemptNoRetry(t *testing.T) {
	want := synWant(t, actuator.ActuatorServiceLatency)
	pol := slotadmission.DefaultPolicy()
	now := func() time.Time { return synNow }

	// Offline wiring: NotExecuted always yields G01.
	v := slotadmission.RunSlot(context.Background(), slotadmission.NotExecuted{}, slotadmission.Request{Want: want, EvidenceDir: t.TempDir()}, pol, now)
	expect(t, v, g01, "G01", "NOT_EXECUTED")

	fq := &fakeQualifier{stage: newStage(t, want, synIssued)}
	expect(t, slotadmission.RunSlot(context.Background(), fq, slotadmission.Request{Want: want, EvidenceDir: t.TempDir()}, pol, now), q, "")
	if fq.calls != 1 {
		t.Fatalf("qualifier called %d times", fq.calls)
	}

	// Complete-looking evidence but the stage reported an error: never qualifies, never retried.
	fq = &fakeQualifier{stage: newStage(t, want, synIssued), err: errors.New("guard breach")}
	expect(t, slotadmission.RunSlot(context.Background(), fq, slotadmission.Request{Want: want, EvidenceDir: t.TempDir()}, pol, now), g01, "G01", "did not complete")
	if fq.calls != 1 {
		t.Fatalf("qualifier retried: %d calls", fq.calls)
	}

	// Preflight refusal: the qualifier is never called.
	bad := want
	bad.Params = nil
	fq = &fakeQualifier{}
	expect(t, slotadmission.RunSlot(context.Background(), fq, slotadmission.Request{Want: bad, EvidenceDir: t.TempDir()}, pol, now), g02, "G02")
	if fq.calls != 0 {
		t.Fatal("qualifier called after a preflight refusal")
	}
	expect(t, slotadmission.RunSlot(context.Background(), nil, slotadmission.Request{Want: want}, pol, now), g01, "G01", "no Qualifier")
}

// R11b legacy path (Phase 2 review): a qualification run without a Gate-A
// attempt identity (legacy operator path, episode "ep-qualify", where
// live defaults may fill a missing param) can never produce admissible E2
// evidence: its attempt identity is refused (G03), and a defaulted param
// would in any case differ from the slot's explicit params (G02).
func TestLegacyEpQualifyRunIsNeverAdmissible(t *testing.T) {
	id := actuator.ActuatorErrorRate
	got := synWant(t, id)
	got.Params = map[string]int64{"error_ppm": 500000}
	env := newStageAttempt(t, got, synIssued, "ep-qualify").envelope()
	expect(t, slotadmission.Admit(env, synWant(t, id), slotadmission.DefaultPolicy(), synNow), g03, "G03", "not a Gate-A attempt identity", "params")
	sameParams := got
	expect(t, slotadmission.Admit(env, sameParams, slotadmission.DefaultPolicy(), synNow), g03, "G03", "not a Gate-A attempt identity")
}
