package main

import (
	"bytes"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

func TestGateRejectsProductionCanaryRelabellingBeforeClusterAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*factory.CampaignContext)
	}{
		{"hybrid", func(c *factory.CampaignContext) { c.QualificationMode = factory.QualificationCanary }},
		{"qualification_target_on_production_v2", func(c *factory.CampaignContext) {
			c.SelectionMode = factory.SelectionQualificationTarget
			c.QualificationMode = factory.QualificationCanary
		}},
		{"canary_relabel_without_authority", func(c *factory.CampaignContext) {
			c.Schema = factory.CampaignContextSchemaTargetedCanary
			c.SelectionMode = factory.SelectionQualificationTarget
			c.QualificationMode = factory.QualificationCanary
			c.ProductionSelection = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, d, gr, slot := prodRun(t, factory.EpisodeModeControlledFault, tc.mutate, nil)
			var out, errout bytes.Buffer
			scenario, lbl := prodScenario(t, episodeharness.E2, []string{slot.Fault.ActuatorID}, cfg)
			_, _, _, code := prepareFactoryV4(scenario, lbl, cfg, d, gr, &out, &errout)
			if code == exitOK {
				t.Fatal("invalid canary/production context admitted")
			}
		})
	}
}
