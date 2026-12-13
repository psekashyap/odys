package main

import (
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The healthy controls on the factory-run command line: E1/v15 (plain),
// E1/v16 (harmless rollout) and E1/v17 (traffic surge), zero faults, under
// the expected world's own load-profile plan.

func TestFactoryScenarioTokenKnowsTheHealthyControls(t *testing.T) {
	for _, tc := range []struct {
		arg     string
		version int
	}{
		{"E1/v15", episodeharness.FactoryHealthyVersion},
		{"E1/v16", episodeharness.FactoryHarmlessDeployVersion},
		{"E1/v17", episodeharness.FactoryTrafficSurgeVersion},
	} {
		id, version, ok := factoryScenarioToken(tc.arg)
		if !ok || id != episodeharness.E1 || version != tc.version {
			t.Errorf("%q: id %s version %d ok %v", tc.arg, id, version, ok)
		}
	}
	for _, bad := range []string{"E1/v12", "E1/v14", "E1/v18", "E2/v15", "E3/v16", "E1/v015", "E1/V15", " E1/v15"} {
		if _, _, ok := factoryScenarioToken(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if got := strings.Join(factoryHealthyControlTokens(), " "); got != "E1/v15 E1/v16 E1/v17" {
		t.Fatalf("tokens %q", got)
	}
}

func controlWorld(t *testing.T, peak int64) worldgen.WorldSpec {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, peak)
	if err != nil {
		t.Fatal(err)
	}

	return worldgen.WorldSpec{LoadProfile: &req, EntryServices: []string{"svc-000", "svc-004"}}
}

func TestFactoryHealthyControlScenarioRunsTheWorldsPlan(t *testing.T) {
	w := controlWorld(t, 2000)
	plan, _ := w.LoadProfile.TrafficProfile()
	for _, tc := range []struct {
		version int
		kind    healthycontrol.Kind
		service string
	}{
		{episodeharness.FactoryHealthyVersion, healthycontrol.KindNone, ""},
		{episodeharness.FactoryHarmlessDeployVersion, healthycontrol.KindHarmlessRollout, "svc-000"},
		{episodeharness.FactoryTrafficSurgeVersion, healthycontrol.KindTrafficSurge, ""},
	} {
		sc, err := factoryHealthyControlScenario(tc.version, w)
		if err != nil {
			t.Fatalf("v%d: %v", tc.version, err)
		}
		if sc.Version != tc.version || sc.Plan.Traffic != plan || len(sc.Faults) != 0 || sc.Control == nil ||
			sc.Control.Kind != tc.kind || sc.Control.Service != tc.service || !sc.DrivesWorldLoadProfile() {
			t.Fatalf("v%d: %+v control %+v", tc.version, sc, sc.Control)
		}
		if bound := factoryTimeline(sc) + cleanupTimeout; bound > 26*60*1e9 {
			t.Fatalf("v%d needs %s", tc.version, bound)
		}
	}
	if _, err := factoryHealthyControlScenario(episodeharness.FactoryHarmlessDeployVersion, worldgen.WorldSpec{LoadProfile: w.LoadProfile}); err == nil {
		t.Fatal("a rollout control without an entry service was built")
	}
	if _, err := factoryHealthyControlScenario(episodeharness.FactoryHealthyVersion, worldgen.WorldSpec{}); err == nil {
		t.Fatal("a control without a load profile was built")
	}
	// A surge whose doubled peak passes the ingress ceiling is refused.
	if _, err := factoryHealthyControlScenario(episodeharness.FactoryTrafficSurgeVersion, controlWorld(t, 8000)); err == nil {
		t.Fatal("a surge above the ingress ceiling was built")
	}
}

// A control takes no fault id: anything else is refused before the resolver.
func TestFactoryRunHealthyControlTakesNoFault(t *testing.T) {
	cfg := factoryWorldConfig()
	for _, tok := range factoryHealthyControlTokens() {
		d, k, called := factoryRunDeps(t, cfg, nil)
		code, _, errOut := invoke(t, d, "factory-run", tok, "ep-f-ctl", "7", actuator.ActuatorPodCrash)
		if code == exitOK || !strings.Contains(errOut, "takes exactly 0 fault id(s)") || *called || len(k.calls) != 0 {
			t.Fatalf("%s: exit=%d stderr=%q called=%v kubectl=%v", tok, code, errOut, *called, k.calls)
		}
	}
}
