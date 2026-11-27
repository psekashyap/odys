package productionrun

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// SimReceipt creates a canonical credential from the existing fake-provider
// exact-ID qualification harness. It is for offline simulation only; it
// is never called by the LIVE controller and is not live qualification.
func SimReceipt(id string, binding qualification.Binding) ([]byte, error) {
	at := time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return at }
	p := provider.NewFake(now)
	ref := provider.Ref("target/" + strings.ToLower(id))
	def, _, ok := actuator.ReceiptDefinitionSHA256(id)
	if !ok {
		return nil, fmt.Errorf("simulation: unknown actuator %s", id)
	}
	if err := p.AddTarget(ref, def.Requirements.Provider); err != nil {
		return nil, err
	}
	reg := fault.NewRegistry()
	if err := actuator.RegisterAll(reg, actuator.Env{Resolver: p, Now: now}); err != nil {
		return nil, err
	}
	report, err := actuator.Qualify(context.Background(), id, actuator.QualificationEnv{Registry: reg, Resolver: p, Ref: ref,
		Now: now, EpisodeID: "offline-sim-qualification", Traffic: func(context.Context, actuator.Phase) error {
			p.Exercise(ref, 5)
			at = at.Add(time.Second)
			return nil
		}})
	if err != nil {
		return nil, err
	}
	att, ok := report.Attestation()
	if !ok {
		return nil, fmt.Errorf("simulation: qualification failed for %s", id)
	}
	r, err := qualification.Issue(att, binding, at)
	if err != nil {
		return nil, err
	}
	return r.Canonical()
}
