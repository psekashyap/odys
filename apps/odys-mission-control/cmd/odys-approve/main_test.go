package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// TEST keys and LABELLED SYNTHETIC evidence only, in test temp directories.

func TestKeygenRefusesGitCheckout(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	err := run([]string{"keygen", "--operator", "TEST", "--purpose", "TEST", "--key-out", filepath.Join(dir, "sub", "key.json"),
		"--anchor-out", filepath.Join(t.TempDir(), "anchor.json")}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "git checkout") {
		t.Fatalf("signing key written inside a git checkout: %v", err)
	}
}

func TestKeygenSignVerify(t *testing.T) {
	keys := t.TempDir()
	key, anchor := filepath.Join(keys, "key.json"), filepath.Join(keys, "anchor.json")
	var out, errb bytes.Buffer
	if err := run([]string{"keygen", "--operator", "TEST OPERATOR", "--purpose", "TEST", "--key-out", key, "--anchor-out", anchor}, &out, &errb); err != nil {
		t.Fatal(err, errb.String())
	}
	if fi, _ := os.Stat(key); fi.Mode().Perm() != 0o600 {
		t.Fatalf("signing key mode %v", fi.Mode().Perm())
	}
	if b, _ := os.ReadFile(anchor); bytes.Contains(b, []byte("private_key")) {
		t.Fatal("the trust anchor holds a private key")
	}
	m := regexp.MustCompile(`trust-anchor-sha256 ([0-9a-f]{64})`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("keygen did not print the anchor identity to pin: %s", out.String())
	}
	pinned := m[1]
	ev, err := synth.WriteEvidence(t.TempDir(), synth.Default)
	if err != nil {
		t.Fatal(err)
	}
	o := export.Options{EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot, CaseResult: ev.CaseResult, AllowSynthetic: true, PlanSources: true,
		Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")}
	res, err := export.Run(o)
	if err != nil {
		t.Fatal(err)
	}
	planB, _ := json.Marshal(res.Plan)
	planF := filepath.Join(t.TempDir(), "consumed.json")
	_ = os.WriteFile(planF, planB, 0o644)
	oracleRec := filepath.Join(t.TempDir(), "ORACLE.json")
	_ = os.WriteFile(oracleRec, []byte(`{"schema":"odys.oracle.v1","arena_revision":"614ed667c29a4ca94f823b64965d1bf25f6b3009"}`), 0o644)
	ap := filepath.Join(t.TempDir(), "approval.json")
	err = run([]string{"sign", "--key", key, "--out", ap, "--approval-id", "test-1", "--statement", "TEST FIXTURE",
		"--evidence-root", ev.Root, "--case", ev.CaseRoot, "--case-result", ev.CaseResult, "--destination", filepath.Join(t.TempDir(), "b"),
		"--classification", filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json"), "--oracle-record", oracleRec, "--consumed-sources", planF}, &out, &errb)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"verify", "--approval", ap, "--trust-anchor", anchor}, &out, &errb); err == nil {
		t.Fatal("verified against an unpinned anchor")
	}
	if err := run([]string{"verify", "--approval", ap, "--trust-anchor", anchor, "--trust-anchor-sha256", pinned}, &out, &errb); err != nil || !strings.HasPrefix(out.String(), "VERIFIED ") {
		t.Fatalf("verify: %v %s", err, out.String())
	}
	if !strings.Contains(out.String(), "do not establish genuine Day 9 provenance") {
		t.Fatal("verification output omits the provenance disclaimer")
	}
}

// TestSignFactory: sign-factory signs only with a key the pinned anchor
// lists as OPERATOR (a disposable one here, in a test temp directory), never
// a synthetic plan, and verifies what it wrote; a TEST key, a key outside
// the anchor and an anchor that lists the key as TEST are refused; the
// result verifies with verify-factory and, on the synthetic fixture, is
// never upgraded to a SEALED_EXPORT by the export.
func TestSignFactory(t *testing.T) {
	keys := t.TempDir()
	var out, errb bytes.Buffer
	keygen := func(name, purpose string) (key, anchor, pinned string) {
		t.Helper()
		key, anchor = filepath.Join(keys, name+".key.json"), filepath.Join(keys, name+".anchor.json")
		out.Reset()
		if err := run([]string{"keygen", "--operator", "odys-test " + name, "--purpose", purpose, "--key-out", key, "--anchor-out", anchor}, &out, &errb); err != nil {
			t.Fatal(err, errb.String())
		}
		m := regexp.MustCompile(`trust-anchor-sha256 ([0-9a-f]{64})`).FindStringSubmatch(out.String())
		if m == nil {
			t.Fatal(out.String())
		}
		return key, anchor, m[1]
	}
	opKey, opAnchor, opPinned := keygen("op", "OPERATOR")
	testKey, testAnchor, testPinned := keygen("test", "TEST")
	_, otherAnchor, otherPinned := keygen("other", "OPERATOR")
	src := testkit.WriteFactoryFixture(t, filepath.Join(t.TempDir(), "src"), testkit.FactoryPlant{})
	classification := filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json")
	opts := export.FactoryOptions{EvidenceRoot: src.Root, Episode: src.Factory, ODYS: src.ODYS, Pack: src.Pack, EpisodeID: src.EpisodeID,
		AllowSynthetic: true, Classification: classification, PlanSources: true}
	res, err := export.RunFactoryEpisode(opts)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeJSON := func(name string, v any) string {
		b, _ := json.Marshal(v)
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	syntheticPlan := writeJSON("plan-synthetic.json", res.FactoryPlan)
	reviewed := *res.FactoryPlan
	reviewed.SyntheticSignatures = []string{} // stands for a reviewed non-synthetic plan
	plan := writeJSON("plan.json", reviewed)
	oracleRec := writeJSON("ORACLE.json", map[string]string{"schema": "odys.oracle.v1", "arena_revision": "614ed667c29a4ca94f823b64965d1bf25f6b3009"})
	dest := filepath.Join(t.TempDir(), "bundle")
	sign := func(key, anchor, pinned, plan, outName string) error {
		out.Reset()
		return run([]string{"sign-factory", "--key", key, "--out", filepath.Join(dir, outName), "--approval-id", "factory-test-1",
			"--statement", "TEST FIXTURE", "--evidence-root", src.Root, "--plan", plan, "--destination", dest, "--classification", classification,
			"--oracle-record", oracleRec, "--trust-anchor", anchor, "--trust-anchor-sha256", pinned}, &out, &errb)
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"TEST key":               {sign(testKey, testAnchor, testPinned, plan, "a1.json"), "OPERATOR key only"},
		"key outside the anchor": {sign(opKey, otherAnchor, otherPinned, plan, "a2.json"), "not in the pinned trust anchor"},
		"unpinned anchor":        {sign(opKey, opAnchor, strings.Repeat("0", 64), plan, "a3.json"), "not the pinned trust anchor"},
		"synthetic plan":         {sign(opKey, opAnchor, opPinned, syntheticPlan, "a4.json"), "synthetic"},
		"anchor lists it as TEST": {func() error {
			k, a, p := relabelAnchor(t, opKey, opAnchor, "TEST")
			return sign(k, a, p, plan, "a5.json")
		}(), "OPERATOR key only"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal containing %q", name, c.err, c.want)
		}
	}
	for _, n := range []string{"a1.json", "a2.json", "a3.json", "a4.json", "a5.json"} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			t.Errorf("a refused sign-factory wrote %s", n)
		}
	}
	if err := sign(opKey, opAnchor, opPinned, plan, "approval.json"); err != nil {
		t.Fatal(err)
	}
	ap := filepath.Join(dir, "approval.json")
	out.Reset()
	if err := run([]string{"verify-factory", "--approval", ap, "--trust-anchor", opAnchor, "--trust-anchor-sha256", opPinned}, &out, &errb); err != nil ||
		!strings.HasPrefix(out.String(), "VERIFIED ") || !strings.Contains(out.String(), "(OPERATOR)") {
		t.Fatalf("verify-factory: %v %s", err, out.String())
	}
	if err := run([]string{"verify", "--approval", ap, "--trust-anchor", opAnchor, "--trust-anchor-sha256", opPinned}, &out, &errb); err == nil {
		t.Fatal("a factory approval verified as a Day 9 approval")
	}
	// the synthetic source is never upgraded, whatever key approved it
	opts.PlanSources, opts.Out, opts.Approval, opts.TrustAnchor, opts.TrustAnchorSHA256 = false, dest, ap, opAnchor, opPinned
	r, err := export.RunFactoryEpisode(opts)
	if err != nil {
		t.Fatal(err)
	}
	if r.Kind != "SYNTHETIC_TEST" || r.Provenance.Approval.KeyPurpose != "OPERATOR" {
		t.Fatalf("kind %s approval %+v", r.Kind, r.Provenance.Approval)
	}
}

// relabelAnchor writes a copy of anchor in which the key is listed with
// purpose, and a key file copy whose self-declared purpose agrees.
func relabelAnchor(t *testing.T, key, anchor, purpose string) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	var sk approval.SigningKey
	var an approval.Anchor
	for p, v := range map[string]any{key: &sk, anchor: &an} {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	sk.Purpose = purpose
	for i := range an.Keys {
		an.Keys[i].Purpose = purpose
	}
	kb, _ := approval.MarshalSigningKey(sk)
	ab, _ := approval.MarshalAnchor(an.Keys...)
	k, a := filepath.Join(dir, "key.json"), filepath.Join(dir, "anchor.json")
	if err := os.WriteFile(k, kb, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(a, ab, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ab)

	return k, a, hex.EncodeToString(sum[:])
}
