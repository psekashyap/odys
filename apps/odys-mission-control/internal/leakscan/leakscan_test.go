package leakscan

import (
	"encoding/base64"
	"math/rand/v2"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// TestMatcherEqualsScan: the single-pass automaton reports exactly what
// the per-token scan reports, on planted and random corpora.
func TestMatcherEqualsScan(t *testing.T) {
	tokens := []string{"canary-case-91d2", "CANARY-ACT-7F3A", "7777.123", "P000002", "truth_seal", "FAULT_INJECTION_START",
		"2001-02-03T04:05:06", "981173106000", "sha:abc", "Grüße-token"}
	m := NewMatcher(tokens)
	r := rand.New(rand.NewPCG(1, 2))
	alphabet := "abcdefABCDEF0123456789_-:./\"{}[], P"
	for i := 0; i < 2000; i++ {
		var b strings.Builder
		for j := 0; j < 200+r.IntN(400); j++ {
			if r.IntN(60) == 0 {
				tok := tokens[r.IntN(len(tokens))]
				forms := Forms(tok)
				f := forms[r.IntN(len(forms))]
				if r.IntN(2) == 0 {
					f = strings.ToUpper(f)
				}
				b.WriteString(f)
			}
			b.WriteByte(alphabet[r.IntN(len(alphabet))])
		}
		c := []byte(b.String())
		got, want := m.Scan(c), Scan(c, tokens)
		sort.Strings(got)
		sort.Strings(want)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("corpus %d: matcher %v, scan %v", i, got, want)
		}
	}
	enc := base64.StdEncoding.EncodeToString([]byte("canary-case-91d2"))
	if hits := m.Scan([]byte(`{"x":"` + enc[2:] + enc + `"}`)); len(hits) != 1 || !strings.Contains(hits[0], "canary-case-91d2") {
		t.Fatalf("base64 form: %v", hits)
	}
	// Unicode lowercasing turns the Kelvin sign into an ASCII 'k'
	kelvin := []string{"kelvin-token"}
	if got, want := NewMatcher(kelvin).Scan([]byte("\u212Aelvin-token")), Scan([]byte("\u212Aelvin-token"), kelvin); !reflect.DeepEqual(got, want) {
		t.Fatalf("non-ASCII corpus: matcher %v, scan %v", got, want)
	}
	if hits := m.Scan([]byte("clean corpus")); len(hits) != 0 {
		t.Fatalf("clean: %v", hits)
	}
}
