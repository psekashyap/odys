package d9live_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
)

// C14-COMPOUND on the d9live side (SYNTHETIC configurations; nothing live).

func check(b *d9live.Built, name string) d9live.Check {
	for _, c := range b.Report.Checks {
		if c.Name == name {
			return c
		}
	}

	return d9live.Check{}
}

// compoundFixture is the fixture under a revision-4 compound authority with
// its pinned q01c record as quiescence_tolerances.
func compoundFixture(t *testing.T, recordPin func(string) string) *d9livetest.Fixture {
	t.Helper()
	f := d9livetest.New(t)
	rec := d9livetest.Q01CRecordRaw(f.Pilot.Authority.CampaignID, f.Cfg.Environment.ClusterUID)
	ref := f.WriteFile("q01c/Q01C-RECORD.json", rec)
	pin := ref.SHA256
	if recordPin != nil {
		pin = recordPin(pin)
	}
	f.UsePilot("D9-PILOT-REV4-COMPOUND-SYNTHETIC.json", d9livetest.CompoundPilotRaw(t, f.Pilot.Raw, pin))
	f.Cfg.QuiescenceTolerances, f.Cfg.Stage.ExportProm = &ref, true
	f.Save()

	return f
}

// P: a revision-4 authority loads its pinned q01c record (and reports
// whether q01c is linked in this build); N: a record that is not the
// compound block's pin, or no record at all, refuses the build.
func TestC14BuildLoadsTheCompoundQ01CRecord(t *testing.T) {
	f := compoundFixture(t, nil)
	b, err := d9live.Build(context.Background(), f.Invocation(d9live.ScopeGateA))
	if c := check(b, "q01c_record"); c.Status != "PASS" || b.Controller == nil || b.Controller.Cfg.D9.CompoundQuiescence == nil {
		t.Fatalf("q01c record %+v (%v)", c, err)
	}
	// C14 integration: q01c is linked in the default (release) build.
	if !productionrun.CompoundContractLinked || !strings.Contains(check(b, "q01c_record").Detail, "(q01c linked)") {
		t.Fatalf("link state not reported: %+v", check(b, "q01c_record"))
	}
	bad := compoundFixture(t, func(string) string { return strings.Repeat("f", 64) })
	if b, _ := d9live.Build(context.Background(), bad.Invocation(d9live.ScopeGateA)); check(b, "q01c_record").Status != "REFUSED" {
		t.Fatalf("pin mismatch accepted: %+v", check(b, "q01c_record"))
	}
	none := compoundFixture(t, nil)
	none.Cfg.QuiescenceTolerances = nil
	none.Save()
	if b, _ := d9live.Build(context.Background(), none.Invocation(d9live.ScopeGateA)); check(b, "q01c_record").Status != "REFUSED" {
		t.Fatalf("rev-4 without a q01c record accepted: %+v", check(b, "q01c_record"))
	}
}

// Member B's Gate-A world is domain-separated from A's (and the episode's)
// and observable by the host world regex.
func TestC14GateABWorldEpisodeID(t *testing.T) {
	ep := "ep-0123456789abcdef0123"
	a, b := d9live.GateAWorldEpisodeID(ep), d9live.GateABWorldEpisodeID(ep)
	if a == b || b == ep || !regexp.MustCompile(`^ep-[0-9a-f]{20}$`).MatchString(b) || b != d9live.GateABWorldEpisodeID(ep) {
		t.Fatalf("A %s B %s", a, b)
	}
}

// The gate-a-b stage is planned only for member B of a revision-4 compound
// authority, under B's own Gate-A world; any other use refuses before a
// world exists.
func TestC14QualifierGateABStage(t *testing.T) {
	f := compoundFixture(t, nil)
	runner := &d9livetest.Runner{}
	inv := f.Invocation(d9live.ScopeGateA)
	inv.Exec = runner.Exec
	b, err := d9live.Build(context.Background(), inv)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	q := b.Controller.Cfg.D9.GateA.(*d9live.StageQualifier)
	q.Judge = d9livetest.Judge{}
	w := slotgatea.World{EpisodeID: "ep-0123456789abcdef0123", Seed: 91000123, Regime: "small_sparse", LoadProfile: "HEALTHY_NORMAL"}
	j, _ := d9livetest.Judge{}.Judge(w.Regime, w.Seed, w.LoadProfile, w.EpisodeID)
	svc := ""
	for _, x := range j.Targets {
		if x.Family == "POD_CRASH_RESTART" || x.Family == "SERVICE_ERROR" {
			svc = x.Service
			break
		}
	}
	gb := b.Controller.Cfg.GateBuild
	want := slotgatea.Binding{BuildSHA256: gb.ExecutableSHA256, GoVersion: gb.GoVersion, Revision: gb.VCSRevision, KubeContext: f.Cfg.Environment.KubeContext,
		ClusterUID: f.Cfg.Environment.ClusterUID, WorldBundleSHA256: j.WorldBundleSHA256, ActuatorID: production.CompoundActuatorB, Family: production.CompoundFamilyB,
		Target: slotgatea.Target{Kind: "kubernetes", Service: svc}, Params: map[string]int64{"pod_count": 1}}
	dir := filepath.Join(f.Cfg.Root, "episodes", "P000002", "gate-a-b")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	req := slotgatea.Request{Want: want, EvidenceDir: dir, Deadline: time.Now().Add(50 * time.Minute), World: w}
	_ = q.Qualify(context.Background(), req)
	raw, err := os.ReadFile(filepath.Join(dir, "config", "QUAL-DRIVER.json"))
	if err != nil {
		t.Fatalf("no member-B driver configuration (calls %d): %v", len(runner.Calls), err)
	}
	var qc map[string]any
	_ = json.Unmarshal(raw, &qc)
	if qc["namespace"] != "arena-"+d9live.GateABWorldEpisodeID(w.EpisodeID) || qc["actuator"] != production.CompoundActuatorB {
		t.Fatalf("member-B driver %v %v", qc["namespace"], qc["actuator"])
	}
	// N: member A's actuator in gate-a-b, or gate-a-b under a non-compound
	// authority, refuses before any world.
	dirA := filepath.Join(f.Cfg.Root, "episodes", "P000003", "gate-a-b")
	_ = os.MkdirAll(dirA, 0o700)
	reqA := req
	reqA.EvidenceDir, reqA.Want.ActuatorID, reqA.Want.Family = dirA, production.CompoundActuatorA, production.CompoundFamilyA
	if err := q.Qualify(context.Background(), reqA); err == nil || !strings.Contains(err.Error(), "not a slot Gate-A directory") {
		t.Fatalf("member A in gate-a-b: %v", err)
	}
	single := d9livetest.New(t)
	sb, err := d9live.Build(context.Background(), single.Invocation(d9live.ScopeGateA))
	if err != nil {
		t.Fatal(err)
	}
	sq := sb.Controller.Cfg.D9.GateA.(*d9live.StageQualifier)
	sq.Judge = d9livetest.Judge{}
	dirS := filepath.Join(single.Cfg.Root, "episodes", "P000002", "gate-a-b")
	_ = os.MkdirAll(dirS, 0o700)
	reqS := req
	reqS.EvidenceDir = dirS
	if err := sq.Qualify(context.Background(), reqS); err == nil || !strings.Contains(err.Error(), "not a slot Gate-A directory") {
		t.Fatalf("gate-a-b under a single authority: %v", err)
	}
}
