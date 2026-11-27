package production

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// NF-GATE Track B items 3 and 4: the episode target of a Kafka plan names
// the sealed world's topic; an F-BAD-DEPLOY plan carries the UID-free F6
// binding from a human-approved EpisodeBadDeploy (refused without one);
// every other target is unchanged. SYNTHETIC: the pilot fixture's pending
// fault slot is re-pointed (in-package) at a Kafka / bad-deploy target.

const nfBadImage = "registry.example.invalid/retired-project/arena-dependencies/arena-runtime@sha256:" +
	"1111111111111111111111111111111111111111111111111111111111111111"

func nfBadDeploy() *EpisodeBadDeploy {
	return &EpisodeBadDeploy{Number: "1", GoodImage: pilotTestRuntime.ArenaImageRepository + "@" + pilotTestRuntime.ArenaImageDigest, BadImage: nfBadImage,
		Variant: "bad-v1", RecipeSHA256: strings.Repeat("e", 64), SourceRevision: pilotTestRuntime.GeneratorSHA, MinReplicas: 1, AllowDeployment: BadDeploySlotTarget}
}

// nfPending is the fixture's pending fault plan.
func nfPending(t *testing.T) PilotSlotPlan {
	t.Helper()
	f := newPilotFixture(t)
	i := f.slotIndex(factory.EpisodeModeControlledFault)
	p, err := BuildPilotSlotPlan(f.s, f.raw, f.sha, layout(), f.sched.Slots[i].Sequence, emptyRef)
	if err != nil || !p.AwaitingGateA() {
		t.Fatalf("pending plan: %v", err)
	}

	return p
}

// nfSealedWorld points p's slot at a really generated world (the pilot
// fixture's sealed hash is synthetic) and returns one of its services: an
// F-BAD-DEPLOY target is checked against the regenerated sealed world
// (BAD-DEPLOY-SLOT-TARGET-1).
func nfSealedWorld(t *testing.T, p *PilotSlotPlan) string {
	t.Helper()
	b, err := worldgen.Generate(GenerationInput(p.view.authority, pilotTestRuntime, "small_sparse", 1850001000, p.slot.LoadProfile))
	if err != nil {
		t.Fatal(err)
	}
	slots, err := ServiceSlots(b)
	if err != nil || len(slots) == 0 {
		t.Fatalf("world services: %v", err)
	}
	names := make([]string, 0, len(slots))
	for n := range slots {
		names = append(names, n)
	}
	sort.Strings(names)
	p.slot.Regime, p.slot.Seed, p.slot.WorldBundleSHA256 = "small_sparse", 1850001000, b.WorldBundleSHA256

	return names[0]
}

// repoint makes p's pending fault (and its schedule slot) the given target.
func repoint(p PilotSlotPlan, family, actuator, kind, service, slot string, rung map[string]int64) PilotSlotPlan {
	sl := p.slot
	sf := *sl.Fault
	sf.Family, sf.ActuatorID, sf.ProviderKind, sf.TargetService, sf.TargetSlot = family, actuator, kind, service, slot
	sl.Fault = &sf
	p.slot = sl
	pf := *p.Fault
	pf.Family, pf.ActuatorID, pf.ProviderKind, pf.TargetService, pf.TargetSlot = family, actuator, kind, service, slot
	pf.AdmissibleRungs = []map[string]int64{rung}
	p.Fault = &pf

	return p
}

func targetOf(t *testing.T, plan SlotPlan) map[string]any {
	t.Helper()
	var m struct {
		Targets map[string]map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(plan.Files[0].Raw, &m); err != nil || len(m.Targets) != 1 {
		t.Fatalf("targets %s: %v", plan.Files[0].Raw, err)
	}
	for _, v := range m.Targets {
		return v
	}

	return nil
}

func liveAccepts(plan SlotPlan) error {
	_, err := live.LoadConfig(bytes.NewReader(plan.Files[0].Raw))

	return err
}

// nfKafkaWorld finds a generated world (the pilot test runtime) with a
// Kafka consumer target fact.
func nfKafkaWorld(t *testing.T, a Authority, profile string) (string, int64, worldgen.Bundle, TargetFact) {
	t.Helper()
	for _, regime := range []string{"small_sparse", "medium_mixed"} {
		for seed := int64(1850001000); seed < 1850001200; seed++ {
			b, err := worldgen.Generate(GenerationInput(a, pilotTestRuntime, regime, seed, profile))
			if err != nil || b.World.AsyncTransport == nil || b.World.AsyncTransport.Provider != "kafka" {
				continue
			}
			facts, err := NineFamilyTargetFacts(b)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range facts {
				if f.Family == "KAFKA_CONSUMER_SLOWDOWN" {
					return regime, seed, b, f
				}
			}
		}
	}
	t.Fatal("no kafka consumer world in the sweep")

	return "", 0, worldgen.Bundle{}, TargetFact{}
}

func TestNFGateKafkaEpisodeTargetNamesTheSealedWorldTopic(t *testing.T) {
	p := nfPending(t)
	regime, seed, b, fact := nfKafkaWorld(t, p.view.authority, p.slot.LoadProfile)
	k := repoint(p, "KAFKA_CONSUMER_SLOWDOWN", "F-KAFKA-CONSUMER-SLOWDOWN", "kafka", fact.Service, fact.Slot, map[string]int64{"partition": -1})
	k.slot.Regime, k.slot.Seed, k.slot.WorldBundleSHA256 = regime, seed, b.WorldBundleSHA256
	if err := k.CheckEpisodeTarget(nil); err != nil {
		t.Fatalf("pre-Gate-A check: %v", err)
	}
	plan, err := k.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"partition": -1}})
	if err != nil {
		t.Fatal(err)
	}
	slots, _ := ServiceSlots(b)
	tg := targetOf(t, plan)
	if want := slots[fact.Service].Queues[fact.Slot]; want == "" || tg["topic"] != want || tg["kind"] != "kafka" || tg["slot"] != fact.Slot {
		t.Fatalf("kafka target %v, want topic %q", tg, want)
	}
	if _, ok := tg["bad_images"]; ok {
		t.Fatalf("kafka target carries a bad-deploy key: %v", tg)
	}
	if err := liveAccepts(plan); err != nil {
		t.Fatalf("fault/live refuses the kafka plan: %v", err)
	}
	// The topic is what fault/live needs: without it the same plan is refused.
	var m map[string]any
	_ = json.Unmarshal(plan.Files[0].Raw, &m)
	for _, v := range m["targets"].(map[string]any) {
		delete(v.(map[string]any), "topic")
	}
	raw, _ := json.Marshal(m)
	if _, err := live.LoadConfig(bytes.NewReader(raw)); err == nil {
		t.Fatal("fault/live accepted a kafka episode target without its topic")
	}
	// Refusals: a world that is not the sealed one, no queue slot, a
	// service that does not consume, a bad-deploy binding for Kafka.
	for name, mut := range map[string]func(*PilotSlotPlan){
		"world not sealed": func(q *PilotSlotPlan) { q.slot.WorldBundleSHA256 = strings.Repeat("f", 64) },
		"no queue slot": func(q *PilotSlotPlan) {
			*q = repoint(*q, "KAFKA_CONSUMER_SLOWDOWN", "F-KAFKA-CONSUMER-SLOWDOWN", "kafka", fact.Service, "", map[string]int64{"partition": -1})
		},
		"unknown slot": func(q *PilotSlotPlan) {
			*q = repoint(*q, "KAFKA_CONSUMER_SLOWDOWN", "F-KAFKA-CONSUMER-SLOWDOWN", "kafka", fact.Service, "q99", map[string]int64{"partition": -1})
		},
		"unknown service": func(q *PilotSlotPlan) {
			*q = repoint(*q, "KAFKA_CONSUMER_SLOWDOWN", "F-KAFKA-CONSUMER-SLOWDOWN", "kafka", "svc-999", fact.Slot, map[string]int64{"partition": -1})
		},
	} {
		q := k
		mut(&q)
		if err := q.CheckEpisodeTarget(nil); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: pre-Gate-A check %v", name, err)
		}
		if _, err := q.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"partition": -1}}); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: bind %v", name, err)
		}
	}
	if _, err := k.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: map[string]int64{"partition": -1}, BadDeploy: nfBadDeploy()}); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("a bad-deploy binding for a kafka slot was accepted: %v", err)
	}
}

// Every other target keeps exactly its pre-NF-GATE keys.
func TestNFGateNonKafkaTargetsAreUnchanged(t *testing.T) {
	f := newPilotFixture(t)
	_, plan := faultPlan(t, f)
	tg := targetOf(t, plan)
	keys := make([]string, 0, len(tg))
	for k := range tg {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := "container,deployment,kind,scope"
	if _, ok := tg["slot"]; ok {
		want = "container,deployment,kind,scope,slot"
	}
	if strings.Join(keys, ",") != want {
		t.Fatalf("non-kafka target keys %v, want %s", keys, want)
	}
	if hp := healthyPlan(t, f); bytes.Contains(hp.Files[0].Raw, []byte("topic")) || bytes.Contains(hp.Files[0].Raw, []byte("bad_deploy")) {
		t.Fatalf("healthy plan carries an NF-GATE key: %s", hp.Files[0].Raw)
	}
	// A bad-deploy binding is accepted only for F-BAD-DEPLOY.
	p, _ := faultPlan(t, f)
	fam, _ := f.s.Authority.Family(f.sched.Slots[f.slotIndex(factory.EpisodeModeControlledFault)].FaultFamily)
	if _, err := p.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: cloneParams(fam.Ladder[1]), BadDeploy: nfBadDeploy()}); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("a bad-deploy binding for %s was accepted: %v", fam.Family, err)
	}
	if err := p.CheckEpisodeTarget(nfBadDeploy()); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("pre-Gate-A check accepted a bad-deploy binding for %s: %v", fam.Family, err)
	}
	if err := p.CheckEpisodeTarget(nil); err != nil {
		t.Fatalf("pre-Gate-A check of %s: %v", fam.Family, err)
	}
}

func TestNFGateBadDeployEpisodeTargetCarriesTheUIDFreeBinding(t *testing.T) {
	p := nfPending(t)
	svc := nfSealedWorld(t, &p)
	rung := map[string]int64{"bad_variant": 1, "restore_on_recover": 1}
	bd := repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", svc, "", rung)
	if err := bd.CheckEpisodeTarget(nil); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("F-BAD-DEPLOY without an approved binding passed the pre-Gate-A check: %v", err)
	}
	if _, err := bd.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: rung}); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("F-BAD-DEPLOY plan without an approved binding: %v", err)
	}
	if err := bd.CheckEpisodeTarget(nfBadDeploy()); err != nil {
		t.Fatalf("pre-Gate-A check: %v", err)
	}
	plan, err := bd.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: rung, BadDeploy: nfBadDeploy()})
	if err != nil {
		t.Fatal(err)
	}
	tg := targetOf(t, plan)
	if imgs, _ := tg["bad_images"].(map[string]any); len(imgs) != 1 || imgs["1"] != nfBadImage || tg["topic"] != nil {
		t.Fatalf("bad_images %v", tg)
	}
	raw, _ := json.Marshal(tg["bad_deploy"])
	var b live.BadDeployBinding
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		t.Fatal(err)
	}
	if b.Schema != live.BadDeploySchemaV1 || b.GoodImage != nfBadDeploy().GoodImage || b.NamespaceUID != "" || b.DeploymentUID != "" || b.MinReplicas != 1 ||
		b.Variants["1"].Image != nfBadImage || b.Variants["1"].Variant != "bad-v1" || b.Variants["1"].SourceRevision != pilotTestRuntime.GeneratorSHA {
		t.Fatalf("bad_deploy %+v", b)
	}
	if bytes.Contains(plan.Files[0].Raw, []byte("_uid")) {
		t.Fatalf("an episode bad-deploy binding names a UID: %s", plan.Files[0].Raw)
	}
	if err := liveAccepts(plan); err != nil {
		t.Fatalf("fault/live refuses the bad-deploy plan: %v", err)
	}
	// Refused: a good image that is not the runtime image, a bad build of
	// another revision, a bound bad_variant that is not the approved one.
	for name, c := range map[string]struct {
		mut  func(*EpisodeBadDeploy)
		rung map[string]int64
	}{
		"good image not the runtime":  {func(x *EpisodeBadDeploy) { x.GoodImage = x.GoodImage[:len(x.GoodImage)-1] + "9" }, rung},
		"bad build of another commit": {func(x *EpisodeBadDeploy) { x.SourceRevision = strings.Repeat("9", 40) }, rung},
		"other bad_variant":           {func(*EpisodeBadDeploy) {}, map[string]int64{"bad_variant": 2, "restore_on_recover": 1}},
	} {
		x := nfBadDeploy()
		c.mut(x)
		q := repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", svc, "", c.rung)
		if _, err := q.BindGateA(GateAParameters{ReceiptSHA256: testReceiptSHA, Params: c.rung, BadDeploy: x}); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestNFGateEpisodeBadDeployValidate(t *testing.T) {
	if err := nfBadDeploy().Validate(); err != nil {
		t.Fatal(err)
	}
	repo := pilotTestRuntime.ArenaImageRepository
	for name, mut := range map[string]func(*EpisodeBadDeploy){
		"number 0":              func(x *EpisodeBadDeploy) { x.Number = "0" },
		"number 01":             func(x *EpisodeBadDeploy) { x.Number = "01" },
		"number 17":             func(x *EpisodeBadDeploy) { x.Number = "17" },
		"tagged good image":     func(x *EpisodeBadDeploy) { x.GoodImage = repo + ":latest" },
		"tagged bad image":      func(x *EpisodeBadDeploy) { x.BadImage = repo + ":bad" },
		"bad equals good":       func(x *EpisodeBadDeploy) { x.BadImage = x.GoodImage },
		"bad in another repo":   func(x *EpisodeBadDeploy) { x.BadImage = "docker.io/library/other@sha256:" + strings.Repeat("1", 64) },
		"unregistered variant":  func(x *EpisodeBadDeploy) { x.Variant = "bad-v9" },
		"recipe not a sha256":   func(x *EpisodeBadDeploy) { x.RecipeSHA256 = "abc" },
		"revision not 40 hex":   func(x *EpisodeBadDeploy) { x.SourceRevision = "HEAD" },
		"min replicas 0":        func(x *EpisodeBadDeploy) { x.MinReplicas = 0 },
		"min replicas above 10": func(x *EpisodeBadDeploy) { x.MinReplicas = 11 },
	} {
		x := nfBadDeploy()
		mut(x)
		if err := x.Validate(); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
}

// C6 M4: the authority's single F-BAD-DEPLOY rung is compared with the
// approved variant before Gate-A, so a mismatch never consumes a slot.
func TestNFGateBadDeployRungMismatchRefusedBeforeGateA(t *testing.T) {
	p := nfPending(t)
	svc := nfSealedWorld(t, &p)
	rung := map[string]int64{"bad_variant": 1, "restore_on_recover": 1}
	ok := repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", svc, "", rung)
	if err := ok.CheckEpisodeTarget(nfBadDeploy()); err != nil {
		t.Fatalf("matching rung refused before Gate-A: %v", err)
	}
	for name, rungs := range map[string][]map[string]int64{
		"other bad_variant":   {{"bad_variant": 2, "restore_on_recover": 1}},
		"no bad_variant":      {{"restore_on_recover": 1}},
		"two rungs":           {rung, {"bad_variant": 2, "restore_on_recover": 1}},
		"no predeclared rung": {},
	} {
		q := repoint(p, "BAD_DEPLOY", "F-BAD-DEPLOY", "kubernetes", svc, "", rung)
		q.Fault.AdmissibleRungs = rungs
		if err := q.CheckEpisodeTarget(nfBadDeploy()); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("%s: pre-Gate-A check %v", name, err)
		}
	}
	// The approved variant 2 against the authority's rung 1 is refused too.
	x := nfBadDeploy()
	x.Number = "2"
	if err := ok.CheckEpisodeTarget(x); !errors.Is(err, ErrInvalidSelection) {
		t.Fatalf("approved variant 2 against rung 1: %v", err)
	}
}
