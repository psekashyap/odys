package main

// LW-1 command-path tests: offline positive and negative controls of the
// d9-* subcommands, and the unchanged D7 commands. Every live dependency is
// a SYNTHETIC stand-in (d9livetest); nothing runs a process or touches a
// cluster.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

func withFixture(t *testing.T) *d9livetest.Fixture {
	t.Helper()
	f := d9livetest.New(t)
	d9Deps.selfPath = f.SelfPath()
	d9Deps.observe = func(context.Context, string, string) (string, error) { return f.ObservedUID, nil }
	d9Deps.inv = func(i *d9live.Invocation) { i.Measure, i.Process = f.Measure, f.Process(nil) }
	t.Cleanup(func() { d9Deps.selfPath, d9Deps.observe, d9Deps.inv = "", nil, nil })

	return f
}

func report(t *testing.T, out []byte) d9live.Report {
	t.Helper()
	var r d9live.Report
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("no readiness report in %q: %v", out, err)
	}

	return r
}

func TestLW1CLIDayNineCheckOffline(t *testing.T) {
	f := withFixture(t)
	var out bytes.Buffer
	if err := run(context.Background(), []string{"d9-check", "-config", f.CfgPath, "-config-sha", f.CfgSHA}, &out); err != nil {
		t.Fatalf("d9-check: %v\n%s", err, out.String())
	}
	r := report(t, out.Bytes())
	if r.Verdict != "PASS" || r.Scope != d9live.ScopeCheck || r.DQAuthority != "day9-dq-v4/AUTHORITATIVE" || r.CampaignID != production.PilotCampaignID {
		t.Fatalf("report %+v", r)
	}
	offline := false
	for _, c := range r.Checks {
		offline = offline || (c.Name == "cluster_uid_observed" && c.Status == "NOT_OBSERVED_OFFLINE")
	}
	if !offline {
		t.Fatal("d9-check claimed a cluster observation")
	}
	if _, err := os.Stat(f.Cfg.Root); !os.IsNotExist(err) {
		t.Fatal("d9-check created the root")
	}
	// Negative controls.
	for name, args := range map[string][]string{
		"stale pin":            {"d9-check", "-config", f.CfgPath, "-config-sha", strings.Repeat("0", 64)},
		"no config":            {"d9-check"},
		"positional argument":  {"d9-check", "-config", f.CfgPath, "-config-sha", f.CfgSHA, "extra"},
		"a D7 flag":            {"d9-check", "-plan", "/x"},
		"unknown d9 command":   {"d9-nope"},
		"d9-status of nothing": {"d9-status", "-root", filepath.Join(t.TempDir(), "absent")},
	} {
		out.Reset()
		if err := run(context.Background(), args, &out); err == nil {
			t.Errorf("%s accepted: %s", name, out.String())
		}
	}
	g := withFixture(t)
	g.Cfg.DQ.Adoption = nil
	g.Save()
	out.Reset()
	if err := run(context.Background(), []string{"d9-check", "-config", g.CfgPath, "-config-sha", g.CfgSHA}, &out); err == nil {
		t.Fatal("d9-check without the dq_v4 adoption passed")
	}
	if r := report(t, out.Bytes()); r.Verdict != "REFUSED" || !strings.HasPrefix(r.DQAuthority, "day9-dq-v4-PROPOSED/PROPOSED") {
		t.Fatalf("report %+v", r)
	}
}

func writeAuth(t *testing.T, f *d9livetest.Fixture, mode string) (string, string) {
	t.Helper()
	b, err := d9live.Build(context.Background(), d9live.Invocation{ConfigPath: f.CfgPath, ConfigSHA256: f.CfgSHA, Scope: d9live.ScopeCheck,
		SelfPath: f.SelfPath(), Measure: f.Measure})
	if err != nil {
		t.Fatal(err)
	}
	a := productionrun.Authorization{Schema: productionrun.AuthorizationSchema, Mode: mode, CampaignID: f.Pilot.Authority.CampaignID,
		ProductionAuthoritySHA256: f.Pilot.SHA256, Runtime: f.Cfg.Runtime, Binaries: b.Report.Binaries,
		EpisodeModes: []factory.EpisodeMode{factory.EpisodeModeHealthy, factory.EpisodeModeControlledFault}, FaultFamilies: []string{"LATENCY_DEGRADATION"},
		ControlledFaultSlotPolicy: production.SlotPolicySkipRecorded, CanaryReviewRef: "d9-pilot-authority/canary/REVIEW.md", QualificationMode: "NONE",
		FirstSequence: 1, AuthorizedBy: "SYNTHETIC test human", AuthorizedAt: time.Date(2026, 10, 7, 1, 0, 0, 0, time.UTC)}
	raw, _ := json.Marshal(a)
	p := filepath.Join(f.Dir, "AUTH-"+mode+".json")
	if err := os.WriteFile(p, raw, 0o444); err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(raw)

	return p, hex.EncodeToString(s[:])
}

// Every live d9 step refuses before any root binding or ledger record when
// a gate is missing: the operator acknowledgement, the authorization (pin,
// named human, LIVE mode), the observed cluster, the first-stage
// validation, a resume binding.
func TestLW1CLILiveStepsRefuseBeforeAnyLedger(t *testing.T) {
	f := withFixture(t)
	auth, authSHA := writeAuth(t, f, productionrun.ModeLive)
	dry, drySHA := writeAuth(t, f, productionrun.ModeDryRun)
	base := func(cmd string) []string {
		return []string{cmd, "-config", f.CfgPath, "-config-sha", f.CfgSHA, "-authorization", auth, "-authorization-sha", authSHA,
			"-authorized-by", "SYNTHETIC test human", "-live", "-i-am-the-operator", "SYNTHETIC operator"}
	}
	without := func(args []string, flag string, value bool) []string {
		var out []string
		for i := 0; i < len(args); i++ {
			if args[i] == flag {
				if value {
					i++
				}
				continue
			}
			out = append(out, args[i])
		}
		return out
	}
	set := func(args []string, flag, v string) []string {
		out := append([]string(nil), args...)
		for i := range out {
			if out[i] == flag {
				out[i+1] = v
			}
		}
		return out
	}
	cases := map[string]struct {
		args    []string
		observe string
	}{
		"d9-gatea without -live":                    {without(base("d9-gatea"), "-live", false), ""},
		"d9-gatea without an operator":              {without(base("d9-gatea"), "-i-am-the-operator", true), ""},
		"d9-gatea without the named human":          {without(base("d9-gatea"), "-authorized-by", true), ""},
		"d9-gatea with another human":               {set(base("d9-gatea"), "-authorized-by", "someone else"), ""},
		"d9-gatea with a stale authorization":       {set(base("d9-gatea"), "-authorization-sha", strings.Repeat("1", 64)), ""},
		"d9-gatea with a DRY_RUN authorization":     {set(set(base("d9-gatea"), "-authorization", dry), "-authorization-sha", drySHA), ""},
		"d9-gatea on the wrong cluster":             {base("d9-gatea"), "33333333-3333-3333-3333-333333333333"},
		"d9-run without the first-stage validation": {base("d9-run"), ""},
		"d9-resume of an unbound root": {[]string{"d9-resume", "-config", f.CfgPath, "-config-sha", f.CfgSHA, "-resolution", "/x", "-resolution-sha", strings.Repeat("2", 64),
			"-resolved-by", "h", "-scope", "GATE_A_ONLY", "-live", "-i-am-the-operator", "op"}, ""},
		"d9-resume without a scope": {[]string{"d9-resume", "-config", f.CfgPath, "-config-sha", f.CfgSHA, "-live", "-i-am-the-operator", "op"}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f.ObservedUID = f.Pilot.Authority.Cohort.KubeSystemUID
			if tc.observe != "" {
				f.ObservedUID = tc.observe
			}
			var out bytes.Buffer
			if err := run(context.Background(), tc.args, &out); err == nil {
				t.Fatalf("accepted: %s", out.String())
			}
			for _, p := range []string{d9live.BindingPath(f.Cfg.Root), filepath.Join(f.Cfg.Root, "ledger")} {
				if _, err := os.Stat(p); err == nil {
					t.Fatalf("a refused live step wrote %s", p)
				}
			}
		})
	}
}

// The historical D7 commands are unchanged: same authority, same refusals.
func TestLW1CLIHistoricalD7CommandsUnchanged(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"authority"}, &out); err != nil || !strings.Contains(out.String(), `"campaign_id": "D7F4_CONTINUOUS_PRODUCTION_V1"`) ||
		!strings.Contains(out.String(), `"controlled_fault_slots": 10`) {
		t.Fatalf("%v %s", err, out.String())
	}
	for args, want := range map[string]string{
		"run -config /nonexistent":     "run needs -authorized-by: the production is a separately authorized human step",
		"gatea-run -plan /nonexistent": "gatea-run is LIVE: it needs -live and -i-am-the-operator (a separately authorized human step)",
		"nope":                         `unknown subcommand "nope"`,
		"run -config /nonexistent -authorized-by x":  "config /nonexistent",
		"check -config /nonexistent":                 "config /nonexistent",
		"gatea-plan -family F -target /nonexistent":  "target:",
		"resume -config /nonexistent -resolved-by x": "config /nonexistent",
	} {
		out.Reset()
		err := run(context.Background(), strings.Fields(args), &out)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", args, err, want)
		}
	}
}
