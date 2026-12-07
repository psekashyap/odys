package production

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// B-AUTH-1 / authority revision 3. The revision-2 golden values below were
// computed from the unmodified code at c2e02ec (before revision 3 existed)
// with the test runtime and the fake judge; revision 2 must keep selecting
// exactly them. Re-pinned 2026-12-07 (the fixed Factory timing contract:
// 1020 s window, 600 s backstop, healthy scenario v12): the authority,
// schedule and slot-plan hashes move with it; the seed stream, the selected
// seeds and the draw key do not. The episode id is the one this candidate
// key derives (the recorded ep-5e00019a5e5e5e5e5e5e carries the public
// scrub's 5e..5e pattern and is not what the key derives).
const (
	rev2GoldenAuthoritySHA = "30598d1cc77ca0cff6ff91f85baeea2dc4ff555dab6ee2ef172ea299d55a9c7e"
	rev2GoldenScheduleSHA  = "96cc14aadb5dbee3c03fb1b22aa7f4619137633d30af5e077aa2cbcaceb21706"
	rev2GoldenSeeds128     = "251db1392fed22558371bf06805e64d70c365b2a8e1892b21203d4736c73aa49"
	rev2GoldenHealthyPlan  = "7dff3d5287351ca6ae13e4eaa7755a8f98661e857e9bc11b660b10c3440b085d"
	rev2GoldenFaultPlan    = "f515de02693d20826b648eb7e55d88171770016d3c28bff254eaa9e94f57a70b"
	rev2GoldenEpisodeID    = "ep-f2d466c17069ceca9ef7"
	rev2GoldenDrawKey      = "b8c0b9162e086d0813a6e3d7d90c9b5346a53d7a5423f7a32af462ce41cc3468"
)

var rev2GoldenSelected = []int64{1329506393, 1235724895, 1500401800, 1739563252, 1376798608, 1375846207}

// seedDigest is sha256 over the decimal seeds of every slot, counters 0..127.
func seedDigest(a PilotAuthority) string {
	h := sha256.New()
	for slot := 0; slot < a.Epoch.Size; slot++ {
		for c := 0; c < 128; c++ {
			fmt.Fprintf(h, "%d,", PilotSeedAt(a, pilotTestRuntime, 1, slot, c))
		}
	}

	return hex.EncodeToString(h.Sum(nil))
}

func jsonSHA(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(raw)

	return hex.EncodeToString(s[:])
}

func TestPilotRevision2SelectionIsUnchanged(t *testing.T) {
	f := newPilotFixture(t)
	a := f.s.Authority
	if f.s.SHA256 != rev2GoldenAuthoritySHA || a.AuthorityRevision != PilotAuthorityRevision || a.CasePartition != nil {
		t.Fatalf("embedded authority %s rev %d partition %v", f.s.SHA256, a.AuthorityRevision, a.CasePartition)
	}
	if a.Selector() != PilotSelectorVersion || a.CaseSeedDomain() != a.SeedDomain || a.keys().part != nil {
		t.Fatalf("revision 2 selector %s domain %+v", a.Selector(), a.CaseSeedDomain())
	}
	if got := seedDigest(a); got != rev2GoldenSeeds128 {
		t.Fatalf("revision-2 seed stream changed: %s", got)
	}
	if f.sha != rev2GoldenScheduleSHA {
		t.Fatalf("revision-2 schedule changed: %s", f.sha)
	}
	var sel []int64
	for _, sl := range f.sched.Slots {
		sel = append(sel, sl.Seed)
	}
	if !reflect.DeepEqual(sel, rev2GoldenSelected) || f.sched.SelectorVersion != PilotSelectorVersion ||
		!reflect.DeepEqual(f.sched.EligibilityDerivation, PilotEligibilityDerivation) {
		t.Fatalf("revision-2 selection %v / %s", sel, f.sched.SelectorVersion)
	}
	if _, e, d := PilotCandidateKeys(a, pilotTestRuntime, 1, "small_sparse", 1234567890, "HEALTHY_NORMAL"); e != rev2GoldenEpisodeID || d != rev2GoldenDrawKey {
		t.Fatalf("revision-2 candidate keys %s %s", e, d)
	}
	if got := jsonSHA(t, healthyPlan(t, f)); got != rev2GoldenHealthyPlan {
		t.Fatalf("revision-2 healthy plan changed: %s", got)
	}
	if _, fp := faultPlan(t, f); jsonSHA(t, fp) != rev2GoldenFaultPlan {
		t.Fatalf("revision-2 fault plan changed: %s", jsonSHA(t, fp))
	}
}

// rev3Raw turns the embedded revision-2 authority into a revision-3 one for
// case index of count, with optional further edits.
func rev3Raw(t *testing.T, caseID string, index, count int, edit func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(mustLoadPilot(t).Raw, &m); err != nil {
		t.Fatal(err)
	}
	m["authority_revision"] = PilotAuthorityRevisionCasePartitioned
	m["selector_version"] = PilotCaseSelectorVersion
	m["case_partition"] = map[string]any{"case_id": caseID, "case_index": index, "case_count": count}
	if edit != nil {
		edit(m)
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func mustRev3(t *testing.T, caseID string, index, count int) PilotSealed {
	t.Helper()
	s, err := DecodePilot(rev3Raw(t, caseID, index, count, nil), EmbeddedNovelty)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func TestPilotRevision3CasesAreDisjoint(t *testing.T) {
	rev2 := mustLoadPilot(t).Authority
	const n = 4
	owner := map[int64]int{}
	for i := 0; i < n; i++ {
		s := mustRev3(t, fmt.Sprintf("nf-case-%d", i), i, n)
		a := s.Authority
		sub := a.CaseSeedDomain()
		q := a.SeedDomain.Size / n
		if a.Selector() != PilotCaseSelectorVersion || sub.Start != a.SeedDomain.Start+int64(i)*q || sub.Size != q {
			t.Fatalf("case %d selector %s sub-domain %+v", i, a.Selector(), sub)
		}
		for slot := 0; slot < a.Epoch.Size; slot++ {
			for c := 0; c < 128; c++ {
				seed := PilotSeedAt(a, pilotTestRuntime, 1, slot, c)
				if !sub.Contains(seed) || !a.SeedDomain.Contains(seed) {
					t.Fatalf("case %d seed %d outside its sub-domain %+v", i, seed, sub)
				}
				if o, ok := owner[seed]; ok && o != i {
					t.Fatalf("seed %d derived by cases %d and %d", seed, o, i)
				}
				owner[seed] = i
				if seed == PilotSeedAt(rev2, pilotTestRuntime, 1, slot, c) {
					t.Fatalf("case %d coincides with revision 2 at slot %d c %d", i, slot, c)
				}
			}
		}
		// The schedule records the revision-3 rule and selector, and only
		// its own authority decodes it.
		sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &fakeJudge{}})
		if err != nil {
			t.Fatal(err)
		}
		if sched.SelectorVersion != PilotCaseSelectorVersion || !reflect.DeepEqual(sched.EligibilityDerivation, PilotCaseEligibilityDerivation) {
			t.Fatalf("case %d schedule selector %s", i, sched.SelectorVersion)
		}
		for _, sl := range sched.Slots {
			if !sl.Empty && !sub.Contains(sl.Seed) {
				t.Fatalf("case %d selected seed %d outside its sub-domain", i, sl.Seed)
			}
		}
		raw, sha, err := sched.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodePilotSchedule(raw, sha, a); err != nil {
			t.Fatalf("case %d schedule: %v", i, err)
		}
		if _, err := DecodePilotSchedule(raw, sha, rev2); err == nil {
			t.Fatal("a revision-3 schedule decoded under the revision-2 authority")
		}
	}
	// The case enters the hash too: the same index under another id or
	// count derives other seeds.
	a0 := mustRev3(t, "nf-case-0", 0, n).Authority
	b0 := mustRev3(t, "nf-case-x", 0, n).Authority
	if PilotSeedAt(a0, pilotTestRuntime, 1, 0, 0) == PilotSeedAt(b0, pilotTestRuntime, 1, 0, 0) {
		t.Fatal("case_id does not enter the seed hash")
	}
	if !strings.Contains(PilotCaseEligibilityDerivation[1], "|k<case_index>/<case_count>|<case_id>") ||
		len(PilotCaseEligibilityDerivation) != len(PilotEligibilityDerivation) {
		t.Fatalf("revision-3 rule text %q", PilotCaseEligibilityDerivation[1])
	}
}

// Forbidden ranges, excluded seeds and novelty apply to revision 3 as to
// revision 2 (same selector loop).
func TestPilotRevision3ForbiddenAndExcludedSeedsAreSkipped(t *testing.T) {
	s := mustRev3(t, "nf-case-1", 1, 3)
	a := s.Authority
	k := a.keys()
	first := k.seedAt(pilotTestRuntime.GeneratorSHA, 1, 0, 0)
	second := k.seedAt(pilotTestRuntime.GeneratorSHA, 1, 0, 1)
	sel := slotSelector{keys: k, runtime: pilotTestRuntime, epoch: 1, seedsPerSlot: 2, excluded: map[int64]bool{second: true},
		forbidden: []SeedRange{{first, first + 1, "test"}}, threshold: 0.98, family: a.Family, judge: &fakeJudge{}, checkBundle: true}
	tpl, _ := a.Template(1)
	sl, err := sel.selectSlot(tpl[0], s.Base)
	if err != nil {
		t.Fatal(err)
	}
	if len(sl.SkippedSeeds) < 2 || sl.SkippedSeeds[0].Reason != SkipForbiddenSeed || sl.SkippedSeeds[0].Seed != first ||
		sl.SkippedSeeds[1].Reason != SkipExcludedSeed || sl.SkippedSeeds[1].Seed != second {
		t.Fatalf("forbidden/excluded seeds not skipped: %+v", sl.SkippedSeeds)
	}
}

// A revision-3 pilot claim is admitted by the same verifier; its seed is
// held to the case sub-domain.
func TestPilotRevision3EpisodeVerifies(t *testing.T) {
	s := mustRev3(t, "nf-case-2", 2, 4)
	sched, err := DerivePilot(PilotDeriveInput{Sealed: s, Runtime: pilotTestRuntime, Epoch: 1, Judge: &fakeJudge{}})
	if err != nil {
		t.Fatal(err)
	}
	raw, sha, err := sched.Encode()
	if err != nil {
		t.Fatal(err)
	}
	f := pilotFixture{s: s, sched: sched, raw: raw, sha: sha, judge: &fakeJudge{}}
	hp := healthyPlan(t, f)
	if _, _, err := VerifyPilotEpisode(f.s, pilotClaimFor(f, hp, f.raw), f.judge, nil); err != nil {
		t.Fatalf("revision-3 healthy claim refused: %v", err)
	}
	// The same claim under another case's authority is refused.
	other := mustRev3(t, "nf-case-3", 3, 4)
	if _, _, err := VerifyPilotEpisode(other, pilotClaimFor(f, hp, f.raw), f.judge, nil); err == nil {
		t.Fatal("a claim of case 2 was admitted under case 3's authority")
	}
}

func TestPilotRevision3Refusals(t *testing.T) {
	cases := map[string]func(m map[string]any){
		"revision 3 without a partition":           func(m map[string]any) { delete(m, "case_partition") },
		"revision 3 under the revision-2 selector": func(m map[string]any) { m["selector_version"] = PilotSelectorVersion },
		"revision 2 carrying a partition":          func(m map[string]any) { m["authority_revision"] = 2; m["selector_version"] = PilotSelectorVersion },
		"revision 2 under the case selector":       func(m map[string]any) { m["authority_revision"] = 2; delete(m, "case_partition") },
		"revision 4":                               func(m map[string]any) { m["authority_revision"] = 4 },
		"case index = case count": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "c", "case_index": 2, "case_count": 2}
		},
		"negative case index": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "c", "case_index": -1, "case_count": 2}
		},
		"case count 0": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "c", "case_index": 0, "case_count": 0}
		},
		"case count above the maximum": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "c", "case_index": 0, "case_count": PilotMaxCases + 1}
		},
		"case count does not divide the domain": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "c", "case_index": 0, "case_count": 7}
		},
		"case id not a lowercase slug": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "Case_1", "case_index": 0, "case_count": 2}
		},
		"empty case id": func(m map[string]any) {
			m["case_partition"] = map[string]any{"case_id": "", "case_index": 0, "case_count": 2}
		},
		"unknown partition field": func(m map[string]any) { m["case_partition"].(map[string]any)["sub_domain_start"] = 1 },
		"cluster uid not a UUID":  func(m map[string]any) { m["cohort"].(map[string]any)["kube_system_uid"] = "kube-system" },
		"node count is not nodes_ready": func(m map[string]any) {
			m["cohort"].(map[string]any)["nodes"] = []string{"arena-day6-control-plane", "arena-day6-worker"}
		},
		"duplicate node": func(m map[string]any) {
			m["cohort"].(map[string]any)["nodes"] = []string{"arena-day6-worker", "arena-day6-worker", "arena-day6-worker2"}
		},
		"new kind context with the old nodes": func(m map[string]any) { m["cohort"].(map[string]any)["kube_context"] = "kind-arena-day9" },
		"node name not DNS-1123": func(m map[string]any) {
			m["cohort"].(map[string]any)["nodes"] = []string{"arena-day6-control-plane", "arena-day6-Worker", "arena-day6-worker2"}
		},
		"slot budget values without pre-registration": func(m map[string]any) { m["slot_budget"].(map[string]any)["slot_max_seconds"] = 3600 },
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodePilot(rev3Raw(t, "nf-case-0", 0, 2, edit), EmbeddedNovelty); !errors.Is(err, ErrInvalidAuthority) {
				t.Fatalf("accepted: %v", err)
			}
		})
	}
	// The unedited revision-3 authority validates, and its UNSET budget is
	// still not a pre-registered (live-usable) one.
	s := mustRev3(t, "nf-case-0", 0, 2)
	if s.Authority.SlotBudget.Set() || s.Authority.SlotBudget.Status != SlotBudgetUnset {
		t.Fatalf("revision-3 budget %+v", s.Authority.SlotBudget)
	}
}
