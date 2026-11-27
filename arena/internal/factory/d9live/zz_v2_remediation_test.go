package d9live_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// V2 FACTORY_AUTO_REMEDIATION: the optional run-configuration key is absent
// by default (no controller mode, no readiness line); "true" / "false" are
// recorded and reach the D9 controller; anything else, and any ambient
// ARENA_FACTORY_AUTO_REMEDIATION, refuses the run.
func TestV2RunConfigFactoryAutoRemediation(t *testing.T) {
	build := func(v *string, env map[string]string) (*d9live.Built, error) {
		f := d9livetest.New(t)
		f.Cfg.FactoryAutoRemediation = v
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(k string) string { return env[k] }

		return d9live.Build(context.Background(), inv)
	}
	str := func(s string) *string { return &s }
	for _, v := range []*string{nil, str("true"), str("false")} {
		b, err := build(v, nil)
		if err != nil {
			t.Fatalf("%v refused: %v", v, err)
		}
		want := ""
		if v != nil {
			want = *v
		}
		if got := b.Controller.Cfg.D9.FactoryAutoRemediation; got != want {
			t.Fatalf("D9 mode %q, want %q", got, want)
		}
		has := false
		for _, c := range b.Report.Checks {
			has = has || (c.Name == remediation.ConfigKey && c.Status == "PASS")
		}
		if has != (v != nil) {
			t.Fatalf("%v: readiness line recorded %t", v, has)
		}
	}
	for _, v := range []string{"", "TRUE", "1", "yes", "true "} {
		b, err := build(str(v), nil)
		if !errors.Is(err, d9live.ErrRefused) {
			t.Fatalf("%q accepted", v)
		}
		checkStatus(t, b, "run_config", "REFUSED")
	}
	b, err := build(nil, map[string]string{remediation.EnvMode: "true"})
	if !errors.Is(err, d9live.ErrRefused) {
		t.Fatal("an ambient ARENA_FACTORY_AUTO_REMEDIATION was accepted")
	}
	checkStatus(t, b, remediation.ConfigKey, "REFUSED")
}

// WP1 item 6 in the d9live stage form: factory_auto_remediation "true" plus
// factory_remediation_catalogue v2 validate, are recorded on the readiness
// line with the v2 digest, and reach exactly the episode stage's
// environment (arena-gate then builds the v2 controller and seals the
// catalogue into the scenario; no authority field is involved). The
// catalogue without the mode, an unknown catalogue and an ambient
// ARENA_FACTORY_REMEDIATION_CATALOGUE are refused.
func TestV2RunConfigRemediationCatalogueV2ReachesTheEpisodeStage(t *testing.T) {
	str := func(s string) *string { return &s }
	pl := newPilotWith(t, 1, func(f *d9livetest.Fixture) {
		f.Cfg.FactoryAutoRemediation, f.Cfg.FactoryRemediationCatalogue = str("true"), str(remediation.CatalogueVersionV2)
	})
	line := false
	for _, c := range pl.b.Report.Checks {
		line = line || (c.Name == remediation.ConfigKey && c.Status == "PASS" && strings.Contains(c.Detail, remediation.CatalogueVersionV2) &&
			strings.Contains(c.Detail, remediation.CatalogueDigestFor(remediation.CatalogueVersionV2)))
	}
	if !line {
		t.Fatalf("readiness line %+v", pl.b.Report.Checks)
	}
	pl.runner.Mode = "empty-dirs"
	// The offline sim's experiment truth records no restoration semantics
	// (the real arena-gate writes factory_auto_remediation from its
	// controller), so the controller's TRUTH gate stops after the episode
	// stage ran; the stage configuration is what this test inspects.
	if _, err := pl.run(t); err != nil && !strings.Contains(err.Error(), `restoration semantics`) {
		t.Fatalf("run: %v", err)
	}
	rc := readJSONMap(t, filepath.Join(productionrun.EpisodeStageDir(pl.cp.plan.RunDir), "config", "RUNNER.json"))
	env := rc["experiment_env"].(map[string]any)
	if env[remediation.EnvMode] != "true" || env[remediation.EnvCatalogue] != remediation.CatalogueVersionV2 {
		t.Fatalf("episode env %v", env)
	}
	build := func(mode, cat *string, ambient map[string]string) error {
		f := d9livetest.New(t)
		f.Cfg.FactoryAutoRemediation, f.Cfg.FactoryRemediationCatalogue = mode, cat
		f.Save()
		inv := f.Invocation(d9live.ScopeCheck)
		inv.Getenv = func(k string) string { return ambient[k] }
		_, err := d9live.Build(context.Background(), inv)

		return err
	}
	for name, err := range map[string]error{
		"catalogue without mode": build(nil, str(remediation.CatalogueVersionV2), nil),
		"unknown catalogue":      build(str("true"), str("arena.remediation-catalogue.v9"), nil),
		"ambient catalogue":      build(str("true"), nil, map[string]string{remediation.EnvCatalogue: remediation.CatalogueVersionV2}),
	} {
		if !errors.Is(err, d9live.ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
