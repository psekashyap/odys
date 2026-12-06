package episodeharness_test

import (
	"reflect"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// NEW-FS1-01, all-scenario source proof. Every frozen catalogue scenario
// (every entry, every available variant) is executed under one and the same
// telemetry contract (GateBTelemetry: logs required), and collection happens
// behind the Environment boundary, which is never told the scenario, arm,
// fault, target or relationship. So the continuous pod-generation log
// capture is the same mechanism for every scenario, and no scenario is
// structurally untrainable because of it: pod replacement (F-POD-CRASH,
// F-BAD-DEPLOY, IC-3, IC-6, S-BAD-DEPLOY-UNDER-LOAD) is captured like any
// other change. KCR-1 stays DEFERRED_OBSERVABILITY_GAP.
func TestNEWFS101AllScenariosShareTheCollectorContract(t *testing.T) {
	entries := episodeharness.Catalogue()
	if len(entries) != 10 {
		t.Fatalf("catalogue holds %d top-level scenarios, want the frozen 10", len(entries))
	}
	contract := episodeharness.GateBTelemetry()
	podReplacing := map[string]bool{}
	var executed int
	for _, e := range entries {
		var scenarios []episodeharness.Scenario
		var names []string
		switch {
		case e.Family():
			for _, v := range e.Variants {
				if v.Status != episodeharness.VariantAvailable {
					if v.ID != "KCR-1" || v.Status != episodeharness.VariantDeferredObservabilityGap {
						t.Fatalf("%s/%s unexpectedly unavailable: %s", e.ID, v.ID, v.Status)
					}

					continue
				}
				sc, _, err := e.BuildVariant(v.ID, independentBindings(t, v))
				if err != nil && v.EqualParams == nil {
					t.Fatalf("%s/%s: %v", e.ID, v.ID, err)
				}
				if err != nil {
					b := independentBindings(t, v)
					for _, n := range v.EqualParams {
						b[1].Params[n] = b[0].Params[n]
					}
					if sc, _, err = e.BuildVariant(v.ID, b); err != nil {
						t.Fatalf("%s/%s: %v", e.ID, v.ID, err)
					}
				}
				scenarios, names = append(scenarios, sc), append(names, string(e.ID)+"/"+v.ID)
				for _, a := range v.Actuators {
					if a == actuator.ActuatorPodCrash || a == actuator.ActuatorBadDeploy {
						podReplacing[string(e.ID)+"/"+v.ID] = true
					}
				}
			}
		default:
			var choice episodeharness.FaultChoice
			if !e.Healthy() {
				choice = catalogueBinding(t, e.Actuator)
			}
			sc, err := e.Build(choice)
			if err != nil {
				t.Fatalf("%s: %v", e.ID, err)
			}
			scenarios, names = append(scenarios, sc), append(names, string(e.ID))
			if e.Actuator == actuator.ActuatorBadDeploy || e.Actuator == actuator.ActuatorPodCrash {
				podReplacing[string(e.ID)] = true
			}
		}
		for i, sc := range scenarios {
			executed++
			if !reflect.DeepEqual(sc.Telemetry, contract) {
				t.Fatalf("ALL_SUPPORTED_SCENARIOS_SHARE_COLLECTOR_CONTRACT: %s telemetry %+v", names[i], sc.Telemetry)
			}
		}
	}
	for _, want := range []string{"S-BAD-DEPLOY-UNDER-LOAD", "S-INDEPENDENT-COMPOUND/IC-3", "S-INDEPENDENT-COMPOUND/IC-6"} {
		if !podReplacing[want] {
			t.Fatalf("%s is not among the executable pod-replacing scenarios %v", want, podReplacing)
		}
	}
	// 7 single entries + IC-1..IC-6 + PDL-KAFKA/RABBIT/MINIO.
	if executed != 16 {
		t.Fatalf("%d executable scenarios checked, want 16", executed)
	}

	// The Environment boundary, where every plane is collected, carries no
	// scenario, fault, target, relationship or truth type.
	env := reflect.TypeOf((*episodeharness.Environment)(nil)).Elem()
	banned := map[reflect.Type]bool{
		reflect.TypeOf(episodeharness.Scenario{}):      true,
		reflect.TypeOf(episodeharness.FaultChoice{}):   true,
		reflect.TypeOf(episodeharness.ID("")):          true,
		reflect.TypeOf(episodeharness.CatalogueID("")): true,
	}
	for i := 0; i < env.NumMethod(); i++ {
		m := env.Method(i)
		for j := 0; j < m.Type.NumIn(); j++ {
			in := m.Type.In(j)
			if banned[in] || in.PkgPath() == "github.com/psekashyap/odys/arena/internal/evaluator" {
				t.Fatalf("LOG_CAPTURE_ARM_DEPENDENCE: Environment.%s receives %s", m.Name, in)
			}
		}
	}
}
