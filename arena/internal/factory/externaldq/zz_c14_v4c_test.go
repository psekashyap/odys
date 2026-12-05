package externaldq

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// C14 integration (item 3): the v4c authority pins exactly the tools-lane
// files tools/data-quality/v4c (and their PROVENANCE.json), with the v4c schemas;
// v4 is unchanged.
func TestC14AuthorityV4CPinsTheDQ4CTools(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "..", "tools", "data-quality", "v4c")
	a := AuthorityV4CProposed()
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	var prov struct {
		Files map[string]string `json:"files"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "PROVENANCE.json"))
	if err != nil || json.Unmarshal(raw, &prov) != nil {
		t.Fatalf("PROVENANCE.json: %v", err)
	}
	for _, tl := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		b, err := os.ReadFile(filepath.Join(dir, a.FileNames[tl]))
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		if got := hex.EncodeToString(s[:]); got != a.Tools[tl] || prov.Files[a.FileNames[tl]] != got {
			t.Errorf("%s: file %s, pin %s, provenance %s", tl, got, a.Tools[tl], prov.Files[a.FileNames[tl]])
		}
	}
	if a.Status != StatusProposed || !a.ScenarioBound || !a.MultiActuator || !a.CompoundBound || a.DQSchema != "day8-eng.c3.stage-evidence-dq.v4c" ||
		a.EligibilitySchema != "day8-c4.training-eligibility.v4c" {
		t.Fatalf("v4c authority %+v", a)
	}
	v4 := AuthorityV4Proposed()
	if v4.MultiActuator || v4.CompoundBound || v4.Tools[ToolDQ] != "982973ef58ae813399bf53afba72e8d4787685dcdd3806856e5faa7812bdee4b" {
		t.Fatalf("v4 changed: %+v", v4)
	}
}

func compoundInvocation(a Authority) Invocation {
	return Invocation{Python: "/usr/bin/python3", ToolDir: "/tools", Authority: a, Stage: "P000002", StageDir: "/stage/P000002",
		Kind: "fault", SealFile: "/dq/STAGE-SEAL.sha256", ExpectActuator: "F-SERVICE-LATENCY", ExpectActuatorB: "F-POD-CRASH",
		ExpectCompound: "DC-1", ExpectPair: [2]string{"svc-011", "svc-017"}, OutDir: "/dq/out",
		Expect: Expectation{EpisodeID: "ep-x", WorldBundleSHA256: strings.Repeat("a", 64), SourceRevision: strings.Repeat("b", 40), GateSHA256: strings.Repeat("c", 64),
			ImageDigest: "sha256:" + strings.Repeat("d", 64), ClusterUID: "u", StageSealSHA256: strings.Repeat("e", 64), Scenario: "E4"}}
}

// The invoker argv under v4c is the tools-lane README argv for the compound
// episode, in the eligibility tool's own validator order; under v4 the
// compound fields change nothing; an incomplete compound expectation is
// refused before any tool runs.
func TestC14V4CCompoundArgv(t *testing.T) {
	inv := compoundInvocation(AuthorityV4CProposed())
	o, err := Plan(inv)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(o.DQArgv[3:], " ")
	want := "/tools/stage_evidence_dq_v4c.py /stage/P000002 fault --seal-file /dq/STAGE-SEAL.sha256 --expect-source " + strings.Repeat("b", 40) +
		" --expect-gate-sha " + strings.Repeat("c", 64) + " --expect-image sha256:" + strings.Repeat("d", 64) + " --expect-cluster-uid u" +
		" --expect-actuator F-SERVICE-LATENCY --expect-actuator F-POD-CRASH --expect-compound DC-1 --expect-pair svc-011 svc-017 --expect-scenario E4 --out /dq/out/dq.json"
	if got != want {
		t.Fatalf("v4c DQ argv\n got %s\nwant %s", got, want)
	}
	el := strings.Join(o.EligibilityArgv, " ")
	if !strings.HasSuffix(el, "--expect-actuator F-SERVICE-LATENCY --expect-actuator F-POD-CRASH --expect-compound DC-1 --expect-pair svc-011 svc-017 --expect-scenario E4") {
		t.Fatalf("v4c eligibility argv %s", el)
	}
	v4 := compoundInvocation(AuthorityV4Proposed())
	a, _ := Plan(v4)
	v4.ExpectActuatorB, v4.ExpectCompound, v4.ExpectPair = "", "", [2]string{}
	b, _ := Plan(v4)
	if strings.Join(a.DQArgv, " ") != strings.Join(b.DQArgv, " ") || strings.Contains(strings.Join(a.DQArgv, " "), "compound") {
		t.Fatalf("v4 argv changed by compound fields: %v", a.DQArgv)
	}
	for name, mut := range map[string]func(*Invocation){
		"no pair":      func(i *Invocation) { i.ExpectPair = [2]string{} },
		"same service": func(i *Invocation) { i.ExpectPair = [2]string{"svc-011", "svc-011"} },
		"no member B":  func(i *Invocation) { i.ExpectActuatorB = "" },
		"healthy kind": func(i *Invocation) { i.Kind = "healthy" },
		"no scenario":  func(i *Invocation) { i.Expect.Scenario = "" },
	} {
		i := compoundInvocation(AuthorityV4CProposed())
		mut(&i)
		if _, err := Plan(i); err == nil {
			t.Errorf("%s: compound invocation accepted", name)
		}
	}
}

// A v4c eligibility record lists expected_identity.actuator / pair; it
// decodes (v4's map[string]string refused it as unparseable), and the
// compound identity must be this slot's (refuse-only, X01).
func TestC14V4CExpectedIdentityBinding(t *testing.T) {
	rec := []byte(`{"schema":"day8-c4.training-eligibility.v4c","expected_identity":{"episode_id":"ep-x","bundle":"b","source":"s","gate":"g","image":"i","cluster_uid":"u","scenario":"E4",` +
		`"actuator":["F-SERVICE-LATENCY","F-POD-CRASH"],"compound":"DC-1","pair":["svc-011","svc-017"]}}`)
	var el eligibilityRecord
	if err := decodeOne(rec, &el); err != nil {
		t.Fatalf("a v4c record does not decode: %v", err)
	}
	if s, ok := idStr(el.ExpectedIdentity, "episode_id"); !ok || s != "ep-x" {
		t.Fatalf("episode_id %q %t", s, ok)
	}
	in := InputFrom(compoundInvocation(AuthorityV4CProposed()), Outputs{}, "")
	c := &collector{reasons: map[string]bool{}, rules: map[string]bool{}}
	checkCompoundIdentity(c, in, el)
	if len(c.reasons) != 0 {
		t.Fatalf("matching compound identity refused: %v", c.reasons)
	}
	for name, edit := range map[string]string{
		"swapped actuators": strings.Replace(string(rec), `["F-SERVICE-LATENCY","F-POD-CRASH"]`, `["F-POD-CRASH","F-SERVICE-LATENCY"]`, 1),
		"other pair":        strings.Replace(string(rec), `["svc-011","svc-017"]`, `["svc-011","svc-018"]`, 1),
		"no compound":       strings.Replace(string(rec), `"compound":"DC-1",`, ``, 1),
		"one actuator":      strings.Replace(string(rec), `["F-SERVICE-LATENCY","F-POD-CRASH"]`, `"F-SERVICE-LATENCY"`, 1),
	} {
		var e eligibilityRecord
		if err := decodeOne([]byte(edit), &e); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		c := &collector{reasons: map[string]bool{}, rules: map[string]bool{}}
		checkCompoundIdentity(c, in, e)
		if c.rule() != RuleX01 {
			t.Errorf("%s: compound identity not refused (%v)", name, c.reasons)
		}
	}
	// A v4 (single-actuator) authority never carries the compound identity.
	if in4 := InputFrom(compoundInvocation(AuthorityV4Proposed()), Outputs{}, ""); in4.ExpectCompound != "" || in4.ExpectActuators != nil {
		t.Fatalf("v4 input carries compound identities: %+v", in4)
	}
}
