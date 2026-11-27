package export

import (
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
)

// TestFactoryKindDecision: the FACTORY_V2_EPISODE kind is decided from
// provenance only. Without a synthetic signature a SEALED_EXPORT needs an
// approval by an OPERATOR key: a TEST key is refused (E_UNTRUSTED_KEY), no
// approval is refused (E_APPROVAL_REQUIRED); a synthetic signature always
// gives SYNTHETIC_TEST, whatever approval is given.
func TestFactoryKindDecision(t *testing.T) {
	ap := func(purpose string) *approval.FactoryVerified {
		return &approval.FactoryVerified{Key: approval.AnchorKey{KeyID: "0123456789abcdef", Purpose: purpose},
			Approval: approval.FactoryApproval{Policy: approval.Policy{AllowedKind: bundle.KindSealedExport}}}
	}
	sigs := []string{"marker factory:ODYS-SYNTHETIC-SOURCE.json"}
	for name, c := range map[string]struct {
		sigs  []string
		allow bool
		ap    *approval.FactoryVerified
		code  string
		kind  string
	}{
		"TEST key, no signature":            {nil, false, ap(approval.PurposeTest), EUntrustedKey, ""},
		"TEST key, no signature, allowed":   {nil, true, ap(approval.PurposeTest), EUntrustedKey, ""},
		"no approval, no signature":         {nil, false, nil, EApprovalRequired, ""},
		"OPERATOR key, no signature":        {nil, false, ap(approval.PurposeOperator), "", bundle.KindSealedExport},
		"OPERATOR key, synthetic signature": {sigs, true, ap(approval.PurposeOperator), "", bundle.KindSyntheticTest},
		"synthetic without consent":         {sigs, false, ap(approval.PurposeOperator), ESyntheticMislabeled, ""},
	} {
		kind, _, err := decideFactoryKind(c.sigs, c.allow, c.ap)
		if CodeOf(err) != c.code || kind != c.kind {
			t.Errorf("%s: kind %q err %v, want kind %q code %q", name, kind, err, c.kind, c.code)
		}
	}
	if factoryApprovalPurpose() != approval.PurposeOperator {
		t.Fatal("the production rule must require an OPERATOR key")
	}
}

// TestPostSealGate (security re-review R-1): a SEALED_EXPORT whose source
// carries ODYS records but no lane D sequence evaluation refuses with
// E_POST_SEAL_UNVERIFIED; a source with no ODYS records at all, a source with
// a sequence evaluation, and a SYNTHETIC_TEST pass. A 5 s-only pack cannot
// withhold its only view.
func TestPostSealGate(t *testing.T) {
	ep := "ep-0123456789abcdef0123"
	for name, tc := range map[string]struct {
		kind              string
		seqEval           bool
		recs, govs, laneD int
		code              string
	}{
		"sealed, records, no sequence evaluation":    {bundle.KindSealedExport, false, 3, 0, 0, EPostSealUnverified},
		"sealed, governance only":                    {bundle.KindSealedExport, false, 0, 2, 0, EPostSealUnverified},
		"sealed, lane D intake only":                 {bundle.KindSealedExport, false, 0, 0, 1, EPostSealUnverified},
		"sealed, records and a sequence evaluation":  {bundle.KindSealedExport, true, 3, 2, 4, ""},
		"sealed, no ODYS records at all":             {bundle.KindSealedExport, false, 0, 0, 0, ""},
		"synthetic, records, no sequence evaluation": {bundle.KindSyntheticTest, false, 3, 2, 1, ""},
	} {
		err := postSealGate(tc.kind, ep, tc.seqEval, tc.recs, tc.govs, tc.laneD)
		if CodeOf(err) != tc.code && !(tc.code == "" && err == nil) {
			t.Errorf("%s: %v, want %q", name, err, tc.code)
		}
	}
	if _, ok := (packEntry{views: []packView{{is5s: true}}}).without5s(PostSealNotVerified); ok {
		t.Error("a 5 s-only pack withheld its only view")
	}
	e, ok := (packEntry{views: []packView{{}, {is5s: true, nested: true}}}).without5s(PostSealNotVerified)
	if !ok || len(e.views) != 1 || e.has5s() || e.nested5s != PostSealNotVerified {
		t.Errorf("withheld entry %+v", e)
	}
}
