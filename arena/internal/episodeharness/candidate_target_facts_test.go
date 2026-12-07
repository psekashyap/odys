package episodeharness

// DEF-032 (Day 8, DIAGNOSTIC/UNQUALIFIED): test-only. Emits the real production.TargetFacts of the
// span-budget replacement candidate worlds through DEF-027's def027FactsToolBytes, which
// TestDEF027FactsToolBytes proves byte-identical to the sealed d8lv2-target-facts tool. No production
// code changes.
//
//	go test ./internal/episodeharness -run TestDEF032CandidateFacts -args -def032.facts.out=<dir>

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var def032FactsOut = flag.String("def032.facts.out", "", "DEF-032: write candidate-world TARGET-FACTS here")

func TestDEF032CandidateFacts(t *testing.T) {
	for _, c := range []struct {
		regime, bundle string
		seed           int64
	}{
		{"small_dense", "753a102cb18290d06abd67d653e57a68778573fbc070b2917ee36a44c2085025", 91000035},
		{"medium_mixed", "b2f892fe87295acf81b881a0f497faccd538ffb801864962bba42ab9946d3a12", 91000033},
	} {
		got, b := def027FactsToolBytes(t, c.regime, c.seed)
		if b.WorldBundleSHA256 != c.bundle {
			t.Fatalf("%s/%d bundle %s, want %s", c.regime, c.seed, b.WorldBundleSHA256, c.bundle)
		}
		if *def032FactsOut != "" {
			name := "TARGET-FACTS-" + c.regime + "-" + itoaDEF032(c.seed) + ".json"
			if err := os.WriteFile(filepath.Join(*def032FactsOut, name), got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func itoaDEF032(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}

	return string(buf[i:])
}
