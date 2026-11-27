package factory

import "testing"

func TestExplicitProvenancePairs(t *testing.T) {
	for _, tc := range []struct {
		s     SelectionMode
		m     QualificationMode
		valid bool
	}{
		{SelectionCampaignSampling, QualificationNone, true},
		{SelectionQualificationTarget, QualificationCanary, true},
		{SelectionCampaignSampling, QualificationCanary, false},
		{SelectionQualificationTarget, QualificationNone, false},
		{"UNKNOWN", QualificationCanary, false},
		{SelectionCampaignSampling, "UNKNOWN", false},
		{SelectionQualificationTarget, QualificationLive, true},
		{SelectionOperatorPinned, QualificationLive, true},
		{SelectionOperatorPinned, QualificationCanary, true},
	} {
		if ValidProvenancePair(tc.s, tc.m) != tc.valid {
			t.Errorf("pair %s/%s expected %t", tc.s, tc.m, tc.valid)
		}
	}
}
