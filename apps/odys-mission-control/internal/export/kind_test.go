package export

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// TestDecideKind pins the kind decision. It is a pure function of the
// verified provenance; no evidence is fabricated to exercise it.
func TestDecideKind(t *testing.T) {
	op := &approval.Verified{Key: approval.AnchorKey{KeyID: "k", Purpose: approval.PurposeOperator},
		Approval: approval.Approval{Policy: approval.Policy{AllowedKind: bundle.KindSealedExport}}}
	test := &approval.Verified{Key: approval.AnchorKey{KeyID: "k", Purpose: approval.PurposeTest},
		Approval: approval.Approval{Policy: approval.Policy{AllowedKind: bundle.KindSealedExport}}}
	sigs := []string{"marker ODYS-SYNTHETIC-SOURCE.json"}
	cases := []struct {
		name           string
		sigs           []string
		allowSynthetic bool
		ap             *approval.Verified
		kind, code     string
	}{
		{"synthetic, not allowed", sigs, false, nil, "", ESyntheticMislabeled},
		{"synthetic, OPERATOR approval, not allowed", sigs, false, op, "", ESyntheticMislabeled},
		{"synthetic, allowed", sigs, true, nil, bundle.KindSyntheticTest, ""},
		{"synthetic, allowed, OPERATOR approval: never upgraded", sigs, true, op, bundle.KindSyntheticTest, ""},
		{"no signature, no approval: never auto-authorized", nil, true, nil, "", EApprovalRequired},
		{"no signature, no approval, synthetic not allowed", nil, false, nil, "", EApprovalRequired},
		{"no signature, TEST key", nil, false, test, "", EUntrustedKey},
		{"no signature, OPERATOR approval", nil, false, op, bundle.KindSealedExport, ""},
	}
	for _, c := range cases {
		kind, _, err := decideKind(c.sigs, c.allowSynthetic, c.ap)
		if kind != c.kind || CodeOf(err) != c.code {
			t.Errorf("%s: got %q %v, want %q %s", c.name, kind, err, c.kind, c.code)
		}
	}
}

func TestLargeRealEvidenceBlocked(t *testing.T) {
	big := &slotData{slot: "P000002", verified: &archive.Verified{BrainViewSize: resource.LargeRealEvidenceBytes + 1}}
	small := &slotData{slot: "P000001", verified: &archive.Verified{BrainViewSize: 1 << 20}}
	if err := realEvidenceSize(bundle.KindSealedExport, []*slotData{small, big}, 0); CodeOf(err) != EResourceLimit ||
		!strings.Contains(err.Error(), "max_real_brainview_bytes") {
		t.Fatalf("large real BrainView: %v", err)
	}
	if err := realEvidenceSize(bundle.KindSealedExport, []*slotData{small}, 0); err != nil {
		t.Fatalf("small real BrainView: %v", err)
	}
	// an operator-raised bound admits it
	if err := realEvidenceSize(bundle.KindSealedExport, []*slotData{small, big}, 2*resource.LargeRealEvidenceBytes); err != nil {
		t.Fatalf("raised bound: %v", err)
	}
	// synthetic performance fixtures stay usable at any size within budget
	if err := realEvidenceSize(bundle.KindSyntheticTest, []*slotData{big}, 0); err != nil {
		t.Fatalf("synthetic: %v", err)
	}
}
