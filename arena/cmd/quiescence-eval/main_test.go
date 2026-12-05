package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/q01"
)

// The repository has no sealed Q01 stage directory under testdata (the q01
// package builds its fixtures in temporary directories), so this drives an
// empty stage with the repository's checked-in v2 tolerances fixture and
// proves the printed verdict is byte-for-byte q01.Evaluate's for the same
// input; flag validation is tested separately.
const fixtureTolerances = "../../../ops/factory/tests/fixtures/queue_c13/Q01-V2-TOLERANCES.json"

func args(stage string) []string {
	return []string{"-stage-dir", stage, "-gate-a-end", "2026-11-03T10:00:00Z", "-episode-id", "ep-0123456789abcdef0123", "-seed", "7",
		"-actuator", "F-BAD-DEPLOY", "-target-service", "svc-003", "-campaign-id", "C", "-cluster-uid", "u", "-tolerances", fixtureTolerances}
}

func TestRunPrintsExactlyQ01Evaluate(t *testing.T) {
	raw, err := os.ReadFile(fixtureTolerances)
	if err != nil {
		t.Skipf("tolerances fixture not readable: %v", err)
	}
	tol, err := q01.ParseTolerances(raw)
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run(args(stage), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	sum := sha256.Sum256(raw)
	want, _ := json.MarshalIndent(q01.Evaluate(q01.Input{StageDir: stage, GateAEnd: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC),
		EpisodeID: "ep-0123456789abcdef0123", Seed: 7, ActuatorID: "F-BAD-DEPLOY", TargetService: "svc-003", CampaignID: "C", ClusterUID: "u",
		Tolerances: tol, TolerancesSHA256: hex.EncodeToString(sum[:])}), "", "  ")
	if !bytes.Equal(out.Bytes(), append(want, '\n')) {
		t.Fatalf("output differs from q01.Evaluate:\n%s\nwant\n%s", out.Bytes(), want)
	}
	var v q01.Verdict
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Established() {
		t.Fatalf("an empty stage was established or unparsable: %v %+v", err, v)
	}
}

func TestRunRefusesBadFlags(t *testing.T) {
	stage := t.TempDir()
	badTol := filepath.Join(stage, "tol.json")
	if err := os.WriteFile(badTol, []byte(`{"unknown":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	drop := func(flag string) []string {
		a := args(stage)
		for i := range a {
			if a[i] == flag {
				return append(append([]string{}, a[:i]...), a[i+2:]...)
			}
		}
		t.Fatalf("no flag %s", flag)

		return nil
	}
	set := func(flag, v string) []string {
		a := args(stage)
		for i := range a {
			if a[i] == flag {
				a[i+1] = v
			}
		}

		return a
	}
	for name, a := range map[string][]string{
		"no stage":       drop("-stage-dir"),
		"no gate-a end":  drop("-gate-a-end"),
		"no episode":     drop("-episode-id"),
		"no actuator":    drop("-actuator"),
		"no target":      drop("-target-service"),
		"no campaign":    drop("-campaign-id"),
		"no cluster":     drop("-cluster-uid"),
		"no tolerances":  drop("-tolerances"),
		"bad gate-a end": set("-gate-a-end", "yesterday"),
		"bad seed":       set("-seed", "x"),
		"missing tol":    set("-tolerances", filepath.Join(stage, "absent.json")),
		"invalid tol":    set("-tolerances", badTol),
		"extra arg":      append(args(stage), "extra"),
		"unknown flag":   append(args(stage), "-threshold", "1"),
	} {
		var out, errOut bytes.Buffer
		if code := run(a, &out, &errOut); code != 2 || out.Len() != 0 || strings.TrimSpace(errOut.String()) == "" {
			t.Errorf("%s: exit %d stdout %q stderr %q", name, code, out.String(), errOut.String())
		}
	}
}

// v4Record is a valid contract v4 tolerances record (the v2 fixture record
// with the v4 members), bound to derivation d and policy p, stamped, and the
// I4 acceptance checks it states.
func v4Record(t *testing.T, d, p string) ([]byte, []map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(fixtureTolerances)
	if err != nil {
		t.Skipf("tolerances fixture not readable: %v", err)
	}
	tol, err := q01.ParseTolerances(raw)
	if err != nil {
		t.Fatal(err)
	}
	tol.Schema, tol.Contract = q01.TolerancesSchemaV4, q01.ContractV4
	tol.AnchoredRecovery, tol.QueueDrain = nil, nil
	tol.Shape = &q01.Shape{ScenarioShape: "E2", FaultCount: 1}
	tol.Derivation = &q01.Derivation{DerivationSHA256: d, PolicySHA256: p, FrozenAt: "2026-11-04T00:00:00Z"}
	var checks []map[string]any
	ids := make([]string, 0, len(tol.Families))
	for id := range tol.Families {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		f := tol.Families[id]
		for gi, group := range [][]q01.Criterion{f.Effect, f.Recovery} {
			for i := range group {
				c := &group[i]
				dir := map[string]string{q01.OpAtLeast: "increase", q01.OpAtMost: "decrease"}[c.Op]
				unit := q01.MechanismMetrics[c.Metric].Unit
				c.Check = &q01.CheckSpec{ID: fmt.Sprintf("%s.%s%d", id, []string{"effect", "recovery"}[gi], i), H0: "no effect", H1: "effect", Direction: dir,
					Test: q01.TestThreshold, Alpha: q01.AlphaAllocation{HolmFamily: "episode", FamilyAlpha: 0.05, RankRule: q01.RankRuleBonferroni},
					NRequired: q01.NRequired{Value: 1, Unit: unit}}
				checks = append(checks, map[string]any{"id": c.Check.ID, "metric": c.Metric, "h0": "no effect", "h1": "effect", "direction": dir,
					"role": []string{"effect", "recovery"}[gi], "criterion": map[string]any{"op": c.Op, "value": c.Value, "unit": "u"},
					"alpha_allocated": map[string]any{"holm_family": "episode", "family_alpha": 0.05, "rank_rule": q01.RankRuleBonferroni},
					"n_required":      map[string]any{"value": 1, "unit": unit, "formula": "f"}, "n_effective_rule": map[string]any{"method": "iid", "formula": "f", "inflation": 1}})
			}
		}
		tol.Families[id] = f
	}
	// m is the family's size (I4: each holm_family has exactly m checks).
	m := len(checks)
	for _, f := range tol.Families {
		for _, c := range append(append([]q01.Criterion{}, f.Effect...), f.Recovery...) {
			c.Check.Alpha.M, c.Check.Alpha.DesignAlpha = m, 0.05/float64(m)
		}
	}
	for _, ck := range checks {
		a := ck["alpha_allocated"].(map[string]any)
		a["m"], a["design_alpha"] = m, 0.05/float64(m)
	}
	out, err := json.Marshal(tol)
	if err != nil {
		t.Fatal(err)
	}

	return stamp(t, out), checks
}

// stamp sets content_sha256 = the canonical sha256 of the record without it.
func stamp(t *testing.T, raw []byte) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	delete(m, "content_sha256")
	b, _ := json.Marshal(m)
	sum, err := q01.CanonicalSHA256(b)
	if err != nil {
		t.Fatal(err)
	}
	m["content_sha256"] = sum
	out, _ := json.Marshal(m)

	return out
}

func writeContract(t *testing.T, dir, tolName string, tolRaw []byte, checks []map[string]any, d, p string, edit func(map[string]any)) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, tolName), tolRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(tolRaw)
	c := map[string]any{"schema": ContractSchema, "status": "FROZEN", "freeze_at": "2026-11-04T00:00:00Z",
		"lifecycle": map[string]any{"derivation": map[string]any{"at": "2026-11-03T23:30:00Z"}, "freeze": map[string]any{"at": "2026-11-04T00:00:00Z"}, "admission": nil},
		"policy_adoption": map[string]any{"policy_sha256": p, "status": "ADOPTED", "proposal": map[string]any{"id": "V2-SC-1-r6", "sha256": strings.Repeat("6", 64)},
			"adoption_record": map[string]any{"schema": "go-adopt", "sha256": strings.Repeat("7", 64)}, "decided_at": "2026-11-03T22:00:00Z"},
		"measurement_seal": map[string]any{"sealed_at": "2026-11-03T23:00:00Z", "stage_sums_sha256": strings.Repeat("5", 64)},
		"acceptance": map[string]any{"family_wise": map[string]any{"method": "bonferroni", "alpha": 0.05, "controlled": "Bonferroni over the family"},
			"tolerances": map[string]any{"path": tolName, "sha256": hex.EncodeToString(sum[:]),
				"schema": q01.TolerancesSchemaV4, "derivation_sha256": d, "policy_sha256": p}, "checks": checks}}
	if edit != nil {
		edit(c)
	}
	raw, _ := json.Marshal(c)
	sci, err := scientificSHA256(raw)
	if err != nil {
		t.Fatal(err)
	}
	c["scientific_sha256"] = sci
	raw, _ = json.Marshal(c)
	path := filepath.Join(dir, "contract.json")
	if err := os.WriteFile(path, stamp(t, raw), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// withContract is args with -contract and its scientific_sha256 pin (the pin
// is required); extra flags come last (a later -contract-sha256 wins).
func withContract(stage, contract string, extra ...string) []string {
	raw, _ := os.ReadFile(contract)
	sci, _ := scientificSHA256(raw)
	extra = append([]string{"-contract-sha256", sci}, extra...)
	a := args(stage)
	for i := range a {
		if a[i] == "-tolerances" {
			a = append(append([]string{}, a[:i]...), a[i+2:]...)

			break
		}
	}

	return append(append(a, "-contract", contract), extra...)
}

// The Go canonical hash reproduces the Python stamps and scientific_sha256
// of the frozen I4 example (ops/factory/v2/iface/examples).
func TestContractHashesMatchThePythonInterface(t *testing.T) {
	raw, err := os.ReadFile("../../../ops/factory/v2/iface/examples/experiment-contract.v2.json")
	if err != nil {
		t.Skipf("I4 example not readable: %v", err)
	}
	if err := q01.VerifyStamp(raw, "content_sha256"); err != nil {
		t.Fatal(err)
	}
	var c struct {
		Sci string `json:"scientific_sha256"`
	}
	_ = json.Unmarshal(raw, &c)
	if got, err := scientificSHA256(raw); err != nil || got != c.Sci {
		t.Fatalf("scientific_sha256 %s (%v), the example states %s", got, err, c.Sci)
	}
	cat, err := os.ReadFile("../../../ops/factory/v2/iface/examples/metric-catalogue.v1.json")
	if err != nil {
		t.Skipf("I10 example not readable: %v", err)
	}
	if err := q01.VerifyStamp(cat, "content_sha256"); err != nil {
		t.Fatal(err)
	}
	var m struct {
		Metrics map[string]struct {
			Compound bool `json:"compound_only"`
			V3       bool `json:"q01_v3_supported"`
		} `json:"metrics"`
	}
	_ = json.Unmarshal(cat, &m)
	if len(m.Metrics) != len(q01.MechanismMetrics) {
		t.Fatalf("I10 has %d metrics, the v4 catalogue %d", len(m.Metrics), len(q01.MechanismMetrics))
	}
	for name, e := range m.Metrics {
		spec, ok := q01.MechanismMetrics[name]
		if !ok || spec.Compound != e.Compound {
			t.Errorf("I10 %s: v4 catalogue entry %+v (present %v)", name, spec, ok)
		}
		if _, v3 := q01.Metrics[name]; v3 != e.V3 {
			t.Errorf("I10 %s q01_v3_supported %v, tolerances.go Metrics %v", name, e.V3, v3)
		}
	}
}

// -contract: the governing record is the one the contract pins, and the
// verdict is byte-for-byte q01.Evaluate's on it.
func TestRunContractModeUsesThePinnedV4Record(t *testing.T) {
	d, p := strings.Repeat("d", 64), strings.Repeat("e", 64)
	dir, stage := t.TempDir(), t.TempDir()
	rec, checks := v4Record(t, d, p)
	contract := writeContract(t, dir, "tol-v4.json", rec, checks, d, p, nil)
	var out, errOut bytes.Buffer
	if code := run(withContract(stage, contract), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	tol, err := q01.ParseTolerancesV4(rec)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rec)
	want, _ := json.MarshalIndent(q01.Evaluate(q01.Input{StageDir: stage, GateAEnd: time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC),
		EpisodeID: "ep-0123456789abcdef0123", Seed: 7, ActuatorID: "F-BAD-DEPLOY", TargetService: "svc-003", CampaignID: "C", ClusterUID: "u",
		Tolerances: tol, TolerancesSHA256: hex.EncodeToString(sum[:])}), "", "  ")
	if !bytes.Equal(out.Bytes(), append(want, '\n')) {
		t.Fatalf("output differs from q01.Evaluate:\n%s\nwant\n%s", out.Bytes(), want)
	}
	var v q01.Verdict
	if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Contract != q01.ContractV4 || v.Established() {
		t.Fatalf("%v %+v", err, v)
	}
	// -tolerances may name the pinned file itself (the path is optional and
	// outside the scientific view).
	adopted := writeContract(t, t.TempDir(), "tol-v4.json", rec, checks, d, p, func(c map[string]any) {
		delete(c["acceptance"].(map[string]any)["tolerances"].(map[string]any), "path")
		c["acceptance"].(map[string]any)["family_wise"] = map[string]any{"method": "bonferroni"}
	})
	if code := run(append(withContract(stage, adopted), "-tolerances", filepath.Join(dir, "tol-v4.json")), &bytes.Buffer{}, &errOut); code != 0 {
		t.Fatalf("adopted contract with -tolerances: %d %s", code, errOut.String())
	}
	b, err := readContract(contract, "")
	if err != nil {
		t.Fatal(err)
	}
	if code := run(withContract(stage, contract, "-contract-sha256", b.ScientificSHA256()), &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("the correct scientific_sha256 pin was refused: %d", code)
	}
}

func TestRunContractModeRefusals(t *testing.T) {
	d, p := strings.Repeat("d", 64), strings.Repeat("e", 64)
	stage := t.TempDir()
	v2raw, err := os.ReadFile(fixtureTolerances)
	if err != nil {
		t.Skipf("tolerances fixture not readable: %v", err)
	}
	good := func(t *testing.T, edit func(map[string]any)) string {
		rec, checks := v4Record(t, d, p)

		return writeContract(t, t.TempDir(), "tol.json", rec, checks, d, p, edit)
	}
	acc := func(c map[string]any) map[string]any { return c["acceptance"].(map[string]any) }
	cases := map[string]func(t *testing.T) []string{
		"a V1-science (v2) record via the contract": func(t *testing.T) []string {
			return withContract(stage, writeContract(t, t.TempDir(), "tol.json", v2raw, nil, d, p, func(c map[string]any) {
				acc(c)["tolerances"].(map[string]any)["schema"] = q01.TolerancesSchemaV2
			}))
		},
		"another derivation": func(t *testing.T) []string {
			rec, checks := v4Record(t, strings.Repeat("f", 64), p)

			return withContract(stage, writeContract(t, t.TempDir(), "tol.json", rec, checks, d, p, nil))
		},
		"another freeze": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["freeze_at"] = "2026-11-04T00:00:01Z" }))
		},
		"schema field": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { acc(c)["tolerances"].(map[string]any)["schema"] = q01.TolerancesSchemaV3 }))
		},
		"a check the contract does not state": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { acc(c)["checks"] = acc(c)["checks"].([]map[string]any)[1:] }))
		},
		"a check stated otherwise": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { acc(c)["checks"].([]map[string]any)[0]["h1"] = "another H1" }))
		},
		"another inflation": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				acc(c)["checks"].([]map[string]any)[0]["n_effective_rule"] = map[string]any{"inflation": 2}
			}))
		},
		"a DRAFT contract": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["status"] = "DRAFT" }))
		},
		"tolerances bytes changed after the pin": func(t *testing.T) []string {
			c := good(t, nil)
			rec, _ := v4Record(t, d, p)
			if err := os.WriteFile(filepath.Join(filepath.Dir(c), "tol.json"), append(rec, ' '), 0o600); err != nil {
				t.Fatal(err)
			}

			return withContract(stage, c)
		},
		"contract edited after its stamp": func(t *testing.T) []string {
			c := good(t, nil)
			raw, _ := os.ReadFile(c)
			if err := os.WriteFile(c, bytes.Replace(raw, []byte(`"FROZEN"`), []byte(`"ADMITTED"`), 1), 0o600); err != nil {
				t.Fatal(err)
			}

			return withContract(stage, c)
		},
		"scientific pin mismatch": func(t *testing.T) []string {
			return withContract(stage, good(t, nil), "-contract-sha256", strings.Repeat("0", 64))
		},
		"-tolerances not the contract's pinned record": func(t *testing.T) []string { return append(args(stage), "-contract", good(t, nil)) },
		"FROZEN with a PROPOSED policy": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["policy_adoption"].(map[string]any)["status"] = "PROPOSED" }))
		},
		"FROZEN without policy_adoption": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { delete(c, "policy_adoption") }))
		},
		"FROZEN without measurement_seal": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { delete(c, "measurement_seal") }))
		},
		"no adoption record": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { delete(c["policy_adoption"].(map[string]any), "adoption_record") }))
		},
		"decided at the freeze": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["policy_adoption"].(map[string]any)["decided_at"] = "2026-11-04T00:00:00Z" }))
		},
		"another policy sha": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				c["policy_adoption"].(map[string]any)["policy_sha256"] = strings.Repeat("8", 64)
			}))
		},
		"sealed at the freeze": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["measurement_seal"].(map[string]any)["sealed_at"] = "2026-11-04T00:00:00Z" }))
		},
		"sealed after the derivation": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["measurement_seal"].(map[string]any)["sealed_at"] = "2026-11-03T23:45:00Z" }))
		},
		"bonferroni family with a holm check": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				acc(c)["family_wise"] = map[string]any{"method": "bonferroni"}
				acc(c)["checks"].([]map[string]any)[0]["alpha_allocated"].(map[string]any)["rank_rule"] = "holm_stepdown"
			}))
		},
		"another rank rule": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				acc(c)["checks"].([]map[string]any)[0]["alpha_allocated"].(map[string]any)["rank_rule"] = "holm_stepdown"
			}))
		},
		"pin without contract": func(t *testing.T) []string { return append(args(stage), "-contract-sha256", strings.Repeat("0", 64)) },
		"wrong schema": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { c["schema"] = "odys.factory.v2.experiment-contract.v1" }))
		},
	}
	for name, mk := range cases {
		var out, errOut bytes.Buffer
		if code := run(mk(t), &out, &errOut); code != 2 || out.Len() != 0 {
			t.Errorf("%s: exit %d stdout %q stderr %q", name, code, out.String(), errOut.String())
		}
	}
}

// The FROZEN golden (I4 rev 1.3 iface/examples, SYNTHETIC): every rule
// holds, and the scientific_sha256 pin is its own.
func TestFrozenContractGolden(t *testing.T) {
	path := "../../../ops/factory/v2/iface/examples/experiment-contract.v2.FROZEN-SYNTHETIC.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the I4 FROZEN golden is missing: %v", err)
	}
	var c struct {
		Sci string `json:"scientific_sha256"`
	}
	_ = json.Unmarshal(raw, &c)
	b, err := readContract(path, c.Sci)
	if err != nil {
		t.Fatalf("the FROZEN golden was refused: %v", err)
	}
	if b.ScientificSHA256() != c.Sci || b.Schema() != q01.TolerancesSchemaV4 || len(b.CheckIDs()) == 0 {
		t.Fatalf("binding %+v", b)
	}
	// Breaking one rule of the golden is refused (decided_at at the freeze).
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["policy_adoption"].(map[string]any)["decided_at"] = m["freeze_at"]
	delete(m, "content_sha256")
	edited, _ := json.Marshal(m)
	sci, _ := scientificSHA256(edited)
	m["scientific_sha256"] = sci
	edited, _ = json.Marshal(m)
	p := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(p, stamp(t, edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readContract(p, ""); err == nil || !strings.Contains(err.Error(), "decided_at") {
		t.Fatalf("decided_at at the freeze: %v", err)
	}
}

// Review MINOR-1 / MINOR-2 / MINOR-3: the I4 rules -contract applies, the
// two-way check binding, and the required scientific pin.
func TestRunContractModeReviewRules(t *testing.T) {
	d, p := strings.Repeat("d", 64), strings.Repeat("e", 64)
	stage := t.TempDir()
	good := func(t *testing.T, edit func(map[string]any)) string {
		rec, checks := v4Record(t, d, p)

		return writeContract(t, t.TempDir(), "tol.json", rec, checks, d, p, edit)
	}
	acc := func(c map[string]any) map[string]any { return c["acceptance"].(map[string]any) }
	for name, mk := range map[string]func(t *testing.T) []string{
		"freeze.at is not freeze_at": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				c["lifecycle"].(map[string]any)["freeze"] = map[string]any{"at": "2026-11-03T23:59:00Z"}
			}))
		},
		"absolute tolerances path": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { acc(c)["tolerances"].(map[string]any)["path"] = "/etc/tol.json" }))
		},
		"no family_wise": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { delete(acc(c), "family_wise") }))
		},
		"empty rank_rule": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				acc(c)["checks"].([]map[string]any)[0]["alpha_allocated"].(map[string]any)["rank_rule"] = ""
			}))
		},
		"m is not the family size": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				for _, ck := range acc(c)["checks"].([]map[string]any) {
					ck["alpha_allocated"].(map[string]any)["m"] = 99
				}
			}))
		},
		"a contract effect check missing from the record": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				cks := acc(c)["checks"].([]map[string]any)
				extra := map[string]any{"id": "extra-effect", "metric": "target_non2xx_ratio_delta", "role": "effect",
					"alpha_allocated": map[string]any{"holm_family": "other", "family_alpha": 0.05, "m": 1, "design_alpha": 0.05, "rank_rule": "bonferroni"}}
				acc(c)["checks"] = append(cks, extra)
			}))
		},
		"role differs": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) { acc(c)["checks"].([]map[string]any)[0]["role"] = "recovery" }))
		},
		"histogram_resolution differs": func(t *testing.T) []string {
			return withContract(stage, good(t, func(c map[string]any) {
				acc(c)["checks"].([]map[string]any)[0]["histogram_resolution"] = map[string]any{"applies": true, "bounds_s": []float64{0.1, 0.5}}
			}))
		},
		"no scientific pin": func(t *testing.T) []string {
			a := withContract(stage, good(t, nil))
			for i := range a {
				if a[i] == "-contract-sha256" {
					return append(append([]string{}, a[:i]...), a[i+2:]...)
				}
			}
			t.Fatal("no pin")

			return nil
		},
	} {
		var out, errOut bytes.Buffer
		if code := run(mk(t), &out, &errOut); code != 2 || out.Len() != 0 {
			t.Errorf("%s: exit %d stdout %q stderr %q", name, code, out.String(), errOut.String())
		}
	}
}

// I4 1.7 binding: guard / on_fail both ways, contract guards <-> record
// guard_checks, structured disposition_rules.inconclusive.
func TestRunContractModeGuardBinding(t *testing.T) {
	d, p := strings.Repeat("d", 64), strings.Repeat("e", 64)
	stage := t.TempDir()
	acc := func(c map[string]any) map[string]any { return c["acceptance"].(map[string]any) }
	for name, edit := range map[string]func(map[string]any){
		"record-only on_fail INCONCLUSIVE (the contract says REJECT)": nil, // record edited below
		"a contract guard the record lacks": func(c map[string]any) {
			cks := acc(c)["checks"].([]map[string]any)
			acc(c)["checks"] = append(cks, map[string]any{"id": "gate-a-guard", "metric": "gate_a_departure", "role": "stationarity", "guard": true,
				"on_fail": "INCONCLUSIVE", "alpha_allocated": map[string]any{"holm_family": "guard", "family_alpha": 0.05, "m": 1, "design_alpha": 0.05, "rank_rule": "bonferroni"}})
		},
		"contract on_fail INCONCLUSIVE, record REJECT": func(c map[string]any) {
			acc(c)["checks"].([]map[string]any)[0]["on_fail"] = "INCONCLUSIVE"
		},
		"a per-check max_gap_s the record does not use": func(c map[string]any) {
			acc(c)["checks"].([]map[string]any)[0]["disposition_rules"] = map[string]any{"inconclusive": map[string]any{"max_gap_s": 999}}
		},
		"resolution bucket_width without histogram_resolution": func(c map[string]any) {
			acc(c)["checks"].([]map[string]any)[0]["disposition_rules"] = map[string]any{"inconclusive": map[string]any{"resolution": "bucket_width"}}
		},
	} {
		rec, checks := v4Record(t, d, p)
		if edit == nil {
			var m map[string]any
			_ = json.Unmarshal(rec, &m)
			for _, f := range m["families"].(map[string]any) {
				ef := f.(map[string]any)["effect"].([]any)
				ef[0].(map[string]any)["check"].(map[string]any)["on_fail"] = "INCONCLUSIVE"
				break
			}
			delete(m, "content_sha256")
			b, _ := json.Marshal(m)
			rec = stamp(t, b)
		}
		contract := writeContract(t, t.TempDir(), "tol.json", rec, checks, d, p, edit)
		var out, errOut bytes.Buffer
		if code := run(withContract(stage, contract), &out, &errOut); code != 2 || out.Len() != 0 {
			t.Errorf("%s: exit %d stdout %q stderr %q", name, code, out.String(), errOut.String())
		}
	}
}
