package compound

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/quiescence"
)

// approvedDir is the read-only LOCAL-RESEARCH-V1/approved mount (Q01C_APPROVED,
// default /approved in the pinned build container).
func approvedDir(t *testing.T) string {
	t.Helper()
	d := os.Getenv("Q01C_APPROVED")
	if d == "" {
		d = "/approved"
	}
	if _, err := os.Stat(d); err != nil {
		releaseSkip(t, "the signed records are not mounted (%v)", err)
	}

	return d
}

// TestQ01PackageUnchanged: q01c changes nothing in package q01 and q01
// knows exactly its own contracts. Until the Factory V2 merge it pinned q01
// byte for byte to the frozen C13 tree (build/54093e77443e). Package q01 is
// now F's (GEN-ENGINEERING-RULES 3: Q01 v4, gen-f 037054e, delta-2 review NO
// BLOCKER) and changes under F's own review; v1-v3 behaviour on the sealed
// C12/C13 stages is guarded by q01's own replay tests and by
// TestQ01CNonRetroactivity below. The byte pin is retired, not loosened:
// what q01c owns is that it never edits q01, which git ownership enforces,
// and that q01 never judges a q01c contract.
func TestQ01PackageUnchanged(t *testing.T) {
	if !quiescence.KnownContract(quiescence.ContractV3) || quiescence.KnownContract(Contract) || quiescence.KnownContract(ContractGeneric) {
		t.Error("q01 must know exactly its own contracts (never q01c)")
	}
	for _, f := range []string{"evaluate.go", "bounded_exceptions.go", "generalized.go", "prom.go", "tolerances.go", "canonical.go"} {
		if _, err := os.Stat(filepath.Join("..", "quiescence", f)); err != nil {
			t.Errorf("q01/%s: %v (q01c reuses q01's exported evaluator)", f, err)
		}
	}
}

// prom.go is a byte copy of q01/prom.go (only the package line differs).
func TestQ01CPromIsByteCopyOfQ01(t *testing.T) {
	a, err1 := os.ReadFile(filepath.Join("..", "quiescence", "prom.go"))
	b, err2 := os.ReadFile("prom.go")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if !bytes.HasPrefix(a, []byte("package quiescence\n")) || !bytes.HasPrefix(b, []byte("package compound\n")) ||
		!bytes.Equal(a[len("package quiescence\n"):], b[len("package compound\n"):]) {
		t.Fatal("q01c/prom.go is not a byte copy of q01/prom.go")
	}
}

// ReleaseGateEnv set to 1 (the r3 release recipe, F's) makes the sealed V1 replay MANDATORY: a missing roots or records
// mount FAILS instead of skipping, and the replay must cover exactly SealedV1Q01Verdicts verdicts (review MAJOR-1:
// 69/69 byte-identical on d8b73da + gen-d 5243357).
const (
	ReleaseGateEnv      = "ODYS_RELEASE_GATE"
	SealedV1Q01Verdicts = 69
)

func releaseGate() bool { return os.Getenv(ReleaseGateEnv) == "1" }

// releaseSkip skips, or under the release gate fails.
func releaseSkip(t *testing.T, format string, args ...any) {
	t.Helper()
	if releaseGate() {
		t.Fatalf("release gate ("+ReleaseGateEnv+"=1): "+format, args...)
	}
	t.Skipf(format, args...)
}

// TestQ01CNonRetroactivity replays every sealed C12/C13 Q01 verdict with the
// unchanged q01 (byte-identical, under the sealed verdict's own pinned v1,
// v2 or v3 record) and shows that q01c refuses every one of those
// single-fault (E2) stages. Inputs are derived from each sealed root as in
// q01's TestC13SealedE2Replay (copied pattern, replayInput). Roots:
// Q01C_ROOTS (default /roots); records: approvedDir.
func TestQ01CNonRetroactivity(t *testing.T) {
	approved := approvedDir(t)
	rootsDir := os.Getenv("Q01C_ROOTS")
	if rootsDir == "" {
		rootsDir = "/roots"
	}
	if _, err := os.Stat(rootsDir); err != nil {
		releaseSkip(t, "the sealed roots are not mounted (%v)", err)
	}
	records := map[string]quiescence.Tolerances{}
	for _, p := range []string{"Q01-TOLERANCES.json", "C12/Q01-V2-TOLERANCES.json", "C13/Q01-V3-TOLERANCES.json"} {
		raw, err := os.ReadFile(filepath.Join(approved, p))
		if err != nil {
			t.Fatal(err)
		}
		tol, err := quiescence.ParseTolerances(raw)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		records[shaHex(raw)] = tol
	}
	verdicts, _ := filepath.Glob(filepath.Join(rootsDir, "*", "evaluator-private", "P*", "q01", "Q01-VERDICT.json"))
	sort.Strings(verdicts)
	if len(verdicts) < 12 {
		t.Fatalf("%d sealed Q01 verdicts (the C12/C13 record has 12)", len(verdicts))
	}
	if releaseGate() && len(verdicts) != SealedV1Q01Verdicts {
		t.Fatalf("release gate: %d sealed Q01 verdicts under %s, the r3 gate replays exactly %d", len(verdicts), rootsDir, SealedV1Q01Verdicts)
	}
	rec := testRecord(t)
	contracts := map[string]int{}
	for _, vp := range verdicts {
		dir := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(vp))))
		c := filepath.Base(dir)
		in, verdictPath, err := replayInput(dir)
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		sealed, err := os.ReadFile(verdictPath)
		if err != nil {
			t.Fatal(err)
		}
		var sv quiescence.Verdict
		if err := json.Unmarshal(sealed, &sv); err != nil {
			t.Fatal(err)
		}
		tol, ok := records[sv.TolerancesSHA256]
		if !ok {
			t.Fatalf("%s: the sealed verdict's record %s is not an approved record", c, sv.TolerancesSHA256)
		}
		in.Tolerances, in.TolerancesSHA256 = tol, sv.TolerancesSHA256
		got, _ := json.MarshalIndent(quiescence.Evaluate(in), "", "  ")
		got = append(got, '\n')
		if !bytes.Equal(got, sealed) {
			t.Errorf("%s: the q01 replay under its own %s record is not byte-identical to the sealed verdict", c, sv.Contract)
		}
		contracts[sv.Contract+" "+sv.Outcome]++
		// q01c refuses the single-fault stage, whatever roots it is given.
		for _, roots := range [][2]Root{
			{{ActuatorID: ActuatorA, TargetService: in.TargetService, Params: map[string]float64{"latency_ms": 600}},
				{ActuatorID: ActuatorB, TargetService: "svc-zzz", Params: map[string]float64{"pod_count": 1}}},
			{{ActuatorID: in.ActuatorID, TargetService: in.TargetService, TargetSlot: in.TargetSlot}, {}},
		} {
			cv := Evaluate(Inputs{StageDir: in.StageDir, EpisodeID: in.EpisodeID, Seed: in.Seed, CampaignID: fxCampaign, ClusterUID: fxCluster,
				Scenario: Scenario, A: roots[0], B: roots[1], TolerancesRecord: rec, TolerancesSHA256: shaHex(rec)})
			if cv.Outcome != OutcomeReject || check(cv, "Q01C-ID").Status != StatusFail {
				t.Errorf("%s: q01c on the sealed E2 stage: %s, Q01C-ID %s", c, cv.Outcome, check(cv, "Q01C-ID").Status)
			}
		}
		t.Logf("%s %s %s: q01 replay byte-identical; q01c REJECT (Q01C-ID FAIL)", c, sv.Contract, sv.Outcome)
	}
	t.Logf("sealed verdicts replayed: %v", contracts)
}

// replayInput is q01's (sealed_stage_replay_test.go), copied: a sealed case's Q01
// input from its own ledger, root binding and stage.
func replayInput(dir string) (quiescence.Input, string, error) {
	type entry struct {
		Kind     string          `json:"kind"`
		At       time.Time       `json:"at"`
		Sequence int64           `json:"sequence"`
		Record   json.RawMessage `json:"record"`
	}
	ledgers, _ := filepath.Glob(filepath.Join(dir, "ledger", "*.jsonl"))
	sort.Strings(ledgers)
	var es []entry
	for _, p := range ledgers {
		f, err := os.Open(p)
		if err != nil {
			return quiescence.Input{}, "", err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var e entry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				f.Close()
				return quiescence.Input{}, "", err
			}
			es = append(es, e)
		}
		f.Close()
	}
	var in quiescence.Input
	var seq int64 = -1
	for _, e := range es {
		switch e.Kind {
		case "PRODUCTION_INIT":
			var r struct {
				CampaignID string `json:"campaign_id"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.CampaignID = r.CampaignID
		case "GATE_A_QUIESCENCE":
			var r struct {
				VerdictSHA256 string `json:"verdict_sha256"`
			}
			_ = json.Unmarshal(e.Record, &r)
			if r.VerdictSHA256 != "" {
				if seq >= 0 && seq != e.Sequence {
					return quiescence.Input{}, "", fmt.Errorf("more than one Q01-judged slot")
				}
				seq = e.Sequence
			}
		}
	}
	if seq < 0 {
		return quiescence.Input{}, "", fmt.Errorf("no Q01-judged slot in the ledger")
	}
	for _, e := range es {
		if e.Sequence != seq {
			continue
		}
		switch e.Kind {
		case "SLOT_SELECTED":
			var r struct {
				EpisodeID string `json:"episode_id"`
				Seed      int64  `json:"seed"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.EpisodeID, in.Seed = r.EpisodeID, r.Seed
		case "GATE_A_STARTED":
			var r struct {
				Binding struct {
					ActuatorID string
					Target     struct{ Service, Slot string }
				} `json:"binding"`
			}
			_ = json.Unmarshal(e.Record, &r)
			in.ActuatorID, in.TargetService, in.TargetSlot = r.Binding.ActuatorID, r.Binding.Target.Service, r.Binding.Target.Slot
		case "GATE_A_VERDICT":
			in.GateAEnd = e.At
		}
	}
	var rb struct {
		ClusterUID string `json:"cluster_uid"`
	}
	if err := readJSON(filepath.Join(dir, "D9-ROOT-BINDING.json"), &rb); err != nil {
		return quiescence.Input{}, "", err
	}
	in.ClusterUID = rb.ClusterUID
	slot := fmt.Sprintf("P%06d", seq)
	in.StageDir = filepath.Join(dir, "episodes", slot)
	worlds, _ := filepath.Glob(filepath.Join(in.StageDir, "run", "world-artifacts", "worlds", "*.json"))
	if len(worlds) != 1 {
		return quiescence.Input{}, "", fmt.Errorf("%d materialized worlds", len(worlds))
	}
	var w struct {
		WorldFiles map[string][]byte `json:"WorldFiles"`
	}
	if err := readJSON(worlds[0], &w); err != nil {
		return quiescence.Input{}, "", err
	}
	var world struct {
		Queues []json.RawMessage `json:"queues"`
	}
	if err := json.Unmarshal(w.WorldFiles["world.json"], &world); err != nil {
		return quiescence.Input{}, "", fmt.Errorf("sealed world.json: %w", err)
	}
	in.QueuesDeclared = len(world.Queues) > 0
	if in.EpisodeID == "" || in.ActuatorID == "" || in.GateAEnd.IsZero() || in.CampaignID == "" || in.ClusterUID == "" {
		return quiescence.Input{}, "", fmt.Errorf("incomplete sealed input %+v", in)
	}

	return in, filepath.Join(dir, "evaluator-private", slot, "q01", "Q01-VERDICT.json"), nil
}

// The reused constants equal the signed records, which are the pinned bytes.
func TestQ01CSignedValuesEqualTheSignedRecords(t *testing.T) {
	approved := approvedDir(t)
	load := func(p, pin string) quiescence.Tolerances {
		raw, err := os.ReadFile(filepath.Join(approved, p))
		if err != nil {
			t.Fatal(err)
		}
		if shaHex(raw) != pin {
			t.Fatalf("%s sha256 %s, pinned %s", p, shaHex(raw), pin)
		}
		tol, err := quiescence.ParseTolerances(raw)
		if err != nil {
			t.Fatal(err)
		}
		return tol
	}
	v3 := load("C13/Q01-V3-TOLERANCES.json", PinnedSources["Q01_V3_RECORD"])
	v2 := load("C12/Q01-V2-TOLERANCES.json", PinnedSources["Q01_V2_RECORD"])
	s := SignedV3
	for name, triple := range map[string][3]any{
		"telemetry": {s.Telemetry, v3.Telemetry, v2.Telemetry}, "timing": {s.Timing, v3.Timing, v2.Timing}, "baseline": {s.Baseline, v3.Baseline, v2.Baseline},
		"pre_injection": {s.PreInjection, v3.PreInjection, v2.PreInjection}, "post_recovery": {s.PostRecovery, v3.PostRecovery, v2.PostRecovery},
		"recovery_observation": {s.RecoveryObservation, *v3.RecoveryObservation, *v2.RecoveryObservation},
		"baseline_reference":   {s.BaselineReference, v3.BaselineReference, v2.BaselineReference},
		"F-SERVICE-LATENCY":    {s.Families[ActuatorA], v3.Families[ActuatorA], v2.Families[ActuatorA]},
	} {
		if !reflect.DeepEqual(triple[0], triple[1]) || !reflect.DeepEqual(triple[0], triple[2]) {
			t.Errorf("%s: q01c %+v, signed v3 %+v, signed v2 %+v", name, triple[0], triple[1], triple[2])
		}
	}
	if !reflect.DeepEqual(s.Families[ActuatorB], v3.Families[ActuatorB]) {
		t.Errorf("F-POD-CRASH: q01c %+v, signed v3 %+v", s.Families[ActuatorB], v3.Families[ActuatorB])
	}
	if b2 := v2.Families[ActuatorB]; !reflect.DeepEqual(b2.Effect, s.Families[ActuatorB].Effect) || !reflect.DeepEqual(b2.EffectWindow, s.Families[ActuatorB].EffectWindow) {
		t.Errorf("F-POD-CRASH effect differs from the signed v2 record")
	}
	if !reflect.DeepEqual(s.Anchored, *v3.AnchoredRecovery) {
		t.Errorf("anchored: q01c %+v, signed v3 %+v", s.Anchored, *v3.AnchoredRecovery)
	}
	if req := quiescence.AnchoredRecoveryCriteria[ActuatorB]; !reflect.DeepEqual(s.Families[ActuatorB].Recovery, []quiescence.Criterion{req}) {
		t.Errorf("member B's recovery is not v3's mandatory anchored criterion %+v", req)
	}
}

func readTemplate(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "ops", "factory", "compound", "q01c", name))
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func TestQ01CTemplatesUnsignedAndComplete(t *testing.T) {
	raw := readTemplate(t, "Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json")
	if _, err := ParseTolerances(raw); err == nil {
		t.Fatal("the UNSIGNED template validates as it stands")
	} else {
		for _, s := range []string{"status", "preregistered_by", "preregistered_at"} {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("the template's refusal does not name %s: %v", s, err)
			}
		}
		if strings.Count(err.Error(), "; ") != 2 {
			t.Errorf("the template is refused for more than its three human fields: %v", err)
		}
	}
	if _, err := ParseTolerances(testRecord(t)); err != nil {
		t.Fatalf("the completed template is refused: %v", err)
	}
	var c struct {
		Status             string `json:"status"`
		Contract           string `json:"contract"`
		TolerancesTemplate struct {
			SHA256 string `json:"sha256"`
		} `json:"tolerances_template"`
		Hypotheses map[string][]string `json:"hypotheses"`
		Clauses    []struct {
			ID     string `json:"id"`
			Check  string `json:"check"`
			Class  string `json:"class"`
			Reuse  string `json:"reuse"`
			Review bool   `json:"flag_for_review"`
		} `json:"clauses"`
	}
	if err := json.Unmarshal(readTemplate(t, "Q01C-CONTRACT.TEMPLATE.UNSIGNED.json"), &c); err != nil {
		t.Fatal(err)
	}
	if c.Status != "UNSIGNED" || c.Contract != Contract || c.TolerancesTemplate.SHA256 != shaHex(raw) {
		t.Errorf("contract template %s %s pins %s, the tolerance template is %s", c.Status, c.Contract, c.TolerancesTemplate.SHA256, shaHex(raw))
	}
	for _, h := range Hypotheses {
		if !reflect.DeepEqual(c.Hypotheses[h.ID], h.Checks) {
			t.Errorf("contract template hypothesis %s %v, code %v", h.ID, c.Hypotheses[h.ID], h.Checks)
		}
	}
	if len(c.Hypotheses) != len(Hypotheses) {
		t.Errorf("contract template has %d hypotheses, code %d", len(c.Hypotheses), len(Hypotheses))
	}
	covered := map[string]bool{}
	for _, cl := range c.Clauses {
		// "Q01C-APPLY-A/-B" covers Q01C-APPLY-A and Q01C-APPLY-B.
		parts := strings.Split(cl.Check, "/")
		stem := parts[0][:strings.LastIndex(parts[0], "-")]
		covered[parts[0]] = true
		for _, p := range parts[1:] {
			covered[stem+p] = true
		}
		switch cl.Class {
		case ClassObservation, ClassEffect, ClassIdentity:
		default:
			t.Errorf("clause %s class %q", cl.ID, cl.Class)
		}
		if !strings.HasPrefix(cl.Reuse, "DIRECT_REUSE") && !cl.Review {
			t.Errorf("clause %s is not a direct reuse and not flagged for review", cl.ID)
		}
	}
	for _, id := range RequiredChecks() {
		if !covered[id] {
			t.Errorf("no contract clause for %s", id)
		}
	}
	noise := readTemplate(t, "NOISE-SEALED-E2.json")
	if shaHex(noise) != PinnedSources["SEALED_NOISE_EVIDENCE"] {
		t.Errorf("NOISE-SEALED-E2.json sha256 %s, pinned %s", shaHex(noise), PinnedSources["SEALED_NOISE_EVIDENCE"])
	}
	var n struct {
		Pooled struct {
			Windows    int     `json:"windows"`
			CallsTotal float64 `json:"calls_total"`
			CallsNonOK float64 `json:"calls_non_ok"`
			HTTPTotal  float64 `json:"http_total"`
			HTTPNon2xx float64 `json:"http_non2xx"`
		} `json:"pooled_healthy"`
	}
	if err := json.Unmarshal(noise, &n); err != nil {
		t.Fatal(err)
	}
	if p := n.Pooled; p.Windows != 24 || p.CallsNonOK != 0 || p.HTTPNon2xx != 0 || p.CallsTotal < 80000 || p.HTTPTotal < 80000 {
		t.Errorf("noise table pooled %+v: the zero-reference justification does not hold", p)
	}
}

// Every reused or derived value is enforced: a changed value (looser or
// tighter), a changed identity, source or provenance is refused.
func TestQ01CToleranceRefusals(t *testing.T) {
	base := testRecord(t)
	get := func(m map[string]any, path ...string) map[string]any {
		for _, p := range path {
			m = m[p].(map[string]any)
		}
		return m
	}
	edits := []struct {
		name string
		f    func(m map[string]any)
	}{
		{"schema", func(m map[string]any) { m["schema"] = "arena.d9.q01-tolerances.v3" }},
		{"contract", func(m map[string]any) { m["contract"] = "arena.d9.q01.v3" }},
		{"status", func(m map[string]any) { m["status"] = "UNSIGNED" }},
		{"anonymous signer", func(m map[string]any) { m["preregistered_by"] = "HUMAN OPERATOR" }},
		{"no signing instant", func(m map[string]any) { m["preregistered_at"] = "yesterday" }},
		{"unbound", func(m map[string]any) { m["campaign_id"] = "" }},
		{"other scenario", func(m map[string]any) { m["scenario"] = "S-INDEPENDENT-COMPOUND/IC-6" }},
		{"baseline reference", func(m map[string]any) { m["baseline_reference"] = "GATE_A_V1" }},
		{"looser telemetry gap", func(m map[string]any) { get(m, "telemetry")["max_gap_seconds"] = 30 }},
		{"tighter telemetry samples", func(m map[string]any) { get(m, "telemetry")["min_samples"] = 6 }},
		{"shorter minimum effect", func(m map[string]any) { get(m, "timing")["min_effect_seconds"] = 10 }},
		{"looser baseline errors", func(m map[string]any) { get(m, "baseline")["max_non2xx_ratio"] = 0.1 }},
		{"looser pre-injection", func(m map[string]any) { get(m, "pre_injection")["non2xx_abs_delta"] = 0.05 }},
		{"looser post-recovery", func(m map[string]any) { get(m, "post_recovery")["p95_rel_delta"] = 0.5 }},
		{"recovery offset", func(m map[string]any) { get(m, "recovery_observation")["start_offset_seconds"] = 10 }},
		{"looser anchored bound", func(m map[string]any) { get(m, "anchored_member")["max_effect_after_removal_seconds"] = 120 }},
		{"lower latency threshold", func(m map[string]any) { get(m, "member_a")["effect"].([]any)[0].(map[string]any)["value"] = 0.1 }},
		{"higher latency threshold (tuned tighter)", func(m map[string]any) { get(m, "member_a")["effect"].([]any)[0].(map[string]any)["value"] = 0.5 }},
		{"looser F01 recovery", func(m map[string]any) { get(m, "member_b")["recovery"].([]any)[0].(map[string]any)["value"] = 0.1 }},
		{"F01 without its mandatory recovery criterion", func(m map[string]any) { get(m, "member_b")["recovery"] = []any{} }},
		{"wider F01 effect window", func(m map[string]any) { get(m, "member_b", "effect_window")["end_offset_seconds"] = 120 }},
		{"members swapped", func(m map[string]any) { m["member_a"], m["member_b"] = m["member_b"], m["member_a"] }},
		{"schedule", func(m map[string]any) { get(m, "compound", "schedule")["b_apply_seconds"] = 240 }},
		{"grace", func(m map[string]any) { get(m, "compound")["recovery_grace_seconds"] = 180 }},
		{"caller latency threshold", func(m map[string]any) { get(m, "compound")["caller_latency_p95_delta_s"] = 0.12 }},
		{"propagation count", func(m map[string]any) { get(m, "compound", "propagation")["min_count"] = 3 }},
		{"propagation ratio", func(m map[string]any) { get(m, "compound", "propagation")["min_ratio_excess"] = 0.01 }},
		{"user-facing latency", func(m map[string]any) { get(m, "compound", "user_facing")["p95_delta_s"] = 0.12 }},
		{"user-facing error ratio", func(m map[string]any) { get(m, "compound", "user_facing", "errors")["min_ratio_excess"] = 0 }},
		{"source sha", func(m map[string]any) { m["sources"].([]any)[0].(map[string]any)["sha256"] = strings.Repeat("0", 64) }},
		{"source missing", func(m map[string]any) { m["sources"] = m["sources"].([]any)[1:] }},
		{"provenance missing", func(m map[string]any) { delete(get(m, "provenance"), "compound.propagation.min_count") }},
		{"provenance extra", func(m map[string]any) { get(m, "provenance")["compound.extra"] = get(m, "provenance")["scenario"] }},
		{"derived value not flagged", func(m map[string]any) {
			get(m, "provenance", "compound.propagation.min_ratio_excess")["flag_for_review"] = false
		}},
		{"unknown provenance kind", func(m map[string]any) { get(m, "provenance", "telemetry")["kind"] = "TUNED" }},
	}
	for _, e := range edits {
		t.Run(e.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal(base, &m); err != nil {
				t.Fatal(err)
			}
			e.f(m)
			raw, _ := json.Marshal(m)
			if _, err := ParseTolerances(raw); err == nil {
				t.Errorf("%s accepted", e.name)
			}
		})
	}
	for name, raw := range map[string][]byte{
		"unknown field": []byte(strings.Replace(string(base), `"scenario":`, `"extra":1,"scenario":`, 1)),
		"trailing data": append(append([]byte{}, base...), []byte(` {}`)...),
	} {
		if _, err := ParseTolerances(raw); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
