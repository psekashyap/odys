package pilotgate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// NF-GATE Track B items 1 and 2 (SYNTHETIC: fake judge, synthetic receipt
// envelopes; nothing here is live evidence).

// embeddedPilotSHA256 is the embedded revision-2 anchor (docs/day9/nf/
// B-AUTH-1-REV3.md): LoadPilot is unchanged.
const embeddedPilotSHA256 = "64f2bb52b0dfb92e24ad442d152aa87fec7551886daa4cbd3b28db610c102582"

func shaHex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// rev3 is a SYNTHETIC revision-3 (case-partitioned) pilot authority built
// from the embedded one, written to a file, with a schedule derived from it.
type rev3 struct {
	fixture
	authPath string
	raw      []byte
}

func newRev3(t *testing.T) rev3 {
	t.Helper()
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["authority_revision"] = production.PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": "nfgate-synthetic", "case_index": 1, "case_count": 4}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	s, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: testRuntime, Epoch: 1, Judge: judge{}})
	if err != nil {
		t.Fatal(err)
	}
	sraw, ssha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "SCHEDULE.json")
	if err := os.WriteFile(path, sraw, 0o444); err != nil {
		t.Fatal(err)
	}
	auth := filepath.Join(dir, "D9-PILOT-REV3.json")
	if err := os.WriteFile(auth, raw, 0o444); err != nil {
		t.Fatal(err)
	}

	return rev3{fixture: fixture{s: s, sched: sched, path: path, sha: ssha}, authPath: auth, raw: raw}
}

// external is slot i's input with the authority taken from the environment
// (the arena-gate path: Input.Sealed nil).
func (r rev3) external(t *testing.T, i int, env map[string]string) Input {
	in := r.input(t, i, env)
	in.Sealed = nil

	return in
}

func (r rev3) env(extra map[string]string) map[string]string {
	e := map[string]string{EnvPilotAuthority: r.authPath, EnvPilotAuthoritySHA256: shaHex(r.raw)}
	for k, v := range extra {
		e[k] = v
	}

	return e
}

func TestNFGateEmbeddedAuthorityIsUnchanged(t *testing.T) {
	s, err := production.LoadPilot()
	if err != nil || s.SHA256 != embeddedPilotSHA256 || s.Authority.AuthorityRevision != production.PilotAuthorityRevision {
		t.Fatalf("embedded pilot authority %s rev %d: %v", s.SHA256, s.Authority.AuthorityRevision, err)
	}
	for name, getenv := range map[string]func(string) string{"nil getenv": nil, "both unset": func(string) string { return "" }} {
		got, src, err := LoadAuthority(getenv, "", "", "")
		if err != nil || src != AuthorityEmbedded || got.SHA256 != embeddedPilotSHA256 || string(got.Raw) != string(s.Raw) {
			t.Fatalf("%s: %s %s %v", name, src, got.SHA256, err)
		}
	}
	// The embedded path is the unchanged one: a healthy rev-2 claim with no
	// NF-GATE environment verifies and records EMBEDDED.
	f := newFixture(t, nil)
	in := f.input(t, f.first(factory.EpisodeModeHealthy), nil)
	in.Sealed = nil
	a, reason, err := VerifyAdmission(in)
	if err != nil || a.AuthoritySource != AuthorityEmbedded || a.AuthoritySHA256 != embeddedPilotSHA256 || a.ProviderQualifyOperator != "" {
		t.Fatalf("embedded healthy claim: %+v %s %v", a, reason, err)
	}
}

func TestNFGateExternalRevision3AuthorityIsAdmitted(t *testing.T) {
	r := newRev3(t)
	h := r.first(factory.EpisodeModeHealthy)
	a, reason, err := VerifyAdmission(r.external(t, h, r.env(nil)))
	if err != nil || a.AuthoritySource != AuthorityExternal || a.AuthoritySHA256 != shaHex(r.raw) || a.Slot.Empty || a.Pending != nil {
		t.Fatalf("external rev-3 healthy claim: %+v %s %v", a, reason, err)
	}
	// Without the environment, the same rev-3 claim is refused: the
	// embedded rev-2 authority is not the context's (the bug NF-GATE fixes).
	if _, _, reason, err := VerifyPending(r.external(t, h, nil)); err == nil || (reason != production.RefuseAuthorityMismatch && reason != production.RefuseScheduleInvalid) {
		t.Fatalf("rev-3 claim against the embedded authority: %s %v", reason, err)
	}
}

func TestNFGateExternalAuthorityRefusals(t *testing.T) {
	r := newRev3(t)
	h := r.first(factory.EpisodeModeHealthy)
	dir := t.TempDir()
	write := func(name string, raw []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0o444); err != nil {
			t.Fatal(err)
		}
		return p
	}
	base, _ := production.LoadPilot()
	rev2 := write("rev2.json", base.Raw)
	other := append(append([]byte(nil), r.raw...), '\n')
	otherPath := write("rev3-other.json", other)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(r.authPath, link); err != nil {
		t.Fatal(err)
	}
	good := shaHex(r.raw)
	for name, tc := range map[string]struct {
		env    map[string]string
		mutate func(*Input)
	}{
		"path only (partial)":    {map[string]string{EnvPilotAuthority: r.authPath}, nil},
		"sha only (partial)":     {map[string]string{EnvPilotAuthoritySHA256: good}, nil},
		"wrong sha":              {map[string]string{EnvPilotAuthority: r.authPath, EnvPilotAuthoritySHA256: strings.Repeat("0", 64)}, nil},
		"malformed sha":          {map[string]string{EnvPilotAuthority: r.authPath, EnvPilotAuthoritySHA256: "ABC"}, nil},
		"relative path":          {map[string]string{EnvPilotAuthority: "authority/D9-PILOT-REV3.json", EnvPilotAuthoritySHA256: good}, nil},
		"symlink":                {map[string]string{EnvPilotAuthority: link, EnvPilotAuthoritySHA256: good}, nil},
		"missing file":           {map[string]string{EnvPilotAuthority: filepath.Join(dir, "absent.json"), EnvPilotAuthoritySHA256: good}, nil},
		"file is not the pin":    {map[string]string{EnvPilotAuthority: otherPath, EnvPilotAuthoritySHA256: good}, nil},
		"pin is not the context": {map[string]string{EnvPilotAuthority: otherPath, EnvPilotAuthoritySHA256: shaHex(other)}, nil},
		"external revision 2": {map[string]string{EnvPilotAuthority: rev2, EnvPilotAuthoritySHA256: embeddedPilotSHA256},
			func(in *Input) { in.Context.CampaignAuthoritySHA256 = embeddedPilotSHA256 }},
		"other kube context":     {r.env(nil), func(in *Input) { in.KubeContext = "kind-arena-day9" }},
		"no kube context":        {r.env(nil), func(in *Input) { in.KubeContext = "" }},
		"other declared cluster": {r.env(map[string]string{EnvClusterUID: "5e5e0007-0000-4000-8000-5e5e00000007"}), nil},
	} {
		in := r.external(t, h, tc.env)
		if tc.mutate != nil {
			tc.mutate(&in)
		}
		if _, _, reason, err := VerifyPending(in); err == nil || reason != RefuseAuthorityInvalid {
			t.Errorf("%s: %s %v", name, reason, err)
		}
	}
	// The same external revision-2 bytes are only ever the embedded anchor:
	// with no environment the rev-2 claim verifies against LoadPilot.
	f := newFixture(t, nil)
	in := f.input(t, f.first(factory.EpisodeModeHealthy), nil)
	in.Sealed = nil
	if _, _, reason, err := VerifyPending(in); err != nil {
		t.Fatalf("embedded rev-2 claim: %s %v", reason, err)
	}
}

func TestNFGateProviderPolicy(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if p, op, err := ProviderPolicy(nil); err != nil || p.AllowProviderUnverified || op != "" || p != slotgatea.DefaultPolicy() {
		t.Fatalf("nil getenv: %+v %q %v", p, op, err)
	}
	if p, op, err := ProviderPolicy(env(nil)); err != nil || p.AllowProviderUnverified || op != "" {
		t.Fatalf("no opt-in: %+v %q %v", p, op, err)
	}
	p, op, err := ProviderPolicy(env(map[string]string{EnvAllowProviderUnverified: "true", EnvProviderQualifyOperator: "Named Operator"}))
	want := slotgatea.DefaultPolicy()
	want.AllowProviderUnverified = true
	if err != nil || p != want || op != "Named Operator" {
		t.Fatalf("opt-in: %+v %q %v", p, op, err)
	}
	for name, m := range map[string]map[string]string{
		"allow without operator": {EnvAllowProviderUnverified: "true"},
		"operator without allow": {EnvProviderQualifyOperator: "Named Operator"},
		"allow false":            {EnvAllowProviderUnverified: "false", EnvProviderQualifyOperator: "Named Operator"},
		"allow not exactly true": {EnvAllowProviderUnverified: "TRUE", EnvProviderQualifyOperator: "Named Operator"},
		"blank operator":         {EnvAllowProviderUnverified: "true", EnvProviderQualifyOperator: "   "},
		"padded operator":        {EnvAllowProviderUnverified: "true", EnvProviderQualifyOperator: " Named Operator"},
	} {
		if _, _, err := ProviderPolicy(env(m)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Through VerifyPending: a partial opt-in refuses every claim; the
	// opt-in reaches the pending admission's policy and is recorded.
	f := newFixture(t, nil)
	h, fi := f.first(factory.EpisodeModeHealthy), f.first(factory.EpisodeModeControlledFault)
	if _, _, reason, err := VerifyPending(f.input(t, h, map[string]string{EnvAllowProviderUnverified: "true"})); err == nil || reason != RefuseProviderOptInBad {
		t.Fatalf("partial opt-in: %s %v", reason, err)
	}
	pending, _ := pendingFor(t, f, fi, testUID)
	if pending.Policy.AllowProviderUnverified {
		t.Fatal("a pending admission allows provider-unverified families without the opt-in")
	}
	in := f.input(t, h, map[string]string{EnvAllowProviderUnverified: "true", EnvProviderQualifyOperator: "Named Operator"})
	if a, reason, err := VerifyAdmission(in); err != nil || a.ProviderQualifyOperator != "Named Operator" {
		t.Fatalf("recorded opt-in: %+v %s %v", a, reason, err)
	}
}

// A Kafka (IMPLEMENTED_UNVERIFIED) slot receipt is refused by the default
// policy as such; under the human opt-in that refusal is lifted (the
// receipt is then judged on its evidence; this SYNTHETIC one has none, the
// qualification package issues no Kafka receipt offline).
func TestNFGateProviderSlotReceiptNeedsTheOptIn(t *testing.T) {
	observed := qualification.EnvironmentIdentity{KubeContext: "kind-arena-day6", ClusterUID: testUID}
	now := func() time.Time { return time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC) }
	receipt := []byte(`{"schema":"synthetic"}`)
	mk := func(p slotgatea.Policy) *Pending {
		return &Pending{Receipt: receipt, DeclaredClusterUID: testUID, Policy: p, Now: now, Binding: production.PilotFaultBinding{WorldBundleSHA256: strings.Repeat("b", 64),
			ActuatorID: "F-KAFKA-CONSUMER-SLOWDOWN", Family: "KAFKA_CONSUMER_SLOWDOWN", TargetKind: "kafka", TargetService: "svc-004", TargetSlot: "q0",
			Params: map[string]int64{"partition": -1}, ReceiptSHA256: shaHex(receipt)}}
	}
	unverified := func(v slotgatea.Verdict) bool { return strings.Contains(strings.Join(v.Reasons, ";"), "IMPLEMENTED_UNVERIFIED") }
	def, _, _ := ProviderPolicy(nil)
	v, reason, err := mk(def).AdmitObserved(observed, testBuild, nil, nil)
	if err == nil || reason != production.RefuseGateAAttestationRejected || !unverified(v) {
		t.Fatalf("kafka receipt under the default policy: %s %v %v", reason, err, v.Reasons)
	}
	opt, _, _ := ProviderPolicy(func(k string) string {
		return map[string]string{EnvAllowProviderUnverified: "true", EnvProviderQualifyOperator: "Named Operator"}[k]
	})
	if v, _, _ := mk(opt).AdmitObserved(observed, testBuild, nil, nil); unverified(v) {
		t.Fatalf("the opt-in did not reach the admission: %v", v.Reasons)
	}
}
