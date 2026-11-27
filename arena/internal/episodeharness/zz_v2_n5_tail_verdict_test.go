package episodeharness

import (
	"math"
	"math/rand"
	"testing"
	"time"
)

// delta-3 N-5 / delta-4 N5-a: the tail-label rule is a deterministic function
// of stubbed counts; these pin it at the ties and at +/- 1.

const (
	nPre, fPre = int64(1000), int64(900) // a fault failing 90 % of 1000 calls over 100 s
	preWin     = 100 * time.Second
)

// kStar is the largest k whose broken-tail binomial CDF is <= TailAlpha.
func kStar(t *testing.T, nTail int64) int64 {
	t.Helper()
	p := wilsonLower(fPre, nPre, TailAlpha)
	k := int64(-1)
	for binomialCDF(k+1, nTail, p) <= TailAlpha {
		k++
	}
	if k < 1 {
		t.Fatalf("no separable k for nTail %d", nTail)
	}

	return k
}

func TestN5BrokenRejectionTie(t *testing.T) {
	nTail := int64(40)
	ks := kStar(t, nTail)
	big := 300 * time.Second // in-flight bound far above ks: only the broken rejection binds
	for k, want := range map[int64]string{ks - 1: TailInFlightOnly, ks: TailInFlightOnly, ks + 1: TailNotSeparable} {
		d := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, big, nTail, k)
		if d.Verdict != want {
			t.Errorf("k %d (k* %d): %s (cdf %g), want %s", k, ks, d.Verdict, d.BrokenCDF, want)
		}
	}
	a := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, big, nTail, ks)
	b := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, big, nTail, ks+1)
	if !(a.BrokenCDF <= TailAlpha && b.BrokenCDF > TailAlpha) {
		t.Fatalf("cdf at the tie %g / %g", a.BrokenCDF, b.BrokenCDF)
	}
}

func TestN5InflightBoundTie(t *testing.T) {
	// rateLo = poissonLower(1000) / 100 s ~ 9.49/s; max in-flight 2 s -> bound ceil(18.98) = 19
	bound := int64(math.Ceil(poissonLower(nPre, TailAlpha) / preWin.Seconds() * 2))
	if bound != 19 {
		t.Fatalf("bound %d", bound)
	}
	for k, want := range map[int64]string{bound - 1: TailInFlightOnly, bound: TailInFlightOnly, bound + 1: TailAboveBound} {
		if d := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, 2*time.Second, 200, k); d.Verdict != want || d.InflightBound != bound {
			t.Errorf("k %d: %s bound %d, want %s / %d", k, d.Verdict, d.InflightBound, want, bound)
		}
	}
}

func TestN5MinimumCounts(t *testing.T) {
	for n, want := range map[int64]string{TailMinPreCount - 1: TailPreCountLow, TailMinPreCount: TailInFlightOnly} {
		if d := TailVerdictFor(n, n, preWin, 10*time.Second, 300*time.Second, 30, 0); d.Verdict != want {
			t.Errorf("n %d: %s, want %s", n, d.Verdict, want)
		}
	}
	if d := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, 300*time.Second, 0, 0); d.Verdict != TailNotSeparable {
		t.Errorf("an empty tail: %s", d.Verdict)
	}
	if d := TailVerdictFor(nPre, 0, preWin, 10*time.Second, 300*time.Second, 30, 0); d.Verdict != TailNotSeparable {
		t.Errorf("a fault without failures: %s", d.Verdict)
	}
	// one tail call can never reject a 90 % broken target: P(0 failures) ~ 0.11 > alpha
	if d := TailVerdictFor(nPre, fPre, preWin, 2*time.Second, 2*time.Second, 1, 0); d.Verdict != TailNotSeparable {
		t.Errorf("a one-call tail: %s", d.Verdict)
	}
}

// N5-a: the broken hypothesis uses the tail's own counts, so a target still
// failing at its fault-time rate is labelled IN_FLIGHT_ONLY at most ~alpha of
// the time, whatever the post-removal arrival rate (the reviewer saw 71 % at
// 0.5x under the rate-based rule).
func TestN5FalseRecoveredIsRateFree(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	poisson := func(mu float64) int64 { // Knuth, small mu
		l, k, p := math.Exp(-mu), int64(0), 1.0
		for {
			p *= rng.Float64()
			if p <= l {
				return k
			}
			k++
		}
	}
	for _, rateFactor := range []float64{0.25, 0.5, 1, 2} {
		const draws = 2000
		false_ := 0
		for range draws {
			nTail := poisson(10 * 10 * rateFactor) // 10 rps x 10 s tail
			var k int64
			for range nTail {
				if rng.Float64() < 0.9 { // still broken at the fault's own failure fraction
					k++
				}
			}
			if TailVerdictFor(nPre, fPre, preWin, 10*time.Second, 300*time.Second, nTail, k).Verdict == TailInFlightOnly {
				false_++
			}
		}
		if f := float64(false_) / draws; f > 0.06 {
			t.Errorf("rate x%g: false RECOVERED %.3f > alpha", rateFactor, f)
		}
	}
}

func TestN5ClosedFormBounds(t *testing.T) {
	// one-sided 95% Poisson lower bound from n = 20: 13.25 (chi-square 2n = 40 at 0.05, / 2)
	if lo := poissonLower(20, TailAlpha); lo < 13.2 || lo > 13.3 {
		t.Fatalf("poissonLower(20) = %g", lo)
	}
	start := time.Now()
	_ = poissonLower(10_000_000, TailAlpha) // N5-b: closed form, no O(n) loop
	if time.Since(start) > 10*time.Millisecond {
		t.Fatal("poissonLower is not closed form")
	}
	if p := wilsonLower(900, 1000, TailAlpha); p < 0.88 || p > 0.89 {
		t.Fatalf("wilsonLower(900/1000) = %g", p)
	}
	a := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, 2*time.Second, 40, 3)
	if b := TailVerdictFor(nPre, fPre, preWin, 10*time.Second, 2*time.Second, 40, 3); a != b {
		t.Fatal("the rule is not deterministic")
	}
}
