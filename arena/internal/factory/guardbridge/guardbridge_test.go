package guardbridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// repoRoot: go test runs in this package's directory (/src/arena/internal/factory/guardbridge).
const repoRoot = "../../../.."

func fileSHA(t *testing.T, p string) (string, []byte) {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(raw)

	return hex.EncodeToString(s[:]), raw
}

// TestGuardSourcePin pins the guard source and checks that every pinned
// threshold key is the one the guard actually compares, and that the
// ceilings' numeric values are those of the Day 8 live runner config
// generator and the guard's own test.
func TestGuardSourcePin(t *testing.T) {
	sha, src := fileSHA(t, filepath.Join(repoRoot, "day8eng/c4-commander/guard_v5_def010.py"))
	if sha != GuardV5SHA256 || GuardV5SHA256 != "4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69" {
		t.Fatalf("guard_v5_def010.py sha256 %s, pinned %s: the guard changed", sha, GuardV5SHA256)
	}
	// The superseded v4 bytes stay in the tree (the v5 derivation input) and stay refused.
	if v4, _ := fileSHA(t, filepath.Join(repoRoot, "day8eng/c4-commander/guard_v4_def010.py")); v4 != GuardV4SHA256 || v4 == GuardV5SHA256 {
		t.Fatalf("guard_v4_def010.py sha256 %s, recorded %s", v4, GuardV4SHA256)
	}
	s := string(src)
	for k := range Ceilings {
		if !strings.Contains(s, "T['"+k+"']") {
			t.Errorf("guard source does not compare threshold %s", k)
		}
	}
	for k := range MinFloors {
		if !strings.Contains(s, "T['"+k+"']") {
			t.Errorf("guard source does not compare floor %s", k)
		}
	}
	for _, k := range OperationalKeys {
		if !strings.Contains(s, "T['"+k+"']") {
			t.Errorf("guard source does not use %s", k)
		}
	}
	for _, want := range []string{
		"'schema': 'day8-live02.guard-ledger.v1'", "'schema': 'day8-live02.guard-result.v1'", "'schema': 'day8-live02.abort.v1'",
		"json.dumps(ev, separators=(',', ':'), sort_keys=True) + '\\n'", "previous = hashlib.sha256(raw).hexdigest()",
		"result['outcome'] = 'EXPERIMENT_EXITED'", "result['outcome'] = 'ABORTED'", "result['outcome'] = 'GUARD_ERROR_ABORT'",
		"fired = {k: checks[k][1] for k, v in streak.items() if v >= CFG['consecutive']}",
		"assert CFG['interval_s'] == 15 and CFG['consecutive'] == 2",
		"retained > T['trace_retained_fraction_max'] * T['trace_max_spans']",
		"record('GUARD_FINISHED', **{k: v for k, v in result.items() if k != 'schema'})",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("guard source lacks %q (output format assumption broken)", want)
		}
	}
	// Every check name the guard can emit is classified.
	for _, m := range regexp.MustCompile(`(?:^|[^A-Za-z0-9_])c\['([a-z_]+)'\]`).FindAllStringSubmatch(s, -1) {
		if _, ok := breachKind[m[1]]; !ok {
			t.Errorf("guard check %q has no breach kind", m[1])
		}
	}
	for _, m := range regexp.MustCompile(`\('([a-z_]+)', '[a-z_]+', T\[`).FindAllStringSubmatch(s, -1) {
		if breachKind[m[1]] != "ceiling" {
			t.Errorf("guard ceiling check %q is not classified as a ceiling", m[1])
		}
	}
	// The numeric ceilings live in the runner config generator and the
	// guard's test (both pinned by hash here).
	for _, p := range []struct{ path, sha string }{
		{"day8eng/c4-commander/make_stages_c4.py", "d3a9ea925b76c80824df9a2048db79cc34234d112a564c9da415925762feb122"},
		{"day8eng/c4-commander/test_guard_v4.py", "f07a8163c1f769c31e3fda4745673591b504f744ebe1b640018cf58b2eebc173"},
	} {
		got, raw := fileSHA(t, filepath.Join(repoRoot, p.path))
		if got != p.sha {
			t.Fatalf("%s sha256 %s, pinned %s", p.path, got, p.sha)
		}
		for k, v := range Ceilings {
			lit := fmt.Sprintf("'%s': %v", k, v)
			if k == "ingress_rps_max" {
				lit = "'ingress_rps_max': 3.0"
			}
			if !strings.Contains(string(raw), lit) {
				t.Errorf("%s does not carry %s", p.path, lit)
			}
		}
	}
}

// --- fixtures -------------------------------------------------------------

type fixture struct {
	dir   string
	files Files
	want  Expect
}

func loadFixture(t *testing.T, dir string) fixture {
	t.Helper()
	f, err := ReadState(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	cfgSHA, _ := fileSHA(t, filepath.Join(dir, "RUNNER.json"))
	recs, _, err := parseLedger(f.Ledger, stepOf(t, f.Ledger))
	if err != nil {
		t.Fatal(err)
	}
	var res result
	if err := json.Unmarshal(f.Result, &res); err != nil {
		t.Fatal(err)
	}

	return fixture{dir: dir, files: f, want: Expect{GuardSHA256: GuardV5SHA256, ConfigSHA256: cfgSHA, Step: res.Step, Namespace: res.Namespace,
		NotBefore: recs[0].at, Now: recs[len(recs)-1].at.Add(time.Minute), MaxAge: time.Hour}}
}

func stepOf(t *testing.T, ledger []byte) string {
	var r struct{ Step string }
	if err := json.Unmarshal(ledger[:bytes.IndexByte(ledger, '\n')], &r); err != nil {
		t.Fatal(err)
	}

	return r.Step
}

// derived loads a fixture emitted by the pinned guard v5 (testdata/derived-v5).
// testdata/derived is the earlier guard v4 set, kept byte-identical (the
// default-off goldens forbid editing base testdata); v5 changes only
// evaluate(), which the generator stubs, so both sets are equivalent up to
// pid, state_dir and hash chain (tools/day9/a5/compare_guard_fixtures.py).
func derived(t *testing.T, name string) fixture {
	return loadFixture(t, filepath.Join("testdata", "derived-v5", name))
}

func checks(v Verdict) []string {
	var out []string
	for _, b := range v.Breaches {
		out = append(out, b.Check+":"+b.Kind)
	}
	sort.Strings(out)

	return out
}

func TestDerivedFixtureProvenance(t *testing.T) {
	for dir, guard := range map[string]string{"derived-v5": GuardV5SHA256, "derived": GuardV4SHA256} {
		_, raw := fileSHA(t, filepath.Join("testdata", dir, "DERIVATION.json"))
		var d struct {
			Label       string `json:"label"`
			GuardSHA256 string `json:"guard_sha256"`
			Scenarios   map[string]struct {
				Outcome string `json:"outcome"`
			} `json:"scenarios"`
		}
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if d.GuardSHA256 != guard || !strings.HasPrefix(d.Label, "DERIVED") || len(d.Scenarios) != 9 {
			t.Fatalf("%s derivation record %+v", dir, d)
		}
	}
	// the historical v4-derived verdicts are refused under the v4 identity (B04, superseded)
	fx := loadFixture(t, filepath.Join("testdata", "derived", "pass_exited"))
	fx.want.GuardSHA256 = GuardV4SHA256
	if v := Evaluate(fx.files, fx.want); v.RuleID != RuleVerdictMissing || !strings.Contains(strings.Join(v.Reasons, " "), "superseded by v5") {
		t.Fatalf("v4 identity: %+v, want B04 naming guard v4 superseded", v)
	}
}

// TestDerivedFixtures: fixtures emitted by the pinned guard v5's own main()
// with stubbed observations (tools/day9/a5/derive_guard_fixtures.py).
func TestDerivedFixtures(t *testing.T) {
	cases := []struct {
		name    string
		rule    string
		outcome string
		checks  []string
		cleanup bool
	}{
		{"pass_exited", RuleNone, OutcomeExited, nil, true},
		{"breach_internal_rps", RuleCeilingBreach, OutcomeAborted, []string{"internal_http_rps:ceiling"}, true},
		{"breach_retry_rps", RuleCeilingBreach, OutcomeAborted, []string{"retry_rps:ceiling"}, true},
		{"breach_queue_depth", RuleCeilingBreach, OutcomeAborted, []string{"queue_depth:ceiling"}, true},
		{"breach_trace_capacity", RuleCeilingBreach, OutcomeAborted, []string{"trace_capacity:ceiling"}, true},
		{"breach_ingress_unobservable", RuleCeilingBreach, OutcomeAborted, []string{"ingress_rps:ceiling"}, true},
		{"breach_image_identity", RuleCeilingBreach, OutcomeAborted, []string{"image_identity:invariant"}, true},
		{"guard_error", RuleVerdictMissing, OutcomeGuardError, nil, true},
		{"exited_cleanup_unverified", RuleCeilingBreach, OutcomeExited, []string{"cleanup_verified:cleanup"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := derived(t, tc.name)
			v := Evaluate(fx.files, fx.want)
			if v.RuleID != tc.rule || v.Outcome != tc.outcome || v.CleanupVerified != tc.cleanup || fmt.Sprint(checks(v)) != fmt.Sprint(tc.checks) {
				t.Fatalf("verdict %+v, want rule %q outcome %s checks %v cleanup %t", v, tc.rule, tc.outcome, tc.checks, tc.cleanup)
			}
			if v2 := Read(filepath.Join(fx.dir, "state"), fx.want); v2.RuleID != v.RuleID {
				t.Fatalf("Read and Evaluate disagree: %+v vs %+v", v2, v)
			}
		})
	}
}

// TestRealHistoricalSamples: REAL Day 8 guard output (guard v2 5958e23c,
// testdata/real/PROVENANCE.txt). With the true guard identity the bridge
// refuses (B04, wrong guard). With the v5 identity substituted
// (COUNTERFACTUAL, format-compatibility only: v5 shares v2's ledger, result
// and abort serialization) the format parses and maps as expected.
func TestRealHistoricalSamples(t *testing.T) {
	cases := []struct {
		dir, cfgSHA, rule string
		checks            []string
	}{
		{"S1-E2-v2-pass", "7dc6a66c876310f0ec17eceeb53a7af8d2289b0f7a73d8b0f8395a5a47e0cbe4", RuleNone, nil},
		{"BSD-H0-v2-trace-abort", "939fd2188cb4de9d001e2f86b93b1fd21fce6817b5056622f8fa82eb75c6071c", RuleCeilingBreach, []string{"trace_capacity:ceiling"}},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			f, err := ReadState(filepath.Join("testdata", "real", tc.dir, "state"))
			if err != nil {
				t.Fatal(err)
			}
			recs, _, err := parseLedger(f.Ledger, stepOf(t, f.Ledger))
			if err != nil {
				t.Fatal(err)
			}
			var res result
			_ = json.Unmarshal(f.Result, &res)
			want := Expect{GuardSHA256: GuardV2SHA256, ConfigSHA256: tc.cfgSHA, Step: res.Step, Namespace: res.Namespace,
				NotBefore: recs[0].at, Now: recs[len(recs)-1].at.Add(time.Minute), MaxAge: time.Hour}
			if v := Evaluate(f, want); v.RuleID != RuleVerdictMissing || !strings.Contains(strings.Join(v.Reasons, " "), "guard v2") {
				t.Fatalf("true identity (v2): %+v, want B04 naming guard v2", v)
			}
			want.GuardSHA256 = GuardV5SHA256
			if v := Evaluate(f, want); v.RuleID != tc.rule || fmt.Sprint(checks(v)) != fmt.Sprint(tc.checks) {
				t.Fatalf("counterfactual v5 identity: %+v, want %q %v", v, tc.rule, tc.checks)
			}
		})
	}
}

// --- B04: missing, stale, wrong identity, tampered -------------------------

func expectB04(t *testing.T, name string, f Files, want Expect) {
	t.Helper()
	if v := Evaluate(f, want); v.RuleID != RuleVerdictMissing || len(v.Reasons) == 0 {
		t.Errorf("%s: %+v, want B04", name, v)
	}
}

func TestB04ExpectationAndStaleness(t *testing.T) {
	fx := derived(t, "pass_exited")
	if v := Evaluate(fx.files, fx.want); !v.OK() {
		t.Fatalf("baseline pass: %+v", v)
	}
	mut := map[string]func(e *Expect){
		"guard v2 sha":        func(e *Expect) { e.GuardSHA256 = GuardV2SHA256 },
		"guard v4 sha":        func(e *Expect) { e.GuardSHA256 = GuardV4SHA256 },
		"empty guard sha":     func(e *Expect) { e.GuardSHA256 = "" },
		"other guard sha":     func(e *Expect) { e.GuardSHA256 = strings.Repeat("f", 64) },
		"wrong config":        func(e *Expect) { e.ConfigSHA256 = strings.Repeat("0", 64) },
		"empty config":        func(e *Expect) { e.ConfigSHA256 = "" },
		"wrong step":          func(e *Expect) { e.Step = "D9-OTHER" },
		"empty step":          func(e *Expect) { e.Step = "" },
		"wrong namespace":     func(e *Expect) { e.Namespace = "arena-other" },
		"stale (old verdict)": func(e *Expect) { e.Now = e.Now.Add(2 * time.Hour) },
		"started before run":  func(e *Expect) { e.NotBefore = e.NotBefore.Add(time.Second) },
		"finished in future":  func(e *Expect) { e.Now = e.NotBefore.Add(time.Second) },
		"zero now":            func(e *Expect) { e.Now = time.Time{} },
		"zero not-before":     func(e *Expect) { e.NotBefore = time.Time{} },
		"zero max age":        func(e *Expect) { e.MaxAge = 0 },
		"not-before after now": func(e *Expect) {
			e.NotBefore = e.Now.Add(time.Second)
		},
	}
	for name, m := range mut {
		w := fx.want
		m(&w)
		expectB04(t, name, fx.files, w)
	}
}

func TestB04FilesMissingOrMalformed(t *testing.T) {
	pass := derived(t, "pass_exited")
	brk := derived(t, "breach_queue_depth")
	lines := bytes.SplitAfter(pass.files.Ledger, []byte("\n"))
	lines = lines[:len(lines)-1] // SplitAfter leaves a trailing empty element
	cases := map[string]struct {
		f    Files
		want Expect
	}{
		"empty ledger":                  {Files{Result: pass.files.Result}, pass.want},
		"empty result":                  {Files{Ledger: pass.files.Ledger}, pass.want},
		"ledger without GUARD_FINISHED": {Files{Ledger: bytes.Join(lines[:len(lines)-1], nil), Result: pass.files.Result}, pass.want},
		"ledger without newline":        {Files{Ledger: bytes.TrimSuffix(pass.files.Ledger, []byte("\n")), Result: pass.files.Result}, pass.want},
		"middle line edited":            {Files{Ledger: bytes.Replace(pass.files.Ledger, []byte(`"phase":"RUNNING"`), []byte(`"phase":"STARTING"`), 1), Result: pass.files.Result}, pass.want},
		"line dropped":                  {Files{Ledger: append(append([]byte{}, lines[0]...), bytes.Join(lines[2:], nil)...), Result: pass.files.Result}, pass.want},
		"result outcome flipped":        {Files{Ledger: brk.files.Ledger, Result: bytes.Replace(brk.files.Result, []byte(`"ABORTED"`), []byte(`"EXPERIMENT_EXITED"`), 1), Abort: brk.files.Abort}, brk.want},
		"result trailing data":          {Files{Ledger: pass.files.Ledger, Result: append(append([]byte{}, pass.files.Result...), []byte("{}")...)}, pass.want},
		"result unknown field":          {Files{Ledger: pass.files.Ledger, Result: bytes.Replace(pass.files.Result, []byte(`"outcome"`), []byte(`"forged": 1, "outcome"`), 1)}, pass.want},
		"result not json":               {Files{Ledger: pass.files.Ledger, Result: []byte("EXPERIMENT_EXITED\n")}, pass.want},
		"abort.json missing on ABORTED": {Files{Ledger: brk.files.Ledger, Result: brk.files.Result}, brk.want},
		"abort.json present on pass":    {Files{Ledger: pass.files.Ledger, Result: pass.files.Result, Abort: brk.files.Abort}, pass.want},
		"abort.json breaches differ":    {Files{Ledger: brk.files.Ledger, Result: brk.files.Result, Abort: bytes.Replace(brk.files.Abort, []byte("queue_depth"), []byte("retry_rps"), -1)}, brk.want},
		"ledger NaN":                    {Files{Ledger: bytes.Replace(pass.files.Ledger, []byte(`"elapsed_s":0.0`), []byte(`"elapsed_s":NaN`), 1), Result: pass.files.Result}, pass.want},
	}
	for name, tc := range cases {
		expectB04(t, name, tc.f, tc.want)
	}
}

func TestReadStateRefusals(t *testing.T) {
	src := filepath.Join("testdata", "derived-v5", "pass_exited", "state")
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := filepath.Join(base, "state")
	if err := os.Mkdir(st, 0o700); err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(filepath.Join(src, "GUARD-LEDGER.jsonl"))
	if err := os.Symlink(abs, filepath.Join(st, "GUARD-LEDGER.jsonl")); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(src, "GUARD-RESULT.json"))
	if err := os.WriteFile(filepath.Join(st, "GUARD-RESULT.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadState(st); err == nil {
		t.Fatal("symlinked ledger accepted")
	}
	fx := derived(t, "pass_exited")
	if v := Read(st, fx.want); v.RuleID != RuleVerdictMissing {
		t.Fatalf("Read over a symlinked ledger: %+v", v)
	}
	if v := Read(filepath.Join(base, "absent"), fx.want); v.RuleID != RuleVerdictMissing {
		t.Fatalf("absent state dir: %+v", v)
	}
}

// --- consistent re-chaining: weakened ceilings, forged streak, limitation ---

// rechain re-serializes a mutated ledger with a consistent hash chain and
// returns it with a matching GUARD-RESULT (what any same-UID writer can do).
func rechain(t *testing.T, f Files, mutate func(recs []map[string]any, result map[string]any) []map[string]any) Files {
	t.Helper()
	var recs []map[string]any
	for _, l := range bytes.Split(bytes.TrimSuffix(f.Ledger, []byte("\n")), []byte("\n")) {
		var m map[string]any
		d := json.NewDecoder(bytes.NewReader(l))
		d.UseNumber()
		if err := d.Decode(&m); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, m)
	}
	var result map[string]any
	d := json.NewDecoder(bytes.NewReader(f.Result))
	d.UseNumber()
	if err := d.Decode(&result); err != nil {
		t.Fatal(err)
	}
	if r := mutate(recs, result); r != nil {
		recs = r
	}
	var out bytes.Buffer
	prev := ""
	for i, m := range recs {
		m["previous_sha256"] = prev
		m["seq"] = i + 1
		if i == len(recs)-1 {
			result["ledger_head_sha256"] = prev
			data := map[string]any{}
			for k, v := range result {
				if k != "schema" {
					data[k] = v
				}
			}
			m["data"] = data
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, '\n')
		out.Write(raw)
		prev = sha256Hex(raw)
	}
	res, _ := json.Marshal(result)

	return Files{Ledger: out.Bytes(), Result: res, Abort: f.Abort}
}

func TestB04WeakenedCeilingsEvenWhenConsistent(t *testing.T) {
	fx := derived(t, "pass_exited")
	if v := Evaluate(rechain(t, fx.files, func([]map[string]any, map[string]any) []map[string]any { return nil }), fx.want); !v.OK() {
		t.Fatalf("identity re-chain must still pass: %+v", v)
	}
	for _, k := range []string{"internal_http_rps_max", "downstream_retry_rps_max", "queue_depth_max", "trace_max_spans", "trace_retained_fraction_max", "cumulative_http_requests_max", "ingress_rps_max", "disk_floor_gib", "mem_available_floor_gib", "wall_clock_s"} {
		for _, val := range []any{json.Number("1000000"), json.Number("0"), nil, "300"} {
			k, val := k, val
			f := rechain(t, fx.files, func(recs []map[string]any, _ map[string]any) []map[string]any {
				th := recs[0]["data"].(map[string]any)["thresholds"].(map[string]any)
				if val == nil {
					delete(th, k)
				} else {
					th[k] = val
				}

				return nil
			})
			// Raising a floor is not a weakening; skip those cases.
			if (k == "disk_floor_gib" || k == "mem_available_floor_gib" || k == "wall_clock_s") && val == json.Number("1000000") {
				if v := Evaluate(f, fx.want); !v.OK() {
					t.Errorf("%s=%v (stricter) refused: %+v", k, val, v)
				}

				continue
			}
			expectB04(t, fmt.Sprintf("%s=%v", k, val), f, fx.want)
		}
	}
	// Non-live policy.
	expectB04(t, "interval 5s", rechain(t, fx.files, func(recs []map[string]any, _ map[string]any) []map[string]any {
		recs[0]["data"].(map[string]any)["interval_s"] = json.Number("5")

		return nil
	}), fx.want)
	expectB04(t, "consecutive 3", rechain(t, fx.files, func(recs []map[string]any, _ map[string]any) []map[string]any {
		recs[0]["data"].(map[string]any)["consecutive"] = json.Number("3")

		return nil
	}), fx.want)
}

func TestB04ForgedStreak(t *testing.T) {
	fx := derived(t, "breach_queue_depth")
	f := rechain(t, fx.files, func(recs []map[string]any, _ map[string]any) []map[string]any {
		for i := len(recs) - 1; i >= 0; i-- {
			if recs[i]["stage"] == "TICK" {
				recs[i]["data"].(map[string]any)["streak"] = map[string]any{"queue_depth": json.Number("1")}

				break
			}
		}

		return nil
	})
	expectB04(t, "streak 1", f, fx.want)
}

// TestLimitationConsistentForgeryPasses documents (does not hide) that a
// fully consistent synthetic chain with the pinned ceilings passes: the
// ledger is a hash chain, not a signature (O3D B08 / H01). Converting an
// ABORTED run into a pass is possible for any writer of the state dir.
func TestLimitationConsistentForgeryPasses(t *testing.T) {
	fx := derived(t, "breach_queue_depth")
	if v := Evaluate(fx.files, fx.want); v.RuleID != RuleCeilingBreach {
		t.Fatalf("baseline: %+v", v)
	}
	f := rechain(t, fx.files, func(recs []map[string]any, result map[string]any) []map[string]any {
		var kept []map[string]any
		for _, r := range recs {
			switch r["stage"] {
			case "ABORT_DECIDED", "SIGTERM_SENT", "EXPERIMENT_STOPPED":
				continue
			case "TICK":
				r["data"].(map[string]any)["breaching"] = map[string]any{}
				r["data"].(map[string]any)["streak"] = map[string]any{}
			}
			kept = append(kept, r)
		}
		result["outcome"] = OutcomeExited
		delete(result, "breaches")
		delete(result, "experiment_stop")

		return kept
	})
	f.Abort = nil // the forger also deletes ABORT.json
	if v := Evaluate(f, fx.want); !v.OK() {
		t.Fatalf("expected the documented limitation (a consistent same-UID forgery passes); got %+v", v)
	}
}
