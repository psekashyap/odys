package externaldq

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

// Day 9 release closure: dq_v3 (tools/data-quality/v3), judged here on REAL tool
// outputs produced with exactly the Plan argv (testdata/PROVENANCE.txt).

var v3Tools = "../../../../tools/data-quality/v3"

const (
	sealS1H0       = "37ff7d0616f2dce364b6904814e4008292e3d8ca68ad4c7cdfd52c32821a922e"
	sealS1H0New    = "b1f05409d938de3561c838f75ac7256c4eea288f73f695a9fba4054876796dd6"
	clusterNewTest = "5e5e0002-0000-4000-8000-5e5e00000002"
)

// adoptedForTest is the measured v3 generation with its status flipped, so the tests can
// show what Evaluate would decide once a human adopts it. It is never
// returned by the package.
func adoptedForTest() Authority {
	a := measured(AuthorityV3Proposed())
	a.Status = StatusAuthoritative

	return a
}

func TestV3ToolsAreMeasuredNotPinned(t *testing.T) {
	if a := AuthorityV3Proposed(); a.Tools != nil || a.Validate() == nil {
		t.Fatalf("the constructor pins tool hashes: %+v", a.Tools)
	}
	a := measured(AuthorityV3Proposed())
	if err := a.Validate(); err != nil {
		t.Fatal(err)
	}
	for tool, name := range a.FileNames {
		b, err := os.ReadFile(filepath.Join(v3Tools, name))
		if err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		if got := hex.EncodeToString(s[:]); got != a.Tools[tool] {
			t.Errorf("%s: file sha256 %s, measured %s", name, got, a.Tools[tool])
		}
	}
}

// D9-025: the controller passes kind healthy/fault; the v1 eligibility tool
// then writes a non-episode record (NOT_APPLICABLE), so under the current
// authoritative pins no Day 9 slot can ever be externally eligible.
func TestD9025V1HealthyKindIsNeverASlotVerdict(t *testing.T) {
	dq, el := stage(t, "v1-S1-H0-healthy")
	v := Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectS1H0(sealS1H0), InternalTrainable))
	want(t, v, false, RuleX01, "KIND:")
}

func TestV3HealthyKindIsAnEpisodeVerdict(t *testing.T) {
	dq, el := stage(t, "v3-S1-H0-healthy")
	v := Evaluate(input(measured(AuthorityV3Proposed()), v3Tools, dq, el, expectS1H0(sealS1H0), InternalTrainable))
	want(t, v, false, RuleX02, "AUTHORITY_NOT_ADOPTED")
	if v.ExternalVerdict != ExternalEligible || len(v.Reasons) != 1 {
		t.Fatalf("v3 comparison verdict %+v", v)
	}
	want(t, Evaluate(input(adoptedForTest(), v3Tools, dq, el, expectS1H0(sealS1H0), InternalTrainable)), true, RuleNone)
}

// A4-P1-2 end to end: a stage from a cluster other than Day 8's is eligible
// under its own cluster and refused under any other.
func TestV3NewClusterIsJudgedUnderItsOwnCluster(t *testing.T) {
	dq, el := stage(t, "v3-S1-H0-newcluster")
	x := expectS1H0(sealS1H0New)
	x.ClusterUID = clusterNewTest
	want(t, Evaluate(input(adoptedForTest(), v3Tools, dq, el, x, InternalTrainable)), true, RuleNone)
	want(t, Evaluate(input(adoptedForTest(), v3Tools, dq, el, expectS1H0(sealS1H0New), InternalTrainable)), false, RuleX01, "IDENTITY_MISMATCH")
}

func TestV3GenerationsDoNotMix(t *testing.T) {
	dq, el := stage(t, "v3-S1-H0-healthy")
	want(t, Evaluate(input(measured(AuthorityV1()), v1Tools, dq, el, expectS1H0(sealS1H0), InternalTrainable)), false, RuleX02, "DQ_SCHEMA", "ELIGIBILITY_SCHEMA")
	dq1, el1 := stage(t, "v1-K-H0")
	want(t, Evaluate(input(adoptedForTest(), v3Tools, dq1, el1, expectKH0(), InternalTrainable)), false, RuleX02, "DQ_SCHEMA", "ELIGIBILITY_SCHEMA")
}
