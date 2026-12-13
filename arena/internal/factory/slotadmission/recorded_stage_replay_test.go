package slotadmission_test

// Historical replay of the 13 recorded Gate-A stages (build b630a719, revision
// 4cb1e758, cluster 5e5e0006) that c3_gate_qualified.py reported QUALIFIED
// (per a closure report not included in this repository). testdata/recorded-stages holds
// read-only copies of each stage's seal and the five documents the
// predicate reads; PROVENANCE.json records source path and sha256.
//
// This proves only that the Go port agrees with c3 on the historical
// evidence when given the historical binding, and that the same evidence
// is refused for any other candidate. It is not a live qualification.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/slotadmission"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

type provenance struct {
	Stages []struct {
		Stage           string                `json:"stage"`
		Actuator        string                `json:"actuator"`
		Files           map[string]string     `json:"files"`
		ReceiptSHA256   string                `json:"receipt_sha256_reported"`
		SealSHA256      string                `json:"evidence_seal_sha256_reported"`
		BindingReported qualification.Binding `json:"binding_reported"`
	} `json:"stages"`
}

func loadDay8(t *testing.T) provenance {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "recorded-stages", "PROVENANCE.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p provenance
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Stages) != 13 {
		t.Fatalf("%d Day 8 stages, want 13", len(p.Stages))
	}

	return p
}

func TestDay8HistoricalReplay(t *testing.T) {
	p := loadDay8(t)
	families := map[string]bool{}
	for _, st := range p.Stages {
		st := st
		t.Run(st.Stage, func(t *testing.T) {
			docs := map[string][]byte{}
			for rel, want := range st.Files {
				b, err := os.ReadFile(filepath.Join("testdata", "recorded-stages", st.Stage, filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				if sha(b) != want {
					t.Fatalf("%s/%s does not match its provenance sha256", st.Stage, rel)
				}
				docs[rel] = b
			}
			if sha(docs[slotadmission.DocSeal]) != st.SealSHA256 {
				t.Fatalf("seal sha256 differs from the reported evidence seal")
			}
			env, err := slotadmission.PackSlotReceipt(docs)
			if err != nil {
				t.Fatal(err)
			}

			// The historical binding, read from the stage itself.
			var ab struct {
				Binding struct {
					Family         string           `json:"family"`
					ActuatorID     string           `json:"actuator_id"`
					Params         map[string]int64 `json:"params"`
					TargetIdentity struct {
						World string `json:"world_bundle_sha256"`
					} `json:"target_identity"`
				} `json:"binding"`
			}
			var tg struct {
				Target struct{ Kind, Deployment, Slot string } `json:"target"`
			}
			var rc struct {
				IssuedAt time.Time `json:"issued_at"`
			}
			for p, v := range map[string]any{slotadmission.DocAttemptBinding: &ab, slotadmission.DocTarget: &tg, slotadmission.ReceiptDoc(st.Actuator): &rc} {
				if err := json.Unmarshal(docs[p], v); err != nil {
					t.Fatal(err)
				}
			}
			rb := st.BindingReported
			hist := slotadmission.Binding{BuildSHA256: rb.Build.ExecutableSHA256, GoVersion: rb.Build.GoVersion, Revision: rb.Build.VCSRevision,
				VCSModified: rb.Build.VCSModified, KubeContext: rb.Environment.KubeContext, ClusterUID: rb.Environment.ClusterUID,
				WorldBundleSHA256: ab.Binding.TargetIdentity.World, ActuatorID: ab.Binding.ActuatorID, Family: ab.Binding.Family,
				Target: slotadmission.Target{Kind: tg.Target.Kind, Service: tg.Target.Deployment, Slot: tg.Target.Slot}, Params: ab.Binding.Params}
			pol := slotadmission.DefaultPolicy()
			pol.AllowProviderUnverified = true
			v := slotadmission.Admit(env, hist, pol, rc.IssuedAt.Add(time.Minute))
			expect(t, v, q, "")
			if v.QualificationReceiptSHA256 != st.ReceiptSHA256 || v.SealSHA256 != st.SealSHA256 {
				t.Fatalf("verdict receipt/seal %s/%s, reported %s/%s", v.QualificationReceiptSHA256, v.SealSHA256, st.ReceiptSHA256, st.SealSHA256)
			}
			families[hist.ActuatorID] = true

			// None transfers to a new candidate: another build, revision or
			// cluster refuses it, and so does age on any later day.
			d9 := hist
			d9.BuildSHA256, d9.Revision, d9.ClusterUID, d9.KubeContext = synBuild, synRev, synUID, synContext
			expect(t, slotadmission.Admit(env, d9, pol, rc.IssuedAt.Add(time.Minute)), g02, "G02", "other build", "other revision", "other cluster")
			expect(t, slotadmission.Admit(env, hist, pol, synNow), g02, "G02", "stale")
			// Nor to another world on the same candidate.
			other := hist
			other.WorldBundleSHA256 = synWorld
			expect(t, slotadmission.Admit(env, other, pol, rc.IssuedAt.Add(time.Minute)), g02, "G02", "world bundle")
			// The registry-disabled families stay refused under the default policy.
			if fam, _ := slotadmission.FamilyFor(hist.ActuatorID); fam.RegistryState == "IMPLEMENTED_UNVERIFIED" {
				expect(t, slotadmission.Admit(env, hist, slotadmission.DefaultPolicy(), rc.IssuedAt.Add(time.Minute)), g02, "G02", "IMPLEMENTED_UNVERIFIED")
			}
		})
	}
	if len(families) != 9 {
		t.Fatalf("historical replay covered %d families, want 9", len(families))
	}
}
