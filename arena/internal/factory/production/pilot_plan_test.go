package production

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
)

// pilotFixture is a pilot schedule derived with the test generator and the
// fake judge (never the pilot build), its bytes and pin.
type pilotFixture struct {
	s     PilotSealed
	sched Schedule
	raw   []byte
	sha   string
	judge *fakeJudge
}

func newPilotFixture(t *testing.T) pilotFixture {
	t.Helper()
	s := mustLoadPilot(t)
	j := &fakeJudge{}
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: j})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return pilotFixture{s: s, sched: sched, raw: raw, sha: sha, judge: &fakeJudge{}}
}

// reseal re-encodes a mutated schedule and returns its bytes and pin.
func reseal(t *testing.T, sched Schedule) ([]byte, string) {
	t.Helper()
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}

	return raw, sha
}

func (f pilotFixture) slotIndex(mode factory.EpisodeMode) int {
	for i, sl := range f.sched.Slots {
		if !sl.Empty && sl.EpisodeMode == mode {
			return i
		}
	}

	return -1
}

var testReceiptSHA = strings.Repeat("c", 64)

// claimFor builds the exact claim of a plan (what arena-gate would see).
func pilotClaimFor(f pilotFixture, plan SlotPlan, raw []byte) EpisodeClaim {
	sl := f.sched.Slots[plan.Sequence-1]
	c := EpisodeClaim{Context: plan.Context, ScheduleRaw: raw, EpisodeID: plan.EpisodeID, RunSeed: plan.Seed,
		World:         EpisodeSpec(f.s.Authority.JudgeAuthority(), f.sched.Runtime, sl.Regime, sl.Seed, sl.LoadProfile, sl.EpisodeID),
		BuildRevision: f.sched.Runtime.GeneratorSHA, ScenarioID: plan.ScenarioID, FaultIDs: append([]string{}, plan.FaultIDs...)}
	// Deep-copy the context's pointers: cases mutate their own claim only.
	if ps := c.Context.ProductionSelection; ps != nil {
		x := *ps
		c.Context.ProductionSelection = &x
	}
	if cf := c.Context.ControlledFault; cf != nil {
		x := *cf
		x.Params = cloneParams(cf.Params)
		c.Context.ControlledFault = &x
	}
	if g := c.Context.CampaignGeneration; g != nil {
		x := *g
		c.Context.CampaignGeneration = &x
	}
	if cf := plan.Context.ControlledFault; cf != nil {
		c.FaultService, c.FaultSlot, c.FaultRef, c.FaultKind, c.FaultParams = cf.TargetService, cf.TargetSlot, cf.ProviderRef, cf.ProviderKind, cloneParams(cf.Params)
	}

	return c
}

type fakeAttestor struct {
	err  error
	seen []PilotFaultBinding
}

func (a *fakeAttestor) AttestPilotGateA(b PilotFaultBinding) error {
	a.seen = append(a.seen, b)

	return a.err
}

func layout() Layout { return Layout{Root: "/var/arena/d9-pilot"} }

func healthyPlan(t *testing.T, f pilotFixture) SlotPlan {
	t.Helper()
	i := f.slotIndex(factory.EpisodeModeHealthy)
	p, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), f.sched.Slots[i].Sequence, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	if p.AwaitingGateA() || p.Plan == nil || p.Fault != nil {
		t.Fatalf("healthy pilot plan %+v", p)
	}

	return *p.Plan
}

func faultPlan(t *testing.T, f pilotFixture) (PilotSlotPlan, SlotPlan) {
	t.Helper()
	i := f.slotIndex(factory.EpisodeModeControlledFault)
	p, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), f.sched.Slots[i].Sequence, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	fam, _ := f.s.Authority.Family(f.sched.Slots[i].FaultFamily)
	plan, err := p.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: cloneParams(fam.Ladder[1])})
	if err != nil {
		t.Fatal(err)
	}

	return p, plan
}

func TestBuildPilotSlotPlanFaultAwaitsGateA(t *testing.T) {
	f := newPilotFixture(t)
	p, plan := faultPlan(t, f)
	if !p.AwaitingGateA() || p.Plan != nil || p.Fault == nil || p.Fault.ParameterSource != PilotParameterSource {
		t.Fatalf("pending fault plan %+v", p)
	}
	raw, _ := json.Marshal(p.Fault)
	if strings.Contains(string(raw), `"params"`) {
		t.Fatalf("a pending pilot fault carries a params field: %s", raw)
	}
	if p.Fault.WorldBundleSHA256 != p.WorldBundleSHA256 || p.Fault.WorldBundleSHA256 == "" || len(p.Fault.AdmissibleRungs) < 2 {
		t.Fatalf("pending fault identity %+v", p.Fault)
	}
	cf := plan.Context.ControlledFault
	if cf == nil || cf.SealedParametersSHA256 != testReceiptSHA || plan.ScenarioID != f.s.Authority.Contracts.ControlledFaultScenario ||
		plan.Context.CampaignOrigin != PilotCampaignID || plan.Context.CampaignAuthoritySHA256 != f.s.SHA256 || len(plan.Files) != 2 {
		t.Fatalf("bound plan %+v", plan.Context)
	}
	for name, g := range map[string]GateAParameters{
		"off-ladder params": {ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"latency_ms": 123, "error_ppm": 7, "lock_rows": 9}},
		"no params":         {ReceiptSHA256: testReceiptSHA},
		"bad receipt sha":   {ReceiptSHA256: "HEAD", Params: cloneParams(p.Fault.AdmissibleRungs[0])},
	} {
		if _, err := p.BindGateA(g); !errors.Is(err, ErrInvalidSelection) {
			t.Errorf("%s bound: %v", name, err)
		}
	}
	hp, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), f.sched.Slots[f.slotIndex(factory.EpisodeModeHealthy)].Sequence, emptyRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hp.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: cloneParams(p.Fault.AdmissibleRungs[0])}); err == nil {
		t.Fatal("a healthy slot accepted Gate-A parameters")
	}
	if _, err := BuildPilotSlotPlan(f.s, f.raw, strings.Repeat("0", 64), layout(), 1, emptyRef); err == nil {
		t.Fatal("wrong schedule pin accepted")
	}
	if _, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), 7, emptyRef); err == nil {
		t.Fatal("sequence 7 accepted")
	}
}

func refusal(t *testing.T, err error) string {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) {
		t.Fatalf("not a refusal: %v", err)
	}

	return r.Reason
}

func TestVerifyPilotEpisodeAdmitsExactClaims(t *testing.T) {
	f := newPilotFixture(t)
	hp := healthyPlan(t, f)
	if _, _, err := VerifyPilotEpisode(f.s, pilotClaimFor(f, hp, f.raw), f.judge, nil); err != nil {
		t.Fatalf("healthy pilot claim refused: %v", err)
	}
	_, fp := faultPlan(t, f)
	att := &fakeAttestor{}
	if _, _, err := VerifyPilotEpisode(f.s, pilotClaimFor(f, fp, f.raw), f.judge, att); err != nil {
		t.Fatalf("fault pilot claim refused: %v", err)
	}
	if len(att.seen) != 1 || att.seen[0].ReceiptSHA256 != testReceiptSHA || att.seen[0].WorldBundleSHA256 != f.sched.Slots[fp.Sequence-1].WorldBundleSHA256 {
		t.Fatalf("attestor saw %+v", att.seen)
	}
	// The D7 verifier refuses a pilot claim (no cross-acceptance).
	if _, _, err := VerifyEpisode(mustLoad(t), pilotClaimFor(f, hp, f.raw), f.judge); err == nil {
		t.Fatal("D7 VerifyEpisode accepted a pilot claim")
	}
}

func TestVerifyPilotEpisodeRefusals(t *testing.T) {
	f := newPilotFixture(t)
	hp := healthyPlan(t, f)
	_, fp := faultPlan(t, f)
	hi := hp.Sequence - 1
	cases := map[string]struct {
		claim func() (EpisodeClaim, PilotGateAAttestor)
		want  string
	}{
		"wrong context authority": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.Context.CampaignAuthoritySHA256 = strings.Repeat("d", 64)
			return c, nil
		}, RefuseAuthorityMismatch},
		"schedule from another authority": {func() (EpisodeClaim, PilotGateAAttestor) {
			s := f.sched
			s.AuthoritySHA256 = strings.Repeat("e", 64)
			raw, sha := reseal(t, s)
			c := pilotClaimFor(f, hp, raw)
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: sha, Sequence: hp.Sequence}
			return c, nil
		}, RefuseAuthorityMismatch},
		"D7 schedule pin": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.Context.ProductionSelection.ScheduleSHA256 = "c4d9c6200e54c47553b9f98652e00dd7c6605fb95025e8c78257b46ae474b96d"
			return c, nil
		}, RefuseScheduleInvalid},
		"wrong run seed": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.RunSeed++
			return c, nil
		}, RefuseEpisodeMismatch},
		"run seed forbidden": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.RunSeed = 91000001
			return c, nil
		}, RefuseSeedForbidden},
		"wrong slot (another slot's claim)": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			other := int64(1)
			if hp.Sequence == 1 {
				other = 3
			}
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: f.sha, Sequence: other}
			c.Context.CampaignGeneration = &other
			return c, nil
		}, ""},
		"slot outside the pilot": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			seven := int64(7)
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: f.sha, Sequence: seven}
			c.Context.CampaignGeneration = &seven
			return c, nil
		}, RefuseContextMismatch},
		"forbidden seed in a resealed schedule": {func() (EpisodeClaim, PilotGateAAttestor) {
			s := f.sched
			s.Slots = append([]Slot(nil), f.sched.Slots...)
			s.Slots[hi].Seed = 91000001
			raw, sha := reseal(t, s)
			c := pilotClaimFor(f, hp, raw)
			c.RunSeed = 91000001
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: sha, Sequence: hp.Sequence}
			return c, nil
		}, RefuseSeedForbidden},
		"in-domain seed not derived by the selector": {func() (EpisodeClaim, PilotGateAAttestor) {
			s := f.sched
			s.Slots = append([]Slot(nil), f.sched.Slots...)
			s.Slots[hi].Seed = f.s.Authority.SeedDomain.Start + 1
			raw, sha := reseal(t, s)
			c := pilotClaimFor(f, hp, raw)
			c.RunSeed = s.Slots[hi].Seed
			c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: sha, Sequence: hp.Sequence}
			return c, nil
		}, RefuseSeedNotDerived},
		"dirty build": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.BuildModified = true
			return c, nil
		}, RefuseBuildNotClean},
		"other build": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.BuildRevision = strings.Repeat("9", 40)
			return c, nil
		}, RefuseBuildNotClean},
		"healthy slot run as a fault": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, hp, f.raw)
			c.ScenarioID = f.s.Authority.Contracts.ControlledFaultScenario
			return c, nil
		}, RefuseModeMismatch},
		"fault without attestation": {func() (EpisodeClaim, PilotGateAAttestor) {
			return pilotClaimFor(f, fp, f.raw), nil
		}, RefuseGateAAttestationMissing},
		"fault attestation rejected": {func() (EpisodeClaim, PilotGateAAttestor) {
			return pilotClaimFor(f, fp, f.raw), &fakeAttestor{err: errors.New("G02 BINDING_MISMATCH")}
		}, RefuseGateAAttestationRejected},
		"fault params off the ladder": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, fp, f.raw)
			c.Context.ControlledFault = func() *factory.ControlledFaultPlan {
				x := *c.Context.ControlledFault
				x.Params = map[string]int64{"latency_ms": 777}
				return &x
			}()
			c.FaultParams = map[string]int64{"latency_ms": 777}
			return c, &fakeAttestor{}
		}, RefuseParamsNotPredeclared},
		"targets file disagrees with context": {func() (EpisodeClaim, PilotGateAAttestor) {
			c := pilotClaimFor(f, fp, f.raw)
			c.FaultService = "svc-999"
			return c, &fakeAttestor{}
		}, RefuseFaultPlanMismatch},
	}
	for name, tc := range cases {
		claim, att := tc.claim()
		_, _, err := VerifyPilotEpisode(f.s, claim, f.judge, att)
		if err == nil {
			t.Errorf("%s: accepted", name)

			continue
		}
		if got := refusal(t, err); tc.want != "" && got != tc.want {
			t.Errorf("%s: refused %s, want %s (%v)", name, got, tc.want, err)
		}
	}
}

func TestVerifyPilotEpisodeRefusesNonNovelWorld(t *testing.T) {
	f := newPilotFixture(t)
	hp := healthyPlan(t, f)
	hi := hp.Sequence - 1
	var day8 CorpusMember
	for _, m := range f.s.Base {
		if m.Source == SourceDay8 {
			day8 = m
		}
	}
	// A resealed schedule whose slot world is a recorded Gate-A world (exact topology)
	// and a judge that reproduces exactly that world.
	s := f.sched
	s.Slots = append([]Slot(nil), f.sched.Slots...)
	fp := day8.Fingerprint
	s.Slots[hi].Fingerprint = &fp
	raw, sha := reseal(t, s)
	c := pilotClaimFor(f, hp, raw)
	c.Context.ProductionSelection = &factory.ProductionSelectionRef{SchedulePath: hp.Context.ProductionSelection.SchedulePath, ScheduleSHA256: sha, Sequence: hp.Sequence}
	j := &fakeJudge{dupOf: map[int64]factory.TopologyFingerprint{s.Slots[hi].Seed: day8.Fingerprint}}
	_, _, err := VerifyPilotEpisode(f.s, c, j, nil)
	if err == nil || refusal(t, err) != RefuseWorldNotNovel {
		t.Fatalf("non-novel world: %v", err)
	}
}

// emptyRef is the EMPTY reference-set selection (tests only; a live pilot
// plan should pin a FILE reference set, see INTERFACE section 8).
var emptyRef = factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}
