package deployvariant

import (
	"fmt"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/intervention"
)

func env(v string) func(string) string {
	return func(k string) string {
		if k == EnvVariant {
			return v
		}

		return ""
	}
}

func TestDEF010VariantFromEnvIsClosed(t *testing.T) {
	if _, ok, err := FromEnv(env("")); ok || err != nil {
		t.Fatalf("unset variant must be the good build: ok=%v err=%v", ok, err)
	}
	v, ok, err := FromEnv(env("bad-v1"))
	if err != nil || !ok || v != BadV1 {
		t.Fatalf("bad-v1 not resolved: %+v %v %v", v, ok, err)
	}
	for _, raw := range []string{"bad-v2", "BAD-V1", " bad-v1", "bad-v1 ", "1", "error_ppm=1000000", "none"} {
		if _, ok, err := FromEnv(env(raw)); err == nil || ok {
			t.Errorf("unknown variant %q accepted (ok=%v)", raw, ok)
		}
	}
	if _, _, err := FromEnv(nil); err == nil {
		t.Fatal("nil getenv accepted")
	}
	if got := Names(); len(got) != 1 || got[0] != "bad-v1" {
		t.Fatalf("variant table changed without a new version: %v", got)
	}
}

func TestDEF010VariantSelectionDeterministicAndBounded(t *testing.T) {
	const n = 200000
	failed := 0
	for i := 0; i < n; i++ {
		in := fmt.Sprintf("%032x/%016x", i, i*7919)
		a, b := BadV1.Selected(in), BadV1.Selected(in)
		if a != b {
			t.Fatalf("selection not deterministic for %q", in)
		}
		if a {
			failed++
		}
	}
	rate := float64(failed) / n
	if rate < 0.24 || rate > 0.26 {
		t.Fatalf("bad-v1 realized %.4f, want 0.25 +/- 0.01", rate)
	}
	if (Variant{Name: "x", ErrorPPM: 0}).Selected("any") {
		t.Fatal("zero ppm selected a request")
	}
}

type spyBase struct {
	d          intervention.Decision
	requests   int
	downstream []string
}

func (s *spyBase) Request(string) intervention.Decision { s.requests++; return s.d }
func (s *spyBase) Downstream(slot string, failed bool) {
	s.downstream = append(s.downstream, fmt.Sprintf("%s:%v", slot, failed))
}

func TestDEF010HookComposesWithRegistryAndKeepsObservation(t *testing.T) {
	base := &spyBase{d: intervention.Decision{Delay: 5 * time.Millisecond}}
	h := NewHook(BadV1, base)
	fails := 0
	for i := 0; i < 4000; i++ {
		d := h.Request(fmt.Sprintf("t%d/s%d", i, i))
		if d.Delay != 5*time.Millisecond {
			t.Fatalf("registry decision lost: %+v", d)
		}
		if d.Fail {
			fails++
		}
	}
	if base.requests != 4000 {
		t.Fatalf("registry did not see every request: %d", base.requests)
	}
	if fails < 850 || fails > 1150 {
		t.Fatalf("variant failures %d of 4000 not ~25%%", fails)
	}
	base.d = intervention.Decision{Fail: true}
	for i := 0; i < 50; i++ {
		if !h.Request(fmt.Sprintf("x%d", i)).Fail {
			t.Fatal("a registry failure was masked by the variant")
		}
	}
	h.Downstream("c0", true)
	if len(base.downstream) != 1 || base.downstream[0] != "c0:true" {
		t.Fatalf("downstream observation not delegated: %v", base.downstream)
	}

	// No registry (runtime control disabled): the variant alone, and an
	// empty input still draws deterministically per process sequence.
	solo := NewHook(BadV1, nil)
	solo.Downstream("c0", false) // must not panic
	again := NewHook(BadV1, nil)
	for i := 0; i < 100; i++ {
		if solo.Request("") != again.Request("") {
			t.Fatal("sequence-based selection is not reproducible")
		}
	}
}
