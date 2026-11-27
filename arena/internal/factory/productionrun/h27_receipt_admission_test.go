package productionrun

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/targetedcanary"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var r4GateBuild = qualification.BuildIdentity{ExecutableSHA256: "7b7e5f9536c0e375a5c34e87acf4077ccbc4ab9a9dc1d703d8efe6e12b8e41f9", VCSRevision: "046c0d82ac2904d63b0921e0694a1d8327a0ab84", GoVersion: "go1.22.12"}
var r4Pins = map[string]string{
	"F-PG-LOCK-CONTENTION": "d5d657461ac139f5dd3a67d897baaeddabff3056347a3cb31396e65558efebec",
	"F-SERVICE-LATENCY":    "2c69d1c129204eff8d4dc5cd756854fdf381093cdbc9f789c2b9f1f0875d846e",
	"F-REDIS-LATENCY":      "71f5ff051c7222c658167fa39db544df0771fccfadec4c694288b403ca64d3fd",
	"F-ERROR-RATE":         "db178f8e180fa37c7d1ec3e95a5955235da4c3917ef9e3084e82c91dff9fc83f",
}

func r4Harness(t *testing.T) (*harness, func(*Config)) {
	t.Helper()
	h := fullHarness(t)
	raw, err := os.ReadFile("testdata/r4/SEALED-PARAMETERS.json")
	if err != nil {
		t.Fatal(err)
	}
	params, err := production.DecodeSealedParameters(raw, h.s)
	if err != nil {
		t.Fatal(err)
	}
	h.params = &params
	h.auth.SealedParametersSHA256 = params.SHA256
	h.auth.Runtime = production.Runtime{GeneratorSHA: r4GateBuild.VCSRevision, ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime", ArenaImageDigest: "sha256:09bf593b732f3d01d2107d820d229b30cd1e7f1f406827cfc7984aa820652b31"}
	h.auth.Binaries.ArenaGateSHA256 = r4GateBuild.ExecutableSHA256
	h.auth.GateAReceipts = map[string]string{}
	h.auth.QualificationReceipts = map[string]string{}
	for _, f := range params.Params.Families {
		raw, err := os.ReadFile(filepath.Join("testdata/r4", f.ActuatorID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if hx2(raw) != r4Pins[f.ActuatorID] {
			t.Fatal("original R4 fixture hash changed", f.ActuatorID)
		}
		if err := os.Chmod(filepath.Join(h.recDir, f.ActuatorID+".json"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(h.recDir, f.ActuatorID+".json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		h.auth.GateAReceipts[f.ActuatorID] = f.ReceiptSHA256
		h.auth.QualificationReceipts[f.ActuatorID] = r4Pins[f.ActuatorID]
	}
	h.raw, _ = json.Marshal(h.auth)
	h.sha = hx2(h.raw)
	// The canary authority names the authorized R4 gate (Day 9 A1: the
	// controller now refuses a canary authority that is not the authorized
	// binaries, A7-F13).
	r4Canary := testCanary
	r4Canary.ArenaGateSHA256 = r4GateBuild.ExecutableSHA256
	h.sim = NewSim(h.s, h.auth.Runtime, r4Canary)
	cfg := func(c *Config) {
		c.Runtime = h.auth.Runtime
		c.Binaries = h.auth.Binaries
		c.GateBuild = r4GateBuild
		c.Canary = r4Canary
	}
	return h, cfg
}

func TestH27OriginalR4FourFamilyProductionAdmission(t *testing.T) {
	h, cfg := r4Harness(t)
	res, err := h.run(48, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Closed) != 48 {
		t.Fatal(res)
	}
	seen := map[string]int{}
	for _, g := range h.state().Gens {
		if g.Selected.FaultFamily != "" {
			seen[g.Selected.FaultFamily]++
		}
	}
	for _, f := range allFamilies {
		if seen[f] == 0 {
			t.Fatal("family never admitted", f)
		}
		t.Logf("%s canonical credential admitted by production controller %d times", f, seen[f])
	}
}

func TestH27CompactProjectionAndInvalidCredentialsStopBeforeStart(t *testing.T) {
	for _, name := range []string{"compact-projection", "wrong-raw-hash", "wrong-projection-hash", "wrong-id", "wrong-definition", "wrong-environment", "wrong-executable", "wrong-go-version", "wrong-source", "dirty-build", "missing-canonical-pin", "missing-receipt"} {
		t.Run(name, func(t *testing.T) {
			h, cfg := r4Harness(t)
			sched, err := production.Derive(production.DeriveInput{Sealed: h.s, Runtime: h.auth.Runtime, Params: h.params, Epoch: 1, Judge: fakeJudge{}})
			if err != nil {
				t.Fatal(err)
			}
			var first production.Slot
			for _, s := range sched.Slots {
				if s.Fault != nil && s.Runnable() {
					first = s
					break
				}
			}
			if first.Fault == nil {
				t.Fatal("no fault fixture")
			}
			id := first.Fault.ActuatorID
			p := filepath.Join(h.recDir, id+".json")
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			mutated := false
			switch name {
			case "compact-projection":
				var b bytes.Buffer
				_ = json.Compact(&b, raw)
				raw = b.Bytes()
				mutated = true
			case "wrong-raw-hash":
				h.auth.QualificationReceipts[id] = strings.Repeat("0", 64)
			case "wrong-projection-hash":
				raw = bytes.Replace(raw, []byte(`"qualification_episode_id": "`), []byte(`"qualification_episode_id": "other-`), 1)
				h.auth.QualificationReceipts[id] = hx2(raw)
			case "wrong-id":
				raw = bytes.Replace(raw, []byte(`"actuator_id": "`+id+`"`), []byte(`"actuator_id": "F-POD-CRASH"`), 1)
				mutated = true
			case "wrong-definition":
				var w struct {
					Definition string `json:"definition_sha256"`
				}
				_ = json.Unmarshal(raw, &w)
				raw = bytes.Replace(raw, []byte(w.Definition), []byte(strings.Repeat("0", 64)), 1)
				mutated = true
			case "wrong-environment":
				raw = bytes.Replace(raw, []byte("kind-arena-day6"), []byte("kind-other"), 1)
				mutated = true
			case "wrong-executable":
				raw = bytes.Replace(raw, []byte(r4GateBuild.ExecutableSHA256), []byte(strings.Repeat("0", 64)), 1)
				mutated = true
			case "wrong-go-version":
				raw = bytes.Replace(raw, []byte(r4GateBuild.GoVersion), []byte("go1.22.11"), 1)
				mutated = true
			case "wrong-source":
				raw = bytes.Replace(raw, []byte(r4GateBuild.VCSRevision), []byte(strings.Repeat("0", 40)), 1)
				mutated = true
			case "dirty-build":
				raw = bytes.Replace(raw, []byte(`"vcs_modified": false`), []byte(`"vcs_modified": true`), 1)
				mutated = true
			case "missing-canonical-pin":
				delete(h.auth.QualificationReceipts, id)
			case "missing-receipt":
				if err := os.Rename(p, p+".missing"); err != nil {
					t.Fatal(err)
				}
			}
			if name != "missing-receipt" {
				if err := os.WriteFile(p, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Repin semantic mutations, including their evidence projections, so
			// failures exercise canonical/definition/binding checks beyond raw hashes.
			if mutated {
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
			}
			h.raw, _ = json.Marshal(h.auth)
			h.sha = hx2(h.raw)
			if name == "compact-projection" || name == "missing-canonical-pin" {
				// Authorization also rejects conflation/missing raw identity before any
				// slot is selected. Direct preflight must independently refuse it.
				c := h.controller(cfg)
				if err := c.checkReceipt(first.Sequence, first, h.auth); err == nil {
					t.Fatal("invalid credential passed direct preflight")
				}
			}
			_, err = h.run(48, cfg)
			if err == nil {
				t.Fatal("invalid credential ran")
			}
			st := h.state()
			if st.NextSequence() > first.Sequence || h.sim.Runs[first.Sequence] != 0 {
				t.Fatalf("slot consumed: next=%d runs=%d", st.NextSequence(), h.sim.Runs[first.Sequence])
			}
			if g := st.Gen(first.Sequence); g != nil && (phaseOrder[g.Phase] >= phaseOrder[PhaseStarted] || g.Closed) {
				t.Fatalf("invalid credential reached START: %+v", g)
			}
			t.Logf("refused before START/slot consumption: %v", err)
		})
	}
}

func TestH27CanaryAndProductionQualificationContractsAgree(t *testing.T) {
	h, cfg := r4Harness(t)
	c := h.controller(cfg)
	for _, f := range h.params.Params.Families {
		raw, err := os.ReadFile(filepath.Join(h.recDir, f.ActuatorID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := targetedcanary.ValidateReceiptProjection(raw, f.ReceiptSHA256); err != nil {
			t.Fatal(err)
		}
		binding := qualification.Binding{Build: c.Cfg.GateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: h.params.Params.KubeContext, ClusterUID: h.params.Params.ClusterUID}}
		store, err := qualification.OpenStore(h.recDir, nil)
		if err != nil {
			t.Fatal(err)
		}
		reg, loaded, err := qualification.NewEpisodeRegistry(store, binding, actuator.Env{})
		if err != nil || len(loaded.Rejected) != 0 {
			t.Fatalf("%v %+v", err, loaded.Rejected)
		}
		if _, err := reg.SelectForEpisode(f.ActuatorID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestH27HistoricalCompactionReproducesFourFamilyFailure(t *testing.T) {
	h, cfg := r4Harness(t)
	dir := t.TempDir()
	binding := qualification.Binding{Build: r4GateBuild, Environment: qualification.EnvironmentIdentity{KubeContext: h.params.Params.KubeContext, ClusterUID: h.params.Params.ClusterUID}}
	for _, f := range h.params.Params.Families {
		raw, err := os.ReadFile(filepath.Join(h.recDir, f.ActuatorID+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatal(err)
		}
		// The historical controller accepted exactly these bytes and hashes.
		if hx2(compact.Bytes()) != h.auth.GateAReceipts[f.ActuatorID] {
			t.Fatal("historical raw-hash preflight would differ")
		}
		if _, err := qualification.ValidateReceipt(compact.Bytes(), f.ActuatorID, binding); err == nil {
			t.Fatal("compact projection became credential")
		}
		if err := os.WriteFile(filepath.Join(dir, f.ActuatorID+".json"), compact.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		c := h.controller(cfg)
		c.Cfg.ReceiptDir = dir
		slot := production.Slot{Fault: &production.SlotFault{Family: f.Family, ActuatorID: f.ActuatorID}}
		if err := c.checkReceipt(1, slot, h.auth); err == nil {
			t.Fatal("production preflight accepted projection")
		}
		t.Logf("%s historical projection hash accepted by old hash-only check, rejected by canonical and repaired preflight", f.Family)
	}
	store, err := qualification.OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, loaded, err := qualification.NewEpisodeRegistry(store, binding, actuator.Env{})
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Rejected) != 4 || len(loaded.QualifiedIDs()) != 0 {
		t.Fatalf("historical H27 registry rejection not reproduced: %+v", loaded)
	}
	for id := range r4Pins {
		if _, err := reg.SelectForEpisode(id); err == nil {
			t.Fatal("projection admitted by actual EPISODE_PLAN gate", id)
		}
	}
}

func TestH27RebuiltConsumerRefusesOriginalQualification(t *testing.T) {
	h, cfg := r4Harness(t)
	f := h.params.Params.Families[0]
	slot := production.Slot{Fault: &production.SlotFault{Family: f.Family, ActuatorID: f.ActuatorID}}
	for _, mutate := range []func(*Config){
		func(c *Config) { c.GateBuild.ExecutableSHA256 = strings.Repeat("c", 64) },
		func(c *Config) { c.GateBuild.GoVersion = "go1.22.11" },
		func(c *Config) { c.GateBuild.VCSRevision = strings.Repeat("c", 40) },
		func(c *Config) { c.GateBuild.VCSModified = true },
	} {
		c := h.controller(cfg)
		mutate(&c.Cfg)
		if err := c.checkReceipt(1, slot, h.auth); err == nil {
			t.Fatal("rebuilt/different consumer inherited original qualification")
		}
	}
}
