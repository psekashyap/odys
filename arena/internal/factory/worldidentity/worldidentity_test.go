package worldidentity

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// testGenerator is never the pilot build, so these tests compute no real
// pilot candidate (the pilot selection is pre-registered before any is).
const testGenerator = "0123456789abcdef0123456789abcdef01234567"

func mustPilot(t *testing.T) production.PilotSealed {
	t.Helper()
	s, err := production.LoadPilot()
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func firstGenerated(t *testing.T, s production.PilotSealed, slot int) Input {
	t.Helper()
	rt := production.Runtime{GeneratorSHA: testGenerator}
	for c := 0; c < 32; c++ {
		in := Input{AuthoritySHA256: s.SHA256, GeneratorSHA: testGenerator, Epoch: 1, Slot: slot, Seed: production.PilotSeedAt(s.Authority, rt, 1, slot, c)}
		if _, err := Compute(s, in); err == nil {
			return in
		}
	}
	t.Fatal("no generable test seed")

	return Input{}
}

func TestIdentityIsDeterministicAndMatchesGenerator(t *testing.T) {
	s := mustPilot(t)
	for slot := 0; slot < s.Authority.Epoch.Size; slot += 3 {
		in := firstGenerated(t, s, slot)
		a, b1, err := ComputeWithBundle(s, in)
		if err != nil {
			t.Fatal(err)
		}
		b, err := Compute(s, in)
		if err != nil {
			t.Fatal(err)
		}
		ja, _ := json.Marshal(a)
		jb, _ := json.Marshal(b)
		if string(ja) != string(jb) {
			t.Fatal("identity is not deterministic")
		}
		tpl, _ := s.Authority.Template(1)
		g, err := worldgen.Generate(production.GenerationInput(s.Authority.JudgeAuthority(), production.Runtime{GeneratorSHA: testGenerator}, tpl[slot].Regime, in.Seed, tpl[slot].LoadProfile))
		if err != nil || g.WorldBundleSHA256 != a.WorldBundleSHA256 || b1.WorldBundleSHA256 != a.WorldBundleSHA256 {
			t.Fatalf("bundle %s is not the generator's %s (%v)", a.WorldBundleSHA256, g.WorldBundleSHA256, err)
		}
		if a.GroupKey != a.WorldBundleSHA256 || a.Regime != tpl[slot].Regime || a.Sequence != int64(slot+1) {
			t.Fatalf("identity fields %+v", a)
		}
		if d, _ := Digest(a); d != a.IdentitySHA256 {
			t.Fatal("identity digest")
		}
		if err := Verify(s, a); err != nil {
			t.Fatal(err)
		}
		a.WeisfeilerLehmanSHA256 = strings.Repeat("0", 64)
		if err := Verify(s, a); err == nil {
			t.Fatal("tampered identity verified")
		}
		raw, _ := json.Marshal(a)
		for _, tok := range []string{"CONTROLLED_FAULT", "HEALTHY\"", "fault_family", "LATENCY_DEGRADATION", "REDIS_SLOW", "SERVICE_ERROR"} {
			if strings.Contains(string(raw), tok) {
				t.Fatalf("identity carries evaluator truth token %s", tok)
			}
		}
	}
}

func TestIdentityRefusals(t *testing.T) {
	s := mustPilot(t)
	in := firstGenerated(t, s, 0)
	for name, mut := range map[string]func(*Input){
		"other authority": func(i *Input) { i.AuthoritySHA256 = strings.Repeat("a", 64) },
		"bad generator":   func(i *Input) { i.GeneratorSHA = "HEAD" },
		"epoch 0":         func(i *Input) { i.Epoch = 0 },
		"epoch 2":         func(i *Input) { i.Epoch = 2 },
		"slot 6":          func(i *Input) { i.Slot = 6 },
		"slot -1":         func(i *Input) { i.Slot = -1 },
		"day8 seed":       func(i *Input) { i.Seed = 91000001 },
		"e0001 seed":      func(i *Input) { i.Seed = 120143462 },
		"research seed":   func(i *Input) { i.Seed = 1900000000 },
		"above domain":    func(i *Input) { i.Seed = 1800000000 },
	} {
		x := in
		mut(&x)
		if _, err := Compute(s, x); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	tampered := s
	tampered.Raw = append([]byte(nil), s.Raw...)
	tampered.Raw[0] = ' '
	if _, err := Compute(tampered, in); !errors.Is(err, ErrRefused) {
		t.Fatalf("tampered authority bytes: %v", err)
	}
}

// TestD7SelectorRegressionE0001 pins the refactored selector to the sealed
// D7 E0001 schedule: every slot's seed is one of its derived seeds and its
// episode id and draw key are the D7 candidate keys.
func TestD7SelectorRegressionE0001(t *testing.T) {
	raw, err := os.ReadFile("testdata/history/E0001-SCHEDULE-51dc6374.json")
	if err != nil {
		t.Fatal(err)
	}
	d7, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}
	sched, err := production.DecodeSchedule(raw, "c4d9c6200e54c47553b9f98652e00dd7c6605fb95025e8c78257b46ae474b96d")
	if err != nil {
		t.Fatal(err)
	}
	if sched.AuthoritySHA256 != d7.SHA256 {
		t.Fatalf("E0001 authority %s, embedded D7 %s", sched.AuthoritySHA256, d7.SHA256)
	}
	for _, sl := range sched.Slots {
		found := false
		for c := 0; c < 128 && !found; c++ {
			found = production.SeedAt(d7.Authority, sched.Runtime, 1, sl.SlotIndex, c) == sl.Seed
		}
		cid, eid, key := production.CandidateKeys(d7.Authority, sched.Runtime, sl.Sequence, sl.Regime, sl.Seed, sl.LoadProfile)
		if !found || cid != sl.CandidateID || eid != sl.EpisodeID || key != sl.DrawKey {
			t.Fatalf("%s: seed %d found=%t keys %s/%s/%s vs %s/%s/%s", sl.ProductionID, sl.Seed, found, cid, eid, key, sl.CandidateID, sl.EpisodeID, sl.DrawKey)
		}
	}
}
