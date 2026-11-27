package science

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The records built here are SYNTHETIC test inputs (actuator ids and
// campaigns prefixed odys-synthetic where free text allows); genuine
// committed records are exercised in internal/contracts.

func repo(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}

	return b
}

func q01Bytes(contract string, checks []Q01Check, outcome string, reasons []string) []byte {
	schema := map[string]string{Q01ContractV1: Q01VerdictV1, Q01ContractV2: Q01VerdictV2, Q01ContractV3: Q01VerdictV3}[contract]
	if reasons == nil {
		reasons = []string{}
		for _, c := range checks {
			if c.Status != StatusPass {
				reasons = append(reasons, fmt.Sprintf("%s %s: %s", c.ID, c.Status, c.Detail))
			}
		}
	}
	if checks == nil {
		checks = []Q01Check{}
	}

	return goIndent(q01Verdict{Schema: schema, Contract: contract, Outcome: outcome, EpisodeID: "ep-0123456789abcdef0123",
		ActuatorID: "F-ERROR-RATE", TolerancesSHA256: strings.Repeat("a", 64), Checks: checks, Reasons: reasons})
}

func pass(ids ...string) []Q01Check {
	out := []Q01Check{}
	for _, id := range ids {
		out = append(out, Q01Check{ID: id, Status: StatusPass})
	}

	return out
}

var v1Full = []string{"Q01-TOL", "Q01-ID", "Q01-CAPTURE", "Q01-APPLY", "Q01-REMOVE", "Q01-RECOVERY", "Q01-DISPOSITION", "Q01-WINDOWS",
	"Q01-GATE-A-GAP", "Q01-TELEMETRY", "Q01-BASELINE", "Q01-PRE-INJECTION", "Q01-POST-RECOVERY", "Q01-EFFECT"}

func TestQ01Accepts(t *testing.T) {
	v2 := append(append(append([]string{}, v1Full[:12]...), "Q01-RECOVERY-WINDOW"), v1Full[12:]...)
	v3drain := append(pass(v2[:13]...), Q01Check{ID: "Q01-QUEUE-DRAIN", Status: StatusNotApplicable, Detail: "the drain proof held, but no queue bound re-judged over QJ holds: the exception was not used (the v2 FAIL stands)"},
		Q01Check{ID: "Q01-POST-RECOVERY", Status: StatusFail, Detail: "queue depth over bound", Values: map[string]float64{"queue_depth_max": 812, "bound": 500}},
		Q01Check{ID: "Q01-EFFECT", Status: StatusPass})
	anchored := pass(v2...)
	anchored[5].Detail = AnchoredRecoveryPassDetail
	anchored[5].Values = map[string]float64{"replacement_ready_s": 31.5}
	cases := []struct {
		name, contract, outcome string
		checks                  []Q01Check
		exceptions              int
	}{
		{"v1-pass", Q01ContractV1, Q01Pass, pass(v1Full...), 0},
		{"v2-pass", Q01ContractV2, Q01Pass, pass(v2...), 0},
		{"v1-stops-early-reject", Q01ContractV1, Q01Reject, append(pass("Q01-TOL"), Q01Check{ID: "Q01-ID", Status: StatusFail, Detail: "episode mismatch"}), 0},
		{"v2-missing-inconclusive", Q01ContractV2, Q01Inconclusive, append(pass(v2[:12]...), Q01Check{ID: "Q01-RECOVERY-WINDOW", Status: StatusMissing, Detail: "no post-fault window"},
			Q01Check{ID: "Q01-POST-RECOVERY", Status: StatusMissing, Detail: "not judged: Q01-RECOVERY-WINDOW did not show a post-fault window"}, Q01Check{ID: "Q01-EFFECT", Status: StatusPass}), 0},
		{"v3-not-applicable-preserved", Q01ContractV3, Q01Reject, v3drain, 0},
		{"v3-anchored-exception", Q01ContractV3, Q01Pass, anchored, 1},
	}
	for _, c := range cases {
		q, err := DecodeQ01(q01Bytes(c.contract, c.checks, c.outcome, nil))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if q.Outcome != c.outcome || len(q.Exceptions) != c.exceptions || q.Fallback {
			t.Fatalf("%s: %+v", c.name, q)
		}
	}
	// v3 PASS with a NOT_APPLICABLE check: NOT_APPLICABLE never changes the outcome
	na := append(pass(v2[:13]...), Q01Check{ID: "Q01-QUEUE-DRAIN", Status: StatusNotApplicable, Detail: "no drain interval (QJ = R)"}, Q01Check{ID: "Q01-POST-RECOVERY", Status: StatusPass}, Q01Check{ID: "Q01-EFFECT", Status: StatusPass})
	if q, err := DecodeQ01(q01Bytes(Q01ContractV3, na, Q01Pass, nil)); err != nil || q.Outcome != Q01Pass {
		t.Fatalf("v3 PASS with NOT_APPLICABLE: %v", err)
	}
	// legitimate fallback records with empty check lists, every version
	for _, ct := range []string{Q01ContractV1, Q01ContractV2, Q01ContractV3} {
		raw := goIndent(q01Verdict{Schema: map[string]string{Q01ContractV1: Q01VerdictV1, Q01ContractV2: Q01VerdictV2, Q01ContractV3: Q01VerdictV3}[ct],
			Contract: ct, Outcome: Q01Inconclusive, EpisodeID: "ep-0123456789abcdef0123", TolerancesSHA256: strings.Repeat("b", 64),
			Checks: []Q01Check{}, Reasons: []string{"Q01 not evaluated: no ledgered Gate-A verdict for the slot"}})
		q, err := DecodeQ01(raw)
		if err != nil || !q.Fallback || q.Outcome != Q01Inconclusive {
			t.Fatalf("%s fallback: %v", ct, err)
		}
	}
}

func TestQ01Refusals(t *testing.T) {
	v3 := append(append([]string{}, v1Full[:12]...), "Q01-RECOVERY-WINDOW", "Q01-POST-RECOVERY", "Q01-EFFECT")
	failing := pass(v1Full...)
	failing[3] = Q01Check{ID: "Q01-APPLY", Status: StatusFail, Detail: "not applied"}
	cases := map[string]struct {
		raw  []byte
		code string
	}{
		"outcome-contradicts-fail":      {q01Bytes(Q01ContractV1, failing, Q01Pass, nil), EQ01Inconsistent},
		"outcome-contradicts-missing":   {q01Bytes(Q01ContractV1, append(pass(v1Full[:13]...), Q01Check{ID: "Q01-EFFECT", Status: StatusMissing}), Q01Reject, nil), EQ01Inconsistent},
		"not-applicable-in-v2":          {q01Bytes(Q01ContractV2, append(pass(v3[:13]...), Q01Check{ID: "Q01-POST-RECOVERY", Status: StatusNotApplicable}), Q01Pass, nil), EQ01Inconsistent},
		"not-applicable-wrong-check-v3": {q01Bytes(Q01ContractV3, append(pass(v3[:14]...), Q01Check{ID: "Q01-EFFECT", Status: StatusNotApplicable}), Q01Pass, nil), EQ01Inconsistent},
		"recovery-window-in-v1":         {q01Bytes(Q01ContractV1, pass(v3...), Q01Pass, nil), EQ01Inconsistent},
		"queue-drain-in-v2":             {q01Bytes(Q01ContractV2, append(pass(v3[:13]...), Q01Check{ID: "Q01-QUEUE-DRAIN", Status: StatusPass}, Q01Check{ID: "Q01-POST-RECOVERY", Status: StatusPass}), Q01Pass, nil), EQ01Inconsistent},
		"capture-cannot-fail":           {q01Bytes(Q01ContractV1, append(pass("Q01-TOL", "Q01-ID"), Q01Check{ID: "Q01-CAPTURE", Status: StatusFail}), Q01Reject, nil), EQ01Inconsistent},
		"out-of-order":                  {q01Bytes(Q01ContractV1, pass("Q01-ID", "Q01-TOL"), Q01Pass, nil), EQ01Inconsistent},
		"duplicate-check":               {q01Bytes(Q01ContractV1, pass("Q01-TOL", "Q01-TOL"), Q01Pass, nil), EQ01Inconsistent},
		"unknown-check":                 {q01Bytes(Q01ContractV1, pass("Q01-TOL", "Q01-MAGIC"), Q01Pass, nil), EQ01Inconsistent},
		"reasons-rewritten":             {q01Bytes(Q01ContractV1, failing, Q01Reject, []string{"looks fine"}), EQ01Inconsistent},
		"fallback-claims-pass":          {q01Bytes(Q01ContractV1, nil, Q01Pass, []string{"Q01 not evaluated: x"}), EQ01Inconsistent},
		"fallback-without-reason":       {q01Bytes(Q01ContractV1, nil, Q01Inconclusive, []string{}), EQ01Inconsistent},
		"schema-drift":                  {bytes.Replace(q01Bytes(Q01ContractV1, pass(v1Full...), Q01Pass, nil), []byte("q01-verdict.v1"), []byte("q01-verdict.v4"), 1), EUnsupportedSchema},
		"contract-v4":                   {bytes.Replace(q01Bytes(Q01ContractV1, pass(v1Full...), Q01Pass, nil), []byte(`"arena.d9.q01.v1"`), []byte(`"arena.d9.q01.v4"`), 1), EUnsupportedSchema},
		"schema-contract-mismatch":      {bytes.Replace(q01Bytes(Q01ContractV2, pass(v1Full...), Q01Pass, nil), []byte("q01-verdict.v2"), []byte("q01-verdict.v3"), 1), EUnsupportedSchema},
		"unknown-field":                 {bytes.Replace(q01Bytes(Q01ContractV1, pass(v1Full...), Q01Pass, nil), []byte(`"outcome"`), []byte(`"canonical_admitted": true,`+"\n  "+`"outcome"`), 1), EUnknownField},
		"noncanonical":                  {compactJSON(q01Bytes(Q01ContractV1, pass(v1Full...), Q01Pass, nil)), ENonCanonical},
	}
	for name, c := range cases {
		if _, err := DecodeQ01(c.raw); CodeOf(err) != c.code {
			t.Errorf("%s: got %v, want %s", name, err, c.code)
		}
	}
}

func compactJSON(b []byte) []byte {
	var out bytes.Buffer
	_ = json.Compact(&out, b)

	return out.Bytes()
}

func q01cBytes(checks []Q01Check, hyp map[string]string, outcome string, reasons []string) []byte {
	return goIndent(q01cVerdict{Schema: Q01CVerdictV1, Contract: Q01CContract, Outcome: outcome, Scenario: "S-DEPENDENT-COMPOUND/DC-1",
		EpisodeID: "ep-0123456789abcdef0123", Actuators: []string{"F-SERVICE-LATENCY", "F-POD-CRASH"}, TolerancesSHA256: strings.Repeat("c", 64),
		DependencySHA256: strings.Repeat("d", 64), Hypotheses: hyp, Checks: checks, Reasons: reasons})
}

func TestQ01C(t *testing.T) {
	var all []Q01Check
	hyp := map[string]string{}
	for _, h := range q01cHypotheses {
		hyp[h.ID] = StatusPass
		all = append(all, pass(h.Checks...)...)
	}
	if q, err := DecodeQ01(q01cBytes(all, hyp, Q01Pass, []string{})); err != nil || q.Compound == nil || q.Outcome != Q01Pass {
		t.Fatalf("q01c pass: %v", err)
	}
	// one absent required check: INCONCLUSIVE and its hypothesis MISSING
	short := all[:len(all)-1]
	hyp2 := map[string]string{}
	for k, v := range hyp {
		hyp2[k] = v
	}
	hyp2["H-R"] = StatusMissing
	if _, err := DecodeQ01(q01cBytes(short, hyp2, Q01Inconclusive, []string{"not judged (absent, never PASS): Q01C-POST-READS"})); err != nil {
		t.Fatalf("q01c absent check: %v", err)
	}
	if _, err := DecodeQ01(q01cBytes(short, hyp2, Q01Pass, []string{})); CodeOf(err) != EQ01Inconsistent {
		t.Fatalf("q01c PASS with an absent required check accepted: %v", err)
	}
	if _, err := DecodeQ01(q01cBytes(all, hyp2, Q01Pass, []string{})); CodeOf(err) != EQ01Inconsistent {
		t.Fatalf("q01c hypothesis contradicting its checks accepted: %v", err)
	}
	unlinked, _ := json.MarshalIndent(map[string]any{"schema": Q01CVerdictV1, "contract": Q01CContract, "outcome": Q01Inconclusive,
		"scenario": "S-DEPENDENT-COMPOUND/DC-1", "episode_id": "ep-0123456789abcdef0123", "tolerances_sha256": strings.Repeat("e", 64),
		"checks": []any{}, "reasons": []string{"q01c not evaluated: no q01c record is pinned"}}, "", "  ")
	if q, err := DecodeQ01(append(unlinked, '\n')); err != nil || !q.Fallback {
		t.Fatalf("q01c unlinked fallback: %v", err)
	}
}

func expTruth(mode string) ExperimentTruth {
	w0 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	r := ExperimentTruth{Schema: ExperimentTruthSchema, CampaignID: "odys-synthetic-campaign", Sequence: 2, EpisodeID: "ep-0123456789abcdef0123",
		EpisodeMode: mode, Lifecycle: []ExpEvent{{Stage: "WORLD_READY", At: w0, AtIsUpperBound: true}, {Stage: "BASELINE_START", At: w0}},
		WindowStart: w0, WindowEnd: w0.Add(10 * time.Minute), TruthSeal: "sha256:" + strings.Repeat("1", 64), ScenarioDigest: strings.Repeat("2", 64),
		ScientificManifestSHA256: strings.Repeat("3", 64), BrainRemediationUnderTest: "NO", HarnessRecoveryRole: "EXPERIMENT_RESTORATION"}
	if mode == ModeControlledFault {
		inj, rs, rc := w0.Add(3*time.Minute), w0.Add(6*time.Minute), w0.Add(7*time.Minute)
		r.FaultFamily, r.ExpectedExperimentalCondition, r.InjectionConfirmed = "F03", "ERROR_RATE_ELEVATED", true
		r.FaultTarget = &ExpTarget{Service: "svc-b", ProviderKind: "kubernetes", ProviderRef: "arena-node/svc-b"}
		r.FaultConfig = &ExpConfig{ActuatorID: "F-ERROR-RATE", Params: map[string]int64{"error_permille": 500}, SealedParametersSHA256: strings.Repeat("4", 64),
			RecoveryMode: "TARGET_NATIVE_TTL", PlannedOffsetNS: 180e9, ScheduledOffsetNS: 180e9, TTLNS: 180e9}
		r.InjectionTime, r.RecoveryStart, r.RecoveryComplete = &inj, &rs, &rc
		r.Lifecycle = append(r.Lifecycle, ExpEvent{Stage: "FAULT_INJECTION_START", At: inj}, ExpEvent{Stage: "HARNESS_RECOVERY_START", At: rs},
			ExpEvent{Stage: "HARNESS_RECOVERY_COMPLETE", At: rc})
	}

	return r
}

func TestExperimentTruth(t *testing.T) {
	for _, m := range []string{ModeHealthy, ModeControlledFault} {
		if _, err := DecodeExperimentTruth(goEncoderIndent(expTruth(m))); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	mut := func(f func(*ExperimentTruth)) []byte {
		r := expTruth(ModeControlledFault)
		f(&r)

		return goEncoderIndent(r)
	}
	cases := map[string]struct {
		raw  []byte
		code string
	}{
		"brain-remediation":  {mut(func(r *ExperimentTruth) { r.BrainRemediationUnderTest = "YES" }), EInvalidRecord},
		"restoration-role":   {mut(func(r *ExperimentTruth) { r.HarnessRecoveryRole = "AUTO_REMEDIATION" }), EInvalidRecord},
		"healthy-with-fault": {mut(func(r *ExperimentTruth) { r.EpisodeMode = ModeHealthy }), EInvalidRecord},
		"offset-arithmetic":  {mut(func(r *ExperimentTruth) { r.FaultConfig.ScheduledOffsetNS++ }), EInvalidRecord},
		"lifecycle-order":    {mut(func(r *ExperimentTruth) { r.Lifecycle[0].At = r.Lifecycle[0].At.Add(time.Hour) }), EInvalidRecord},
		"injection-outside":  {mut(func(r *ExperimentTruth) { x := r.WindowEnd.Add(time.Second); r.InjectionTime = &x }), EInvalidRecord},
		"schema-drift":       {mut(func(r *ExperimentTruth) { r.Schema = "arena.factory.experiment-truth.v2" }), EUnsupportedSchema},
		"unknown-field":      {bytes.Replace(goEncoderIndent(expTruth(ModeHealthy)), []byte(`"campaign_id"`), []byte(`"fault_hint": 1, "campaign_id"`), 1), EUnknownField},
		"noncanonical":       {compactJSON(goEncoderIndent(expTruth(ModeHealthy))), ENonCanonical},
	}
	for name, c := range cases {
		if _, err := DecodeExperimentTruth(c.raw); CodeOf(err) != c.code {
			t.Errorf("%s: got %v, want %s", name, err, c.code)
		}
	}
}

func TestJournal(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 12, 3, 0, 0, time.UTC)
	r := JournalRecord{EpisodeID: "ep-0123456789abcdef0123", FaultID: "F-ERROR-RATE", IdempotencyKey: "ep-0123456789abcdef0123/F-ERROR-RATE",
		State: "RECOVERY_VERIFIED", ProviderKind: "kubernetes", ProviderRef: "arena-node/svc-b", Params: map[string]int64{"error_permille": 500},
		RecoveryMode: "TARGET_NATIVE_TTL", RecoveryIntent: "AWAIT_TARGET_EXPIRY", Deadline: t0.Add(3 * time.Minute), RecoveryDeadline: t0.Add(5 * time.Minute),
		Actuation: "APPLIED", AppliedAt: t0, RemovedAt: t0.Add(3 * time.Minute), Recovery: "RECOVERED", Version: 6, LastProgressAt: t0.Add(4 * time.Minute)}
	raw, _ := json.Marshal(r)
	if _, err := DecodeJournal(raw, r.EpisodeID, r.FaultID); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeJournal(raw, r.EpisodeID, "F-POD-CRASH"); CodeOf(err) != EIdentityMismatch {
		t.Fatalf("path identity: %v", err)
	}
	r.Recovery = ""
	bad, _ := json.Marshal(r)
	if _, err := DecodeJournal(bad, r.EpisodeID, r.FaultID); CodeOf(err) != EInvalidRecord {
		t.Fatalf("verified state without recovery outcome accepted: %v", err)
	}
}

func TestGuardChainBroken(t *testing.T) {
	ledger := repo(t, "arena/internal/factory/guardbridge/testdata/real/S1-E2-v2-pass/state/GUARD-LEDGER.jsonl")
	result := repo(t, "arena/internal/factory/guardbridge/testdata/real/S1-E2-v2-pass/state/GUARD-RESULT.json")
	if _, err := VerifyGuard(ledger, result); err != nil {
		t.Fatal(err)
	}
	lines := bytes.SplitAfter(ledger, []byte("\n"))
	tamper := func(i int, from, to string) []byte {
		cp := make([][]byte, len(lines))
		copy(cp, lines)
		cp[i] = bytes.Replace(cp[i], []byte(from), []byte(to), 1)

		return bytes.Join(cp, nil)
	}
	for name, l := range map[string][]byte{
		"edited-tick":    tamper(10, `"phase":"`, `"phase":"X`),
		"dropped-line":   append(append([]byte(nil), bytes.Join(lines[:5], nil)...), bytes.Join(lines[6:], nil)...),
		"no-final-nl":    ledger[:len(ledger)-1],
		"reordered-head": append(append([]byte(nil), lines[1]...), append(lines[0], bytes.Join(lines[2:], nil)...)...),
	} {
		if _, err := VerifyGuard(l, result); CodeOf(err) != EGuardChainBroken {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := VerifyGuard(ledger, bytes.Replace(result, []byte(`"outcome": "EXPERIMENT_EXITED"`), []byte(`"outcome": "ABORTED"`), 1)); CodeOf(err) != EGuardChainBroken {
		t.Errorf("result disagreeing with GUARD_FINISHED accepted: %v", err)
	}
}

func TestDatasetManifestRefusals(t *testing.T) {
	raw := repo(t, "arena/internal/dataset/testdata/def033/sealed/E2-attempt-1--d8lv3-6acbea092a85.json")
	cases := map[string]struct {
		raw  []byte
		code string
	}{
		"trainable-with-reason": {bytes.Replace(raw, []byte(`"reasons": []`), []byte(`"reasons": [
      "EFFECT_NOT_OBSERVED"
    ]`), 1), EInvalidRecord},
		"policy-tampered": {bytes.Replace(raw, []byte(`"effect_consecutive": 2`), []byte(`"effect_consecutive": 1`), 1), EInvalidRecord},
		"duration-edited": {bytes.Replace(raw, []byte(`"duration_ns": 75000749833`), []byte(`"duration_ns": 75000749834`), 1), EInvalidRecord},
		"schema-drift":    {bytes.Replace(raw, []byte("dataset.manifest.v1"), []byte("dataset.manifest.v2"), 1), EUnsupportedSchema},
		"unknown-field":   {bytes.Replace(raw, []byte(`"catalogue_id"`), []byte(`"fault_family": "F03", "catalogue_id"`), 1), EUnknownField},
		"noncanonical":    {compactJSON(raw), ENonCanonical},
	}
	for name, c := range cases {
		if _, err := DecodeDatasetManifest(c.raw); CodeOf(err) != c.code {
			t.Errorf("%s: got %v, want %s", name, err, c.code)
		}
	}
}

func TestDQBindingRefusals(t *testing.T) {
	dq := repo(t, "arena/internal/factory/externaldq/testdata/v4-D9-S1-E1-fault-E2/dq.json")
	el := repo(t, "arena/internal/factory/externaldq/testdata/v4-D9-S1-E1-fault-E2/eligibility.json")
	if _, err := VerifyDQ(append(dq, ' '), el); CodeOf(err) != EDigestMismatch {
		t.Errorf("dq bytes not bound by the validator digest: %v", err)
	}
	other := repo(t, "arena/internal/factory/externaldq/testdata/v4-D9-S1-H0-healthy-E1/eligibility.json")
	if _, err := VerifyDQ(dq, other); err == nil {
		t.Error("eligibility of another stage accepted")
	}
	if _, err := VerifyDQ(bytes.Replace(dq, []byte("dq.v4"), []byte("dq.v5"), 1), el); CodeOf(err) != EUnsupportedSchema {
		t.Errorf("schema drift: %v", err)
	}
}

func TestMaterializedWorld(t *testing.T) {
	spec := repo(t, "arena/internal/worldgen/testdata/d6_rootcause/world-335556-v2.json")
	files := map[string][]byte{"world.json": spec, "private/slot_map.json": []byte(`{"services":[]}` + "\n")}
	ep := "ep-0123456789abcdef0123"
	raw, digest, err := MarshalMaterializedWorld(ep, files)
	if err != nil {
		t.Fatal(err)
	}
	w, err := DecodeMaterializedWorld(raw, ep, digest)
	if err != nil || len(w.Spec.Services) == 0 {
		t.Fatal(err)
	}
	if _, err := DecodeMaterializedWorld(raw, "ep-ffffffffffffffffffff", ""); CodeOf(err) != EIdentityMismatch {
		t.Errorf("artifact of another episode accepted: %v", err)
	}
	files["world.json"] = bytes.Replace(spec, []byte(`"svc-001"`), []byte(`"svc-999"`), 1)
	var a map[string]any
	_ = json.Unmarshal(raw, &a)
	a["WorldFiles"] = files
	tampered, _ := json.Marshal(a)
	if _, err := DecodeMaterializedWorld(tampered, ep, digest); CodeOf(err) != EDigestMismatch {
		t.Errorf("tampered world file accepted: %v", err)
	}
}

func TestCaseResultQ01Binding(t *testing.T) {
	q, err := DecodeQ01(q01Bytes(Q01ContractV1, append(pass(v1Full[:13]...), Q01Check{ID: "Q01-EFFECT", Status: StatusMissing, Detail: "no data"}), Q01Inconclusive, nil))
	if err != nil {
		t.Fatal(err)
	}
	inc := Q01Inconclusive
	s := CaseSlot{Sequence: 2, Q01Outcome: &inc, Q01: &CaseSlotQ01{Outcome: Q01Inconclusive, SHA256: q.SHA256, NotPass: [][2]string{{"Q01-EFFECT", "MISSING"}}}, Category: "INCONCLUSIVE"}
	if err := s.BindQ01(q); err != nil {
		t.Fatal(err)
	}
	s.Q01.SHA256 = strings.Repeat("0", 64)
	if err := s.BindQ01(q); CodeOf(err) != EDigestMismatch {
		t.Fatalf("q01 digest: %v", err)
	}
	s.Q01.SHA256, s.Q01.NotPass = q.SHA256, [][2]string{}
	if err := s.BindQ01(q); CodeOf(err) != EIdentityMismatch {
		t.Fatalf("not_pass: %v", err)
	}
}
