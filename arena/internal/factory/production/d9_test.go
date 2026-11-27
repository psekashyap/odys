package production

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

var pilotTestRuntime = Runtime{
	GeneratorSHA:         "0123456789abcdef0123456789abcdef01234567", // never the pilot build: tests compute no real candidate
	ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
	ArenaImageDigest:     "sha256:" + strings.Repeat("0", 64),
}

func mustLoadPilot(t *testing.T) PilotSealed {
	t.Helper()
	s, err := LoadPilot()
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func TestPilotAuthorityLoads(t *testing.T) {
	s := mustLoadPilot(t)
	a := s.Authority
	if a.CampaignID != PilotCampaignID || a.SelectorVersion != PilotSelectorVersion || a.SelectorVersion == SelectorVersion {
		t.Fatalf("identity %s %s", a.CampaignID, a.SelectorVersion)
	}
	// Extended corpus: Day 6 reference 53 + historical 4 + G1-G36 36 + E0001 24 + Day 8 4.
	if len(s.Base) != 53+4+36+24+4 {
		t.Fatalf("base corpus %d", len(s.Base))
	}
	bySource := map[string]int{}
	bundles := 0
	for _, m := range s.Base {
		bySource[m.Source]++
		if m.WorldBundleSHA256 != "" {
			bundles++
		}
	}
	if bySource[SourceDay8] != 4 || bySource[SourceD7E0001] != 24 || bySource[SourceCorpus] != 36 || bundles != 36+24+4 {
		t.Fatalf("corpus sources %v, %d bundles", bySource, bundles)
	}
	for _, want := range []string{"767aa913", "261ec2dc", "6fad3667", "21c96f91"} {
		found := false
		for _, m := range s.Base {
			found = found || strings.HasPrefix(m.WorldBundleSHA256, want)
		}
		if !found {
			t.Errorf("Day 8 world %s not in the corpus", want)
		}
	}
	// Every historical domain is forbidden and the domain is disjoint.
	for _, r := range PilotRequiredForbidden {
		if !coveredBy(r.Start, r.End, a.ForbiddenSeedRanges) {
			t.Errorf("%v not forbidden", r)
		}
		if r.Start < a.SeedDomain.Start+a.SeedDomain.Size && a.SeedDomain.Start < r.End {
			t.Errorf("domain overlaps %v", r)
		}
	}
	for _, seed := range []int64{91000000, 91000001, 91000085, 91000128, 91001084, 91001999, 8135325, 8388608, 8595424, 221848929, 120143462, 1900000000, 1900005000, 8269939, 966520} {
		if a.SeedDomain.Contains(seed) || !coveredBy(seed, seed+1, a.ForbiddenSeedRanges) {
			t.Errorf("historical seed %d is not forbidden", seed)
		}
	}
	// Nine actuators, three admitted, each admitted binding the real actuator.
	defs := map[string]actuator.Definition{}
	for _, r := range append(actuator.Registrations(), actuator.UnverifiedRegistrations()...) {
		defs[r.Definition.ID] = r.Definition
	}
	if len(defs) != len(PilotActuators) {
		t.Fatalf("%d registered actuators, the pilot maps %d", len(defs), len(PilotActuators))
	}
	admitted := 0
	for _, x := range a.Actuators {
		if _, ok := defs[x.ActuatorID]; !ok {
			t.Errorf("actuator %s is not registered", x.ActuatorID)
		}
		if x.QualificationRequirement != PilotQualification {
			t.Errorf("%s qualification %s", x.ActuatorID, x.QualificationRequirement)
		}
		if x.PilotAdmitted {
			admitted++
			d := defs[x.ActuatorID]
			f := x.Schedule
			if string(d.Requirements.Provider) != f.ProviderKind || string(d.Requirements.Operation) != f.Operation || d.AffectedSignal != f.EffectReceipt.AffectedSignal {
				t.Errorf("%s binding is not the actuator's", x.ActuatorID)
			}
			for _, rung := range f.Ladder {
				for k, b := range d.Requirements.Params {
					if v, ok := rung[k]; !ok || v < b.Min || v > b.Max {
						t.Errorf("%s rung %v outside %s %+v", f.Family, rung, k, b)
					}
				}
			}
		}
	}
	if len(a.Actuators) != 9 || admitted != 3 {
		t.Fatalf("%d actuators, %d admitted", len(a.Actuators), admitted)
	}
}

func TestPilotAuthorityTamperingIsRefused(t *testing.T) {
	s := mustLoadPilot(t)
	read := func(name string) ([]byte, error) { return sealedFS.ReadFile("novelty/" + name) }
	ranges := func(m map[string]any) []any { return m["forbidden_seed_ranges"].([]any) }
	slots := func(m map[string]any) []any { return m["epoch"].(map[string]any)["slots"].([]any) }
	for name, mut := range map[string]func(m map[string]any){
		"day8 range unforbidden": func(m map[string]any) {
			var keep []any
			for _, r := range ranges(m) {
				x := r.(map[string]any)
				if x["start"].(float64) <= 91000000 && x["end"].(float64) >= 91002000 {
					continue
				}
				keep = append(keep, r)
			}
			m["forbidden_seed_ranges"] = keep
		},
		"research range unforbidden": func(m map[string]any) {
			var keep []any
			for _, r := range ranges(m) {
				if r.(map[string]any)["start"].(float64) != 1900000000 {
					keep = append(keep, r)
				}
			}
			m["forbidden_seed_ranges"] = keep
		},
		"domain over day8":     func(m map[string]any) { m["seed_domain"].(map[string]any)["start"] = 91000000.0 },
		"domain over research": func(m map[string]any) { m["seed_domain"].(map[string]any)["size"] = 800000000.0 },
		"domain over 2^31":     func(m map[string]any) { m["seed_domain"].(map[string]any)["start"] = 2000000000.0 },
		"d7 selector":          func(m map[string]any) { m["selector_version"] = SelectorVersion },
		"d7 campaign":          func(m map[string]any) { m["campaign_id"] = CampaignID },
		"two epochs":           func(m map[string]any) { m["epoch"].(map[string]any)["max_epochs"] = 2.0 },
		"medium regime":        func(m map[string]any) { slots(m)[0].(map[string]any)["regime"] = "medium_mixed" },
		"healthy names family": func(m map[string]any) { slots(m)[0].(map[string]any)["fault_family"] = "SERVICE_ERROR" },
		"repeated family":      func(m map[string]any) { slots(m)[3].(map[string]any)["fault_family"] = "LATENCY_DEGRADATION" },
		"non-admitted family":  func(m map[string]any) { slots(m)[3].(map[string]any)["fault_family"] = "DB_LOCK_CONTENTION" },
		"inherits gate A":      func(m map[string]any) { m["inherits_gate_a_qualifications"] = true },
		"substitute world":     func(m map[string]any) { m["pilot_bounds"].(map[string]any)["substitute_world_on_refusal"] = true },
		"no stop on not qualified": func(m map[string]any) {
			m["pilot_bounds"].(map[string]any)["stop_on_first_gate_a_not_qualified"] = false
		},
		"no backup precondition": func(m map[string]any) {
			m["pilot_bounds"].(map[string]any)["off_vm_backup_verified_precondition"] = false
		},
		"numeric bound back in pilot_bounds": func(m map[string]any) {
			m["pilot_bounds"].(map[string]any)["epoch_wallclock_seconds"] = 28800.0
		},
		"budget value chosen while unset": func(m map[string]any) { m["slot_budget"].(map[string]any)["gate_a_max_seconds"] = 4200.0 },
		"budget unset without pending decision": func(m map[string]any) {
			delete(m["slot_budget"].(map[string]any), "pending_decision")
		},
		"budget preregistered without record": func(m map[string]any) {
			b := m["slot_budget"].(map[string]any)
			b["status"] = SlotBudgetPreregistered
			b["gate_a_max_seconds"], b["slot_max_seconds"], b["inter_slot_max_seconds"], b["epoch_max_seconds"] = 1.0, 2.0, 1.0, 3.0
			delete(b, "pending_decision")
		},
		"budget preregistered inconsistent": func(m map[string]any) {
			b := m["slot_budget"].(map[string]any)
			b["status"] = SlotBudgetPreregistered
			b["gate_a_max_seconds"], b["slot_max_seconds"], b["inter_slot_max_seconds"], b["epoch_max_seconds"] = 5.0, 2.0, 1.0, 3.0
			b["human_preregistration_sha256"] = strings.Repeat("a", 64)
			delete(b, "pending_decision")
		},
		"budget status unknown":         func(m map[string]any) { m["slot_budget"].(map[string]any)["status"] = "A3_CHOSEN" },
		"revision 2 supersedes nothing": func(m map[string]any) { m["supersedes_proposal_sha256s"] = []any{} },
		"near threshold weakened":       func(m map[string]any) { m["novelty"].(map[string]any)["near_duplicate_threshold"] = 0.999 },
		"bundle rule off":               func(m map[string]any) { m["novelty"].(map[string]any)["world_bundle_duplicate_rule"] = false },
		"day8 corpus dropped": func(m map[string]any) {
			n := m["novelty"].(map[string]any)
			n["corpus_files"] = n["corpus_files"].([]any)[:4]
		},
		"day8 corpus repinned": func(m map[string]any) {
			m["novelty"].(map[string]any)["corpus_files"].([]any)[4].(map[string]any)["sha256"] = strings.Repeat("a", 64)
		},
		"eight actuators":    func(m map[string]any) { m["actuator_families"] = m["actuator_families"].([]any)[:8] },
		"pod crash admitted": func(m map[string]any) { m["actuator_families"].([]any)[0].(map[string]any)["pilot_admitted"] = true },
		"qualification inherited": func(m map[string]any) {
			m["actuator_families"].([]any)[1].(map[string]any)["qualification_requirement"] = "R4_RECEIPT"
		},
		"binding lacks world bundle": func(m map[string]any) {
			m["actuator_families"].([]any)[1].(map[string]any)["qualification_binding"] = []any{"build_sha256"}
		},
		"refusal list drops D7": func(m map[string]any) {
			m["historical_authority_refusals"].(map[string]any)["campaign_ids"] = []any{"D6_CONTINUOUS_CAMPAIGN_V1"}
		},
		"historical set unforbidden": func(m map[string]any) {
			m["historical_seed_sets"].([]any)[0].(map[string]any)["max"] = 1500000000.0
		},
		"unknown field": func(m map[string]any) { m["status"] = "APPROVED" },
	} {
		var m map[string]any
		if err := json.Unmarshal(s.Raw, &m); err != nil {
			t.Fatal(err)
		}
		mut(m)
		raw, _ := json.Marshal(m)
		if _, err := DecodePilot(raw, read); !errors.Is(err, ErrInvalidAuthority) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}

func TestPilotSlotBudgetIsUnsetPendingHumanPreregistration(t *testing.T) {
	b := mustLoadPilot(t).Authority.SlotBudget
	if b.Status != SlotBudgetUnset || b.Set() || b.GateAMaxSeconds != nil || b.SlotMaxSeconds != nil || b.InterSlotMaxSeconds != nil || b.EpochMaxSeconds != nil {
		t.Fatalf("slot budget %+v: A3 never chooses these values", b)
	}
	// A structurally consistent human pre-registration is accepted by the
	// validator (values here are test placeholders, not a proposal).
	one, two, three := int64(1), int64(2), int64(3)
	ok := SlotBudget{Status: SlotBudgetPreregistered, GateAMaxSeconds: &one, SlotMaxSeconds: &two, InterSlotMaxSeconds: &one, EpochMaxSeconds: &three,
		PreregistrationSHA256: strings.Repeat("b", 64)}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestPilotSelectorDomainSeparation(t *testing.T) {
	p := mustLoadPilot(t).Authority
	d7 := mustLoad(t).Authority
	for slot := 0; slot < p.Epoch.Size; slot++ {
		for c := 0; c < 64; c++ {
			s := PilotSeedAt(p, pilotTestRuntime, 1, slot, c)
			if !p.SeedDomain.Contains(s) {
				t.Fatalf("pilot seed %d outside domain", s)
			}
			for _, r := range p.ForbiddenSeedRanges {
				if s >= r.Start && s < r.End {
					t.Fatalf("pilot seed %d in forbidden %v", s, r)
				}
			}
			if s == SeedAt(d7, pilotTestRuntime, 1, slot, c) {
				t.Fatalf("pilot and D7 selectors coincide at slot %d c %d", slot, c)
			}
		}
	}
	_, e1, k1 := PilotCandidateKeys(p, pilotTestRuntime, 1, "small_sparse", 1234567890, "HEALTHY_NORMAL")
	_, e2, k2 := CandidateKeys(d7, pilotTestRuntime, 1, "small_sparse", 1234567890, "HEALTHY_NORMAL")
	if e1 == e2 || k1 == k2 {
		t.Fatal("pilot candidate keys are not domain-separated from D7")
	}
}

func TestPilotDerivationIsDeterministicAndOutcomeBlind(t *testing.T) {
	s := mustLoadPilot(t)
	derive := func() (Schedule, []byte, string) {
		sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &fakeJudge{}})
		if err != nil {
			t.Fatal(err)
		}
		raw, sha, err := sched.Encode()
		if err != nil {
			t.Fatal(err)
		}

		return sched, raw, sha
	}
	a, rawA, shaA := derive()
	_, rawB, shaB := derive()
	if shaA != shaB || string(rawA) != string(rawB) {
		t.Fatal("pilot derivation is not deterministic")
	}
	if len(a.Slots) != 6 || a.Status != StatusPilotSealed || a.SelectorVersion != PilotSelectorVersion || a.FirstSequence != 1 || a.LastSequence != 6 {
		t.Fatalf("schedule identity %+v", a.Slots)
	}
	for i, sl := range a.Slots {
		tpl := s.Authority.Epoch.Slots[i]
		if sl.EpisodeMode != tpl.EpisodeMode || sl.Regime != tpl.Regime || sl.FaultFamily != tpl.FaultFamily {
			t.Fatalf("slot %d is not the template", i)
		}
		if sl.Empty {
			continue
		}
		if !s.Authority.SeedDomain.Contains(sl.Seed) {
			t.Fatalf("slot %d seed %d outside domain", i, sl.Seed)
		}
		if f := sl.Fault; f != nil {
			fam, _ := s.Authority.Family(f.Family)
			if f.ParametersSealed || !sameParams(f.Params, fam.Ladder[len(fam.Ladder)-1]) {
				t.Fatalf("slot %d fault params %v sealed=%t", i, f.Params, f.ParametersSealed)
			}
		}
		if PilotGroupKey(sl) != sl.WorldBundleSHA256 {
			t.Fatal("group key is not the world bundle")
		}
	}
	if _, err := DecodePilotSchedule(rawA, shaA, s.Authority); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodePilotSchedule(rawA, strings.Repeat("0", 64), s.Authority); err == nil {
		t.Fatal("wrong pin accepted")
	}
	if _, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 2, Judge: &fakeJudge{}}); err == nil {
		t.Fatal("epoch 2 derived")
	}
	// Changing only the generator SHA changes the seeds (a sealed input).
	other := pilotTestRuntime
	other.GeneratorSHA = strings.Repeat("1", 40)
	b, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: other, Epoch: 1, Judge: &fakeJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Slots[0].Seed == a.Slots[0].Seed {
		t.Fatal("seed does not depend on generator SHA")
	}
	// The image digest is not a selection input.
	img := pilotTestRuntime
	img.ArenaImageDigest = "sha256:" + strings.Repeat("f", 64)
	c, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: img, Epoch: 1, Judge: &fakeJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range c.Slots {
		if c.Slots[i].Seed != a.Slots[i].Seed {
			t.Fatal("image digest changed a seed")
		}
	}
}

func TestPilotNoveltyRules(t *testing.T) {
	base := fakeFingerprint("small_sparse", 1)
	corpus := []CorpusMember{{WorldID: "w1", Source: SourceDay8, Seed: 91000001, Fingerprint: base, WorldBundleSHA256: strings.Repeat("b", 64)}}
	fresh := fakeFingerprint("small_dense", 99)
	if n := noveltyOf(0.98, fresh, strings.Repeat("b", 64), true, 5, "x", corpus); n.Verdict != NoveltyWorldBundleDuplicate {
		t.Fatalf("bundle duplicate: %s", n.Verdict)
	}
	wl := fresh
	wl.Features.WeisfeilerLehmanSHA = base.Features.WeisfeilerLehmanSHA
	if n := noveltyOf(0.98, wl, strings.Repeat("c", 64), true, 5, "x", corpus); n.Verdict != NoveltyWLDuplicate {
		t.Fatalf("wl duplicate: %s", n.Verdict)
	}
	// D7 behaviour is unchanged: neither rule applies without the flags.
	if n := noveltyOf(0.98, wl, "", false, 5, "x", corpus); n.Verdict == NoveltyWLDuplicate || n.Verdict == NoveltyWorldBundleDuplicate {
		t.Fatalf("D7 novelty gained a D9 rule: %s", n.Verdict)
	}
	if n := noveltyOf(0.98, fresh, strings.Repeat("c", 64), true, 91000001, "x", corpus); n.Verdict != NoveltySeedAlreadySelected {
		t.Fatalf("seed rule: %s", n.Verdict)
	}
}

func TestPilotForbiddenSeedIsSkipped(t *testing.T) {
	s := mustLoadPilot(t)
	a := s.Authority
	k := a.keys()
	first := k.seedAt(pilotTestRuntime.GeneratorSHA, 1, 0, 0)
	sel := slotSelector{keys: k, runtime: pilotTestRuntime, epoch: 1, seedsPerSlot: 2, excluded: map[int64]bool{},
		forbidden: []SeedRange{{first, first + 1, "test"}}, threshold: 0.98, family: a.Family, judge: &fakeJudge{}, checkBundle: true}
	tpl, _ := a.Template(1)
	sl, err := sel.selectSlot(tpl[0], s.Base)
	if err != nil {
		t.Fatal(err)
	}
	if len(sl.SkippedSeeds) == 0 || sl.SkippedSeeds[0].Reason != SkipForbiddenSeed || sl.SkippedSeeds[0].Seed != first {
		t.Fatalf("forbidden seed not skipped: %+v", sl.SkippedSeeds)
	}
}
