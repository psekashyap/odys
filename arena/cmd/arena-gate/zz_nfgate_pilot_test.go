package main

// NF-GATE Track B items 1 and 2 through arena-gate's real command path
// (offline, fake cluster; SYNTHETIC envelopes).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/production/pilotgate"
	"github.com/psekashyap/odys/arena/internal/fault/live"
)

func TestNFGateEmbeddedPilotClaimRecordsItsAuthority(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeHealthy})
	s, _ := production.LoadPilot()
	code, out, errOut := d9Run(t, c)
	if !strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") || !strings.Contains(out, "D9_PILOT_AUTHORITY\tsource=EMBEDDED\tsha256="+s.SHA256) ||
		strings.Contains(out, "D9_PROVIDER_UNVERIFIED_OPT_IN") {
		t.Fatalf("embedded pilot claim: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestNFGateArenaGateRefusesBadAuthorityAndOptInEnvironments(t *testing.T) {
	s, _ := production.LoadPilot()
	rev2 := filepath.Join(t.TempDir(), "rev2.json")
	if err := os.WriteFile(rev2, s.Raw, 0o444); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		mode   factory.EpisodeMode
		env    map[string]string
		reason string
	}{
		"partial authority (path only)": {factory.EpisodeModeHealthy, map[string]string{pilotgate.EnvPilotAuthority: rev2}, pilotgate.RefuseAuthorityInvalid},
		"partial authority (sha only)":  {factory.EpisodeModeHealthy, map[string]string{pilotgate.EnvPilotAuthoritySHA256: s.SHA256}, pilotgate.RefuseAuthorityInvalid},
		"wrong sha": {factory.EpisodeModeHealthy, map[string]string{pilotgate.EnvPilotAuthority: rev2,
			pilotgate.EnvPilotAuthoritySHA256: strings.Repeat("0", 64)}, pilotgate.RefuseAuthorityInvalid},
		"external revision 2": {factory.EpisodeModeHealthy, map[string]string{pilotgate.EnvPilotAuthority: rev2, pilotgate.EnvPilotAuthoritySHA256: s.SHA256},
			pilotgate.RefuseAuthorityInvalid},
		"partial provider opt-in": {factory.EpisodeModeControlledFault, map[string]string{pilotgate.EnvAllowProviderUnverified: "true"}, pilotgate.RefuseProviderOptInBad},
		"operator without allow":  {factory.EpisodeModeControlledFault, map[string]string{pilotgate.EnvProviderQualifyOperator: "Named Operator"}, pilotgate.RefuseProviderOptInBad},
	} {
		c := d9Setup(t, d9Opts{mode: tc.mode})
		for k, v := range tc.env {
			c.env[k] = v
		}
		_, out, errOut := d9Run(t, c)
		if !strings.Contains(out, "PRODUCTION_EPISODE_REFUSED\treason="+tc.reason) || strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") {
			t.Errorf("%s: out=%s err=%s", name, out, errOut)
		}
		if beyond := c.cluster.beyondObservation(); len(beyond) != 0 {
			t.Errorf("%s: cluster calls after the refusal %v", name, beyond)
		}
	}
}

// A complete opt-in is recorded on the verified fault claim.
func TestNFGateArenaGateRecordsTheProviderOptIn(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeControlledFault})
	c.env[pilotgate.EnvAllowProviderUnverified], c.env[pilotgate.EnvProviderQualifyOperator] = "true", "Named Operator"
	code, out, errOut := d9Run(t, c)
	if !strings.Contains(out, "D9_PROVIDER_UNVERIFIED_OPT_IN\tprovider_qualify_operator=\"Named Operator\"") || !strings.Contains(out, "D9_SLOT_GATE_A_ADMITTED") {
		t.Fatalf("opt-in fault claim: code=%d out=%s err=%s", code, out, errOut)
	}
}

// A diagnostic run (no Factory-v4 context) never consults the pilot gate:
// the NF-GATE variables, even malformed, change nothing.
func TestNFGateDiagnosticRunIgnoresTheNFGateEnvironment(t *testing.T) {
	c := d9Setup(t, d9Opts{mode: factory.EpisodeModeHealthy})
	delete(c.env, EnvFactoryV4Context)
	c.env[pilotgate.EnvPilotAuthority] = "relative/partial.json"
	c.env[pilotgate.EnvAllowProviderUnverified] = "maybe"
	_, out, errOut := d9Run(t, c)
	if strings.Contains(out, "factory_v4") || strings.Contains(out, pilotgate.RefuseAuthorityInvalid) || strings.Contains(out, pilotgate.RefuseProviderOptInBad) {
		t.Fatalf("diagnostic run consulted the pilot gate: out=%s err=%s", out, errOut)
	}
}

// The d9-run bug NF-GATE fixes: a revision-3 pilot claim is refused against
// the embedded authority and admitted, end to end, under the external
// authority the controller names (real WorldJudge schedule).
func TestNFGateArenaGateAdmitsTheExternalRevision3Authority(t *testing.T) {
	base, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(base.Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["authority_revision"] = production.PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = production.PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": "nfgate-synthetic", "case_index": 0, "case_count": 2}
	raw, _ := json.MarshalIndent(m, "", "  ")
	s, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}
	sched, err := production.DerivePilot(production.PilotDeriveInput{Sealed: s, Runtime: d9Runtime, Epoch: 1,
		Judge: production.WorldJudge{Authority: s.Authority.JudgeAuthority(), Runtime: d9Runtime}})
	if err != nil {
		t.Fatal(err)
	}
	schedRaw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var slot production.Slot
	for _, sl := range sched.Slots {
		if !sl.Empty && sl.EpisodeMode == factory.EpisodeModeHealthy {
			slot = sl
			break
		}
	}
	if slot.EpisodeID == "" {
		t.Fatal("no healthy slot")
	}
	l := production.Layout{Root: t.TempDir()}
	p, err := production.BuildPilotSlotPlan(s, schedRaw, sha, l, slot.Sequence, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
	if err != nil || p.Plan == nil {
		t.Fatalf("plan: %v", err)
	}
	plan := *p.Plan
	for _, f := range []struct {
		path string
		raw  []byte
	}{{l.SchedulePath(1), schedRaw}, {plan.TargetsPath, plan.Files[0].Raw}} {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f.path, f.raw, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{plan.Context.DQSidecarRoot, plan.Context.ExperimentTruthRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctxRaw, _ := json.Marshal(plan.Context)
	dir := t.TempDir()
	ctxPath, authPath := filepath.Join(dir, "context.json"), filepath.Join(dir, "D9-PILOT-REV3.json")
	for path, b := range map[string][]byte{ctxPath: ctxRaw, authPath: raw} {
		if err := os.WriteFile(path, b, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	storeDir := filepath.Join(t.TempDir(), "receipts")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mk := func(withAuthority bool) d9Case {
		env := map[string]string{live.EnvKubeContext: d9KubeContext, live.EnvEpisodeJournal: t.TempDir(), live.EnvEpisodeArchive: t.TempDir(), EnvDatasetDir: t.TempDir(),
			EnvFactoryV4Context: ctxPath, live.EnvTargets: plan.TargetsPath}
		if withAuthority {
			env[pilotgate.EnvPilotAuthority], env[pilotgate.EnvPilotAuthoritySHA256] = authPath, s.SHA256
		}
		return d9Case{args: []string{"run", "E1", storeDir, slot.EpisodeID, strconv.FormatInt(slot.Seed, 10)}, env: env, cluster: &fakeCluster{uid: d9DeclaredUID}}
	}
	if _, out, errOut := d9Run(t, mk(false)); !strings.Contains(out, "PRODUCTION_EPISODE_REFUSED") || strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") {
		t.Fatalf("rev-3 claim against the embedded authority: out=%s err=%s", out, errOut)
	}
	code, out, errOut := d9Run(t, mk(true))
	if !strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") || !strings.Contains(out, "D9_PILOT_AUTHORITY\tsource=EXTERNAL\tsha256="+s.SHA256) || strings.Contains(out, "REFUSED") {
		t.Fatalf("rev-3 claim under the external authority: code=%d out=%s err=%s", code, out, errOut)
	}
}
