package datasetsplit

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	wS1  = "767aa913eda50322c71bc7d5a6e64a63307959dd55d2062f4adda447af18eeb2"
	wK   = "261ec2dc34b10912473acccb89182652a0ad234018348f193ebec785572d211f"
	wD84 = "6fad366727e1ce1b3d01e71cae3b6494737a736fc0f37c085af003ad20a0f4fc"
	wD85 = "21c96f918e79335b7b6809669f4226c8a137da165e95ac3dc8f9a97313cd26ea"
)

// day8Corpus is the 12-record Day 8 corpus (eligibility identities from
// ~/arena-day8-state/day8-live-diagnostics-c2/plan/eligibility): 7 of 12
// records share the S1 world 767aa913.
func day8Corpus() []Record {
	return []Record{
		{"d8c2-39a6ae4689dc", wD84, "D84-IC1"}, {"d8c2-a9498a1c08c6", wD85, "D85-E2"}, {"d8c2-135e1aa43847", wD85, "D85-H0"},
		{"d8c2-71e94ca6a4c3", wK, "K-E1"}, {"d8c2-87d43725a96b", wK, "K-H0"},
		{"d8c2-c050cab5d7ae", wS1, "S1-E1"}, {"d8c2-5df827913258", wS1, "S1-E2"}, {"d8c2-ff2144f82d90", wS1, "S1-E3"},
		{"d8c2-8a74790819bb", wS1, "S1-E4"}, {"d8c2-aaf7429ecf09", wS1, "S1-E5"}, {"d8c2-b1a6630ce782", wS1, "S1-E8"},
		{"d8c2-e9968cbcb5b0", wS1, "S1-H0"},
	}
}

func policy() Policy {
	return Policy{Seed: "D9_MULTISEED_PILOT_V1/split-v1", Splits: []Split{{"train", 700}, {"test", 300}}}
}

// The 7/12 S1 case: an episode-level split (every third episode to test)
// puts world 767aa913 on both sides. The checker refuses it.
func TestEpisodeLevelSplitLeaksTheS1World(t *testing.T) {
	recs := day8Corpus()
	splitOf := map[string]string{}
	for i, r := range recs {
		splitOf[r.EpisodeID] = map[bool]string{true: "test", false: "train"}[i%3 == 0]
	}
	leaks := CheckAssignment(splitOf, recs)
	found := false
	for _, l := range leaks {
		if l.Kind == LeakGroupInManySplits && strings.Contains(l.Detail, wS1) {
			found = true
		}
	}
	if !found {
		t.Fatalf("WORLD_LEAK_UNDETECTED: episode-level split of the S1 world passed: %+v", leaks)
	}
}

func TestWorldGroupManifestNeverSplitsAWorld(t *testing.T) {
	m, err := Build(day8Corpus(), policy())
	if err != nil {
		t.Fatal(err)
	}
	if leaks := CheckManifest(m); len(leaks) != 0 {
		t.Fatalf("manifest leaks: %+v", leaks)
	}
	splitOf := map[string]string{}
	for _, g := range m.Groups {
		for _, e := range g.Episodes {
			splitOf[e] = g.Split
		}
	}
	if len(splitOf) != 12 {
		t.Fatalf("%d episodes assigned", len(splitOf))
	}
	if leaks := CheckAssignment(splitOf, day8Corpus()); len(leaks) != 0 {
		t.Fatalf("assignment leaks: %+v", leaks)
	}
	if m.GroupCounts["train"] == 0 || m.GroupCounts["test"] == 0 || m.EpisodeCounts["train"]+m.EpisodeCounts["test"] != 12 {
		t.Fatalf("counts %+v %+v", m.EpisodeCounts, m.GroupCounts)
	}
	// All seven S1 records sit together.
	for _, g := range m.Groups {
		if g.WorldBundleSHA256 == wS1 && len(g.Episodes) != 7 {
			t.Fatalf("S1 group holds %d", len(g.Episodes))
		}
	}
}

func TestBuildIsDeterministicAndOrderIndependent(t *testing.T) {
	a, err := Build(day8Corpus(), policy())
	if err != nil {
		t.Fatal(err)
	}
	rev := day8Corpus()
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	rev = append(rev, rev[0]) // an exact duplicate record is the same fact
	b, err := Build(rev, policy())
	if err != nil {
		t.Fatal(err)
	}
	sa, _ := a.SHA256()
	sb, _ := b.SHA256()
	if sa != sb || a.InputSHA256 != b.InputSHA256 {
		t.Fatal("manifest depends on input order")
	}
	p := policy()
	p.Seed = "another-seed"
	c, err := Build(day8Corpus(), p)
	if err != nil {
		t.Fatal(err)
	}
	if leaks := CheckManifest(c); len(leaks) != 0 {
		t.Fatal(leaks)
	}
}

func TestMissingGroupKeyIsRefusedNotDefaulted(t *testing.T) {
	recs := append(day8Corpus(), Record{EpisodeID: "d8c2-nogroup0000"})
	if _, err := Build(recs, policy()); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "never defaulted") {
		t.Fatalf("missing group key: %v", err)
	}
	bad := append(day8Corpus(), Record{EpisodeID: "d8c2-badgroup000", WorldBundleSHA256: "767aa913"})
	if _, err := Build(bad, policy()); !errors.Is(err, ErrRefused) {
		t.Fatalf("short group key: %v", err)
	}
	two := append(day8Corpus(), Record{EpisodeID: "d8c2-e9968cbcb5b0", WorldBundleSHA256: wK})
	if _, err := Build(two, policy()); !errors.Is(err, ErrRefused) {
		t.Fatalf("episode in two worlds: %v", err)
	}
	// An assignment naming an episode with no known world is a finding.
	leaks := CheckAssignment(map[string]string{"d8c2-unknown": "train"}, day8Corpus())
	if len(leaks) != 1 || leaks[0].Kind != LeakMissingGroup {
		t.Fatalf("unknown world: %+v", leaks)
	}
}

func TestReadersRefuseMissingGroupKey(t *testing.T) {
	ledger := strings.Join([]string{
		`{"kind":"SLOT_SELECTED","record":{"episode_id":"ep-1","world_bundle_sha256":"` + wK + `"}}`,
		`{"kind":"OBSERVATION","record":{}}`,
		`{"kind":"SLOT_SELECTED","record":{"episode_id":"ep-2","world_bundle_sha256":"` + wS1 + `"}}`,
	}, "\n")
	recs, err := ReadJSONL(strings.NewReader(ledger), "ledger", LedgerSlotPaths)
	if err != nil || len(recs) != 2 || recs[1].WorldBundleSHA256 != wS1 {
		t.Fatalf("ledger read: %v %+v", err, recs)
	}
	// The IC1 SelectedRecord has no world_bundle_sha256: refused.
	ic1 := `{"kind":"SLOT_SELECTED","record":{"epoch_id":"E1","episode_id":"ep-1","regime":"small_sparse"}}`
	if _, err := ReadJSONL(strings.NewReader(ic1), "ledger", LedgerSlotPaths); !errors.Is(err, ErrRefused) {
		t.Fatalf("IC1 ledger without the group key: %v", err)
	}
	el := `{"schema":"day8-c4.training-eligibility.v1","kind":"episode","training_eligibility":"ELIGIBLE","identities":{"episode_id":"ep-3"}}`
	if _, _, err := ReadEligibility([]byte(el), "elig"); !errors.Is(err, ErrRefused) {
		t.Fatalf("eligibility without the group key: %v", err)
	}
	inel := `{"schema":"day8-c4.training-eligibility.v1","kind":"episode","training_eligibility":"INELIGIBLE","identities":{"episode_id":"ep-4"}}`
	if r, skip, err := ReadEligibility([]byte(inel), "elig"); err != nil || skip == "" || r.EpisodeID != "" {
		t.Fatalf("INELIGIBLE must be a counted skip, not a record: %+v %q %v", r, skip, err)
	}
	ok := `{"schema":"day8-c4.training-eligibility.v2","kind":"episode","training_eligibility":"ELIGIBLE","identities":{"episode_id":"ep-5","world_bundle_sha256":"` + wD84 + `"}}`
	if r, skip, err := ReadEligibility([]byte(ok), "elig"); err != nil || skip != "" || r.WorldBundleSHA256 != wD84 {
		t.Fatalf("eligibility read: %+v %q %v", r, skip, err)
	}
}

func TestPolicyAndShapeRefusals(t *testing.T) {
	for name, p := range map[string]Policy{
		"empty seed": {Seed: " ", Splits: policy().Splits},
		"one split":  {Seed: "s", Splits: []Split{{"train", 1000}}},
		"bad sum":    {Seed: "s", Splits: []Split{{"train", 700}, {"test", 200}}},
		"zero part":  {Seed: "s", Splits: []Split{{"train", 1000}, {"test", 0}}},
		"dup name":   {Seed: "s", Splits: []Split{{"train", 500}, {"train", 500}}},
		"bad name":   {Seed: "s", Splits: []Split{{"Train!", 500}, {"test", 500}}},
	} {
		if _, err := Build(day8Corpus(), p); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s accepted: %v", name, err)
		}
	}
	// One world cannot fill two splits without sharing it.
	one := []Record{{"a1", wS1, ""}, {"a2", wS1, ""}}
	if _, err := Build(one, policy()); !errors.Is(err, ErrRefused) {
		t.Fatalf("single-world corpus split: %v", err)
	}
	if _, err := Build(nil, policy()); !errors.Is(err, ErrRefused) {
		t.Fatal("empty corpus split")
	}
}

func TestTamperedManifestIsCaught(t *testing.T) {
	m, err := Build(day8Corpus(), policy())
	if err != nil {
		t.Fatal(err)
	}
	// Move one S1 episode into a new group record on the other split.
	other := "test"
	for _, g := range m.Groups {
		if g.WorldBundleSHA256 == wS1 && g.Split == "test" {
			other = "train"
		}
	}
	bad := m
	bad.Groups = append(append([]GroupAssignment{}, m.Groups...), GroupAssignment{WorldBundleSHA256: wS1, Split: other, Episodes: []string{"d8c2-extra000000"}})
	leaks := CheckManifest(bad)
	kinds := map[string]bool{}
	for _, l := range leaks {
		kinds[l.Kind] = true
	}
	if !kinds[LeakGroupInManySplits] || !kinds[LeakCounts] {
		t.Fatalf("tampered manifest: %+v", leaks)
	}
	if _, err := Freeze(filepath.Join(t.TempDir(), "split.json"), bad); !errors.Is(err, ErrRefused) {
		t.Fatal("a leaking manifest was frozen")
	}
}

func TestFreezeIsWriteOnceAndLoadVerifiesThePin(t *testing.T) {
	m, err := Build(day8Corpus(), policy())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "SPLIT-MANIFEST.json")
	sum, err := Freeze(path, m)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Freeze(path, m); err != nil || again != sum {
		t.Fatalf("idempotent refreeze: %v", err)
	}
	p := policy()
	p.Seed = "redrawn-after-a-fit"
	other, err := Build(day8Corpus(), p)
	if err != nil {
		t.Fatal(err)
	}
	if s1, _ := other.SHA256(); s1 != sum {
		if _, err := Freeze(path, other); !errors.Is(err, ErrRefused) {
			t.Fatal("a frozen split was re-drawn")
		}
	}
	if got, err := LoadFrozen(path, sum); err != nil || got.InputSHA256 != m.InputSHA256 {
		t.Fatalf("load: %v", err)
	}
	if _, err := LoadFrozen(path, strings.Repeat("0", 64)); !errors.Is(err, ErrRefused) {
		t.Fatal("wrong pin accepted")
	}
	if _, err := LoadFrozen(path, ""); !errors.Is(err, ErrRefused) {
		t.Fatal("missing pin accepted")
	}
	pin, err := os.ReadFile(path + ".sha256")
	if err != nil || !strings.HasPrefix(string(pin), sum) {
		t.Fatalf("sha256 file: %v %q", err, pin)
	}
}
