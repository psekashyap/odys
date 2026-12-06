package externaldq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tool files in the repository (the source is mounted read-only).
var (
	v1Tools = "../../../../tools/data-quality/v1"
	v2Tools = "../../../../tools/data-quality/v2"
)

const (
	gate    = "b630a7197448a4c11fbde0a1246f70e68f2ad258899d7667b129ec469b51b1ea"
	source  = "4cb1e7583dfc34bf47c14712473e0c627dc2b6da"
	image   = "sha256:26579359ba953d5d56c4127aae4737d19214c11709ae75bf2bd345d97696cd11"
	cluster = "5e5e0006-0000-4000-8000-5e5e00000006"
	worldK  = "261ec2dc34b10912473acccb89182652a0ad234018348f193ebec785572d211f"
	worldS1 = "767aa913eda50322c71bc7d5a6e64a63307959dd55d2062f4adda447af18eeb2"
)

func expectKH0() Expectation {
	return Expectation{EpisodeID: "d8c2-87d43725a96b", WorldBundleSHA256: worldK, SourceRevision: source, GateSHA256: gate,
		ImageDigest: image, ClusterUID: cluster, StageSealSHA256: "eb949ba03847d27b31c99c7e23c9e2be0b18e98b589e939a249108fd11296b54"}
}

func expectS1H0(seal string) Expectation {
	return Expectation{EpisodeID: "d8c2-e9968cbcb5b0", WorldBundleSHA256: worldS1, SourceRevision: source, GateSHA256: gate,
		ImageDigest: image, ClusterUID: cluster, StageSealSHA256: seal}
}

func toolPaths(dir string, a Authority) map[Tool]string {
	return map[Tool]string{
		ToolDQ: filepath.Join(dir, a.FileNames[ToolDQ]), ToolEligibility: filepath.Join(dir, a.FileNames[ToolEligibility]),
		ToolCorpusBuild: filepath.Join(dir, a.FileNames[ToolCorpusBuild]),
	}
}

// stage copies one testdata pair into a temp dir and returns its paths.
func stage(t *testing.T, name string) (dq, el string) {
	t.Helper()
	d := t.TempDir()
	for _, f := range []string{"dq.json", "eligibility.json"} {
		b, err := os.ReadFile(filepath.Join("testdata", name, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return filepath.Join(d, "dq.json"), filepath.Join(d, "eligibility.json")
}

// v4cTools is the C14 compound generation's tool directory.
var v4cTools = "../../../../tools/data-quality/v4c"

// measured is a with the repository's tool files of its generation measured
// (our own tool source is measured, never pinned in source: Rule 6).
func measured(a Authority) Authority {
	dir, ok := map[string]string{"day8-session-v5-v1": v1Tools, "c7-agent-b-dq-v2-PROPOSED": v2Tools, "day9-dq-v3-PROPOSED": v3Tools,
		"day9-dq-v4-PROPOSED": v4Tools, "day9-dq-v4c-PROPOSED": v4cTools}[a.Name]
	if !ok {
		panic("no tool directory for " + a.Name)
	}
	m, err := MeasureTools(a, dir)
	if err != nil {
		panic(err)
	}

	return m
}

func input(a Authority, tools string, dq, el string, x Expectation, internal string) Input {
	return Input{Authority: a, ToolPaths: toolPaths(tools, a), DQOutputPath: dq, EligibilityOutputPath: el, Expect: x, InternalDisposition: internal}
}

func mutateJSON(t *testing.T, path string, f func(m map[string]any)) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	out, err := json.MarshalIndent(m, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// rebind makes the eligibility record name the (mutated) DQ report's
// sha256, i.e. a forger who rewrites both files consistently.
func rebind(t *testing.T, dq, el string) {
	t.Helper()
	b, err := os.ReadFile(dq)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	mutateJSON(t, el, func(m map[string]any) { m["validator"].(map[string]any)["output_sha256"] = hex.EncodeToString(s[:]) })
}

func hasReason(v Verdict, prefix string) bool {
	for _, r := range v.Reasons {
		if strings.HasPrefix(r, prefix) {
			return true
		}
	}

	return false
}

func want(t *testing.T, v Verdict, eligible bool, rule string, reasons ...string) {
	t.Helper()
	if v.Eligible != eligible || v.RuleID != rule {
		t.Fatalf("verdict eligible=%v rule=%q, want eligible=%v rule=%q; reasons %v", v.Eligible, v.RuleID, eligible, rule, v.Reasons)
	}
	for _, r := range reasons {
		if !hasReason(v, r) {
			t.Fatalf("reason %q not in %v", r, v.Reasons)
		}
	}
}

// Positive control: the sealed K-H0 record and its bound v1 report.
func TestPositiveControlV1KH0Eligible(t *testing.T) {
	dq, el := stage(t, "v1-K-H0")
	v := Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectKH0(), InternalTrainable))
	want(t, v, true, RuleNone)
	if len(v.Reasons) != 0 || v.ExternalVerdict != ExternalEligible || v.DQSHA256 != "372acc11c8b6fda9b8885740d8cae35109c2cfd77d732e7ca773cea66def89de" ||
		v.ToolSHA256s[string(ToolDQ)] != measured(AuthorityV1()).Tools[ToolDQ] || v.ToolSHA256s[string(ToolEligibility)] != measured(AuthorityV1()).Tools[ToolEligibility] {
		t.Fatalf("control verdict %+v", v)
	}
	// Deterministic: the same inputs give the same ledger digest.
	if again := Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectKH0(), InternalTrainable)); again.SHA256() != v.SHA256() {
		t.Fatal("verdict digest is not deterministic")
	}
}

func TestMissingOrUnreadableOutputIsX01NeverPass(t *testing.T) {
	for name, f := range map[string]func(dq, el string) (string, string){
		"dq absent":           func(dq, el string) (string, string) { return dq + ".absent", el },
		"eligibility absent":  func(dq, el string) (string, string) { return dq, el + ".absent" },
		"both absent":         func(dq, el string) (string, string) { return "", "" },
		"dq is a directory":   func(dq, el string) (string, string) { return filepath.Dir(dq), el },
		"dq empty":            func(dq, el string) (string, string) { _ = os.WriteFile(dq, nil, 0o600); return dq, el },
		"eligibility garbage": func(dq, el string) (string, string) { _ = os.WriteFile(el, []byte("{not json"), 0o600); return dq, el },
		"eligibility trailing": func(dq, el string) (string, string) {
			b, _ := os.ReadFile(el)
			_ = os.WriteFile(el, append(b, []byte(`{"x":1}`)...), 0o600)
			return dq, el
		},
	} {
		t.Run(name, func(t *testing.T) {
			dq, el := stage(t, "v1-K-H0")
			dq, el = f(dq, el)
			v := Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectKH0(), InternalTrainable))
			want(t, v, false, RuleX01)
		})
	}
}

func TestToolIdentityMismatchIsX02(t *testing.T) {
	dq, el := stage(t, "v1-K-H0")
	a := measured(AuthorityV1())
	// A tool whose bytes differ from the pin (e.g. the v2 validator under the v1 name).
	d := t.TempDir()
	for tool, p := range toolPaths(v1Tools, a) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if tool == ToolDQ {
			b = append(b, '\n')
		}
		if err := os.WriteFile(filepath.Join(d, filepath.Base(p)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v := Evaluate(input(a, d, dq, el, expectKH0(), InternalTrainable))
	want(t, v, false, RuleX02, "TOOL_SHA256_MISMATCH: stage_evidence_dq")
	if v.ExternalVerdict != ExternalEligible {
		t.Fatal("the external verdict is still reported")
	}

	in := input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)
	delete(in.ToolPaths, ToolEligibility)
	want(t, Evaluate(in), false, RuleX02, "TOOL_PATH_MISSING: training_eligibility")

	in = input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)
	in.ToolPaths[ToolDQ] = filepath.Join(d, "absent.py")
	want(t, Evaluate(in), false, RuleX02, "TOOL_UNREADABLE")

	bad := measured(AuthorityV1())
	bad.Tools[ToolDQ] = ""
	want(t, Evaluate(input(bad, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX02, "AUTHORITY_INVALID")

	// The report and the record must themselves name the measured validator.
	dq2, el2 := stage(t, "v1-K-H0")
	mutateJSON(t, dq2, func(m map[string]any) { m["tool_sha256"] = strings.Repeat("a", 64) })
	rebind(t, dq2, el2)
	want(t, Evaluate(input(a, v1Tools, dq2, el2, expectKH0(), InternalTrainable)), false, RuleX02, "DQ_REPORT_TOOL_SHA256")
	dq3, el3 := stage(t, "v1-K-H0")
	mutateJSON(t, dq3, func(m map[string]any) { delete(m, "tool_sha256") })
	rebind(t, dq3, el3)
	want(t, Evaluate(input(a, v1Tools, dq3, el3, expectKH0(), InternalTrainable)), false, RuleX02, "DQ_REPORT_TOOL_SHA256")
}

// dq_v2 is PROPOSED: its verdict is computed and reported, never Eligible.
func TestProposedV2NeverEligibleAndGenerationsDoNotMix(t *testing.T) {
	dq, el := stage(t, "v2-K-H0")
	v := Evaluate(input(measured(AuthorityV2Proposed()), v2Tools, dq, el, expectKH0(), InternalTrainable))
	want(t, v, false, RuleX02, "AUTHORITY_NOT_ADOPTED")
	if v.ExternalVerdict != ExternalEligible || len(v.Reasons) != 1 {
		t.Fatalf("v2 comparison verdict %+v", v)
	}
	// v2 outputs judged under the v1 pins: another generation (X02).
	want(t, Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX02, "DQ_SCHEMA", "ELIGIBILITY_SCHEMA")
}

func TestUnboundOrForgedOutputsAreX01(t *testing.T) {
	a := measured(AuthorityV1())
	// One byte of the DQ report changed, record not rebound.
	dq, el := stage(t, "v1-K-H0")
	b, _ := os.ReadFile(dq)
	_ = os.WriteFile(dq, append(b, ' '), 0o600)
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "DQ_OUTPUT_NOT_BOUND")

	// A real INELIGIBLE record hand-edited to ELIGIBLE (reasons cleared).
	dq, el = stage(t, "v1-N2A")
	mutateJSON(t, el, func(m map[string]any) {
		m["training_eligibility"] = "ELIGIBLE"
		m["reasons"] = []any{}
		m["halt"] = []any{}
	})
	v := Evaluate(input(a, v1Tools, dq, el, expectS1H0("3a8483ad6367a2c4df54db363de86cfb21c035450444a2a0257e226688d2312e"), InternalTrainable))
	want(t, v, false, RuleX01, "VERDICT_INCONSISTENT: ELIGIBLE but the report")

	// Report and record rewritten consistently except the requirement
	// still failing: re-derivation refuses.
	dq, el = stage(t, "v1-K-H0")
	mutateJSON(t, dq, func(m map[string]any) {
		m["requirements"].(map[string]any)["PLANE_LOGS_COMPLETE"].(map[string]any)["status"] = "FAIL"
	})
	rebind(t, dq, el)
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "VERDICT_INCONSISTENT")

	// The validator's missing-pin WARN keeps seal_ok true; here it refuses.
	dq, el = stage(t, "v1-K-H0")
	mutateJSON(t, dq, func(m map[string]any) {
		m["requirements"].(map[string]any)["SEAL_PIN"] = map[string]any{"status": "WARN", "category": "evidence", "reasons": []any{"no external seal pin given"}}
	})
	rebind(t, dq, el)
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "SEAL_PIN_NOT_VERIFIED")

	// Validator exit disagreeing with the report.
	dq, el = stage(t, "v1-K-H0")
	mutateJSON(t, el, func(m map[string]any) { m["validator"].(map[string]any)["exit"] = 3 })
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "VERDICT_INCONSISTENT: validator exit")

	// Unknown verdict word.
	dq, el = stage(t, "v1-K-H0")
	mutateJSON(t, el, func(m map[string]any) { m["training_eligibility"] = "MAYBE" })
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "EXTERNAL_VERDICT_UNKNOWN")

	// A gate verdict is not an episode verdict.
	dq, el = stage(t, "v1-K-H0")
	mutateJSON(t, el, func(m map[string]any) { m["kind"] = "gate" })
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalTrainable)), false, RuleX01, "KIND")
}

func TestVerdictForAnotherSlotIsX01(t *testing.T) {
	a := measured(AuthorityV1())
	for name, mut := range map[string]func(*Expectation){
		"other world (S1 767aa913)": func(x *Expectation) { x.WorldBundleSHA256 = worldS1 },
		"other episode":             func(x *Expectation) { x.EpisodeID = "d8c2-e9968cbcb5b0" },
		"other cluster":             func(x *Expectation) { x.ClusterUID = "00000000-0000-0000-0000-000000000000" },
		"other gate binary":         func(x *Expectation) { x.GateSHA256 = strings.Repeat("0", 64) },
		"other seal":                func(x *Expectation) { x.StageSealSHA256 = strings.Repeat("1", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			dq, el := stage(t, "v1-K-H0")
			x := expectKH0()
			mut(&x)
			want(t, Evaluate(input(a, v1Tools, dq, el, x, InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
		})
	}
	for _, field := range []string{"EpisodeID", "WorldBundleSHA256", "SourceRevision", "GateSHA256", "ImageDigest", "ClusterUID", "StageSealSHA256"} {
		t.Run("missing "+field, func(t *testing.T) {
			dq, el := stage(t, "v1-K-H0")
			x := expectKH0()
			reflect.ValueOf(&x).Elem().FieldByName(field).SetString("")
			want(t, Evaluate(input(a, v1Tools, dq, el, x, InternalTrainable)), false, RuleX01, "EXPECTATION_MISSING")
		})
	}
}

func TestInternalExternalDisagreementIsX03ExternalWins(t *testing.T) {
	a := measured(AuthorityV1())
	// Real negative: external INELIGIBLE, internal TRAINABLE.
	dq, el := stage(t, "v1-N2A")
	x := expectS1H0("3a8483ad6367a2c4df54db363de86cfb21c035450444a2a0257e226688d2312e")
	v := Evaluate(input(a, v1Tools, dq, el, x, InternalTrainable))
	want(t, v, false, RuleX03, "INTERNAL_EXTERNAL_DISAGREE: internal TRAINABLE")
	if v.ExternalVerdict != ExternalIneligible || len(v.ExternalReasons) == 0 {
		t.Fatalf("external reasons not carried: %+v", v)
	}
	// The same record with no internal disagreement: plain INELIGIBLE, no stop.
	dq, el = stage(t, "v1-N2A")
	v = Evaluate(input(a, v1Tools, dq, el, x, InternalNotTrainable))
	want(t, v, false, RuleX03, "EMBEDDED_DISPOSITION_DIFFERS")

	// External ELIGIBLE, internal NOT_TRAINABLE: external wins, recorded.
	dq, el = stage(t, "v1-K-H0")
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), InternalNotTrainable)), true, RuleX03, "INTERNAL_EXTERNAL_DISAGREE: internal NOT_TRAINABLE")
	// No internal disposition at all is recorded, never assumed.
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), "")), true, RuleX03, "INTERNAL_DISPOSITION_MISSING")
	want(t, Evaluate(input(a, v1Tools, dq, el, expectKH0(), "trainable")), true, RuleX03, "INTERNAL_DISPOSITION_UNKNOWN")
}

func TestPrecedenceX02OverX01OverX03(t *testing.T) {
	dq, el := stage(t, "v1-N2A")
	bad := measured(AuthorityV1())
	bad.Tools[ToolEligibility] = strings.Repeat("b", 64)
	x := expectS1H0("3a8483ad6367a2c4df54db363de86cfb21c035450444a2a0257e226688d2312e")
	x.WorldBundleSHA256 = worldK
	v := Evaluate(input(bad, v1Tools, dq, el, x, InternalTrainable))
	want(t, v, false, RuleX02, "TOOL_SHA256_MISMATCH", "IDENTITY_MISMATCH", "INTERNAL_EXTERNAL_DISAGREE")
}

// R10 is a validator defect: under the v1 pins the self-contradictory raw
// log snapshot is (wrongly) ELIGIBLE. externaldq reports the pinned tool's
// verdict faithfully; it cannot and does not repair the tool (dq_v2 does,
// PROPOSED). This test pins that known behaviour so a change is visible.
func TestR10DefectIsTheToolsVerdictNotHidden(t *testing.T) {
	dq, el := stage(t, "v1-R10A")
	v := Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectS1H0("48be983b1b18d326081da8aebdcaa6e99dfdca9fe5e5f7742106036e4413d61e"), InternalTrainable))
	want(t, v, true, RuleNone)
}

func invocation(t *testing.T) Invocation {
	d := t.TempDir()
	return Invocation{Python: "/usr/bin/python3", ToolDir: "/tools", Authority: measured(AuthorityV1()), Stage: "S1-H0",
		StageDir: filepath.Join(d, "stage"), Kind: "episode", SealFile: filepath.Join(d, "SEAL.sha256"),
		Expect: expectKH0(), OutDir: filepath.Join(d, "out")}
}

func TestPlanArgvMatchesTheEligibilityToolsOwnValidatorArgv(t *testing.T) {
	inv := invocation(t)
	o, err := Plan(inv)
	if err != nil {
		t.Fatal(err)
	}
	// c4_training_eligibility.py builds: [-I, dq, stage_dir, kind, --seal-file, F, --expect-source, ..,
	// --expect-gate-sha, .., --expect-image, .., --expect-cluster-uid, .., --out, dq.json].
	wantDQ := []string{"/usr/bin/python3", "-I", "-B", "/tools/stage_evidence_dq_v1.py", inv.StageDir, "episode", "--seal-file", inv.SealFile,
		"--expect-source", source, "--expect-gate-sha", gate, "--expect-image", image, "--expect-cluster-uid", cluster, "--out", o.DQOutputPath}
	if !reflect.DeepEqual(o.DQArgv, wantDQ) {
		t.Fatalf("dq argv %v", o.DQArgv)
	}
	if v, _ := argAfter(o.EligibilityArgv, "--expect-cluster-uid"); v != cluster {
		t.Fatal("the cluster expectation must always be explicit (the tools default to the Day 8 cluster)")
	}
	if v, _ := argAfter(o.EligibilityArgv, "--dq-tool"); v != "/tools/stage_evidence_dq_v1.py" {
		t.Fatal("eligibility must run the measured validator")
	}
	inv.ExpectActuator = "F-ERROR-RATE"
	o, _ = Plan(inv)
	if v, _ := argAfter(o.DQArgv, "--expect-actuator"); v != "F-ERROR-RATE" || o.DQArgv[len(o.DQArgv)-1] != o.DQOutputPath {
		t.Fatalf("actuator argv %v", o.DQArgv)
	}
	if v, _ := argAfter(o.EligibilityArgv, "--expect-actuator"); v != "F-ERROR-RATE" {
		t.Fatalf("actuator argv %v", o.EligibilityArgv)
	}
}

func TestPlanRefusesBeforeRunning(t *testing.T) {
	for name, mut := range map[string]func(*Invocation){
		"out inside stage":   func(i *Invocation) { i.OutDir = filepath.Join(i.StageDir, "verdict") },
		"out equals stage":   func(i *Invocation) { i.OutDir = i.StageDir },
		"relative python":    func(i *Invocation) { i.Python = "python3" },
		"missing cluster":    func(i *Invocation) { i.Expect.ClusterUID = "" },
		"gate kind":          func(i *Invocation) { i.Kind = "gate" },
		"no stage label":     func(i *Invocation) { i.Stage = "" },
		"unpinned authority": func(i *Invocation) { i.Authority.Tools = map[Tool]string{} },
	} {
		t.Run(name, func(t *testing.T) {
			inv := invocation(t)
			mut(&inv)
			if _, err := Plan(inv); err == nil {
				t.Fatal("invocation accepted")
			}
		})
	}
}

// CommandInvoker runs a stand-in interpreter (a shell script) and reports
// exit statuses; a tool error is an error, and the absent outputs then give
// X01 in Evaluate.
func TestCommandInvokerRunsAndMissingOutputIsX01(t *testing.T) {
	inv := invocation(t)
	bin := filepath.Join(t.TempDir(), "fakepython")
	script := "#!/bin/sh\n# $1=-I $2=-B $3=tool\ncase \"$3\" in *stage_evidence*) exit 3;; *) exit 1;; esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	inv.Python = bin
	o, err := CommandInvoker{}.Run(context.Background(), inv)
	if err == nil || o.DQExit != 3 || o.EligibilityExit != 1 {
		t.Fatalf("run: %v %+v", err, o)
	}
	v := Evaluate(InputFrom(inv, o, InternalTrainable))
	if v.Eligible || (v.RuleID != RuleX01 && v.RuleID != RuleX02) || !hasReason(v, "DQ_OUTPUT_MISSING") || !hasReason(v, "ELIGIBILITY_OUTPUT_MISSING") {
		t.Fatalf("missing outputs: %+v", v)
	}
	if _, err := (CommandInvoker{}).Run(context.Background(), inv); err == nil {
		t.Fatal("an existing out dir must be refused (no cached verdict)")
	}
}

// The invoker runs through the shared execution stack (kubectl.Invoke) and
// fails closed: a timeout and a process that never completed are errors,
// never exit statuses, and their missing outputs refuse with X01.
func TestCommandInvokerTimeoutAndRunnerErrorsFailClosed(t *testing.T) {
	inv := invocation(t)
	bin := filepath.Join(t.TempDir(), "slowpython")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	inv.Python = bin
	o, err := CommandInvoker{Timeout: 200 * time.Millisecond}.Run(context.Background(), inv)
	if err == nil || o.DQExit != -1 || o.EligibilityExit != -1 || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("timeout: %v %+v", err, o)
	}
	if v := Evaluate(InputFrom(inv, o, InternalTrainable)); v.Eligible || v.RuleID == RuleNone {
		t.Fatalf("timed-out run produced %+v", v)
	}

	inv2 := invocation(t)
	failing := func(ctx context.Context, argv []string) ([]byte, []byte, error) {
		return nil, []byte("boom"), errors.New("fork failed")
	}
	o2, err := CommandInvoker{Runner: failing}.Run(context.Background(), inv2)
	if err == nil || o2.DQExit != -1 || o2.EligibilityExit != -1 {
		t.Fatalf("runner error: %v %+v", err, o2)
	}
	exit5 := func(ctx context.Context, argv []string) ([]byte, []byte, error) { return nil, nil, exitErr(5) }
	inv3 := invocation(t)
	o3, err := CommandInvoker{Runner: exit5}.Run(context.Background(), inv3)
	if err != nil || o3.DQExit != 5 || o3.EligibilityExit != 5 {
		t.Fatalf("exit 5 is a verdict (HALT), not a tool error: %v %+v", err, o3)
	}
}

type exitErr int

func (e exitErr) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitErr) ExitCode() int { return int(e) }
