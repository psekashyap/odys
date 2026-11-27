package config

import (
	"math"
	"sort"
	"sync"
	"testing"
)

func TestSamplerFixed(t *testing.T) {
	s := NewSampler(1)

	for i := 0; i < 100; i++ {
		got, err := s.Sample(Dist{
			Kind:  "fixed",
			Value: 7.5,
		})
		if err != nil {
			t.Fatal(err)
		}
		if got != 7.5 {
			t.Fatalf("fixed sample = %v, want 7.5", got)
		}
	}
}

func TestSamplerUniformBounds(t *testing.T) {
	s := NewSampler(2)
	d := Dist{
		Kind: "uniform",
		Min:  3,
		Max:  9,
	}

	for i := 0; i < 10000; i++ {
		got, err := s.Sample(d)
		if err != nil {
			t.Fatal(err)
		}
		if got < d.Min || got > d.Max {
			t.Fatalf("uniform sample %v outside [%v,%v]", got, d.Min, d.Max)
		}
	}
}

func TestSamplerLognormalApproximateMedian(t *testing.T) {
	const wantMedian = 20.0

	s := NewSampler(42)
	d := Dist{
		Kind:   "lognormal",
		Median: wantMedian,
		Sigma:  0.35,
		Min:    0,
		Max:    1000,
	}

	const n = 20001
	values := make([]float64, 0, n)

	for i := 0; i < n; i++ {
		got, err := s.Sample(d)
		if err != nil {
			t.Fatal(err)
		}
		values = append(values, got)
	}

	sort.Float64s(values)
	gotMedian := values[len(values)/2]

	// The test is deterministic because the RNG seed is fixed. The tolerance
	// tests the configured parameterization without depending on random luck.
	if math.Abs(gotMedian-wantMedian)/wantMedian > 0.05 {
		t.Fatalf(
			"lognormal median = %.4f, want within 5%% of %.4f",
			gotMedian,
			wantMedian,
		)
	}
}

func TestSamplerLognormalMaximumClamp(t *testing.T) {
	s := NewSampler(99)
	d := Dist{
		Kind:   "lognormal",
		Median: 100,
		Sigma:  3,
		Min:    0,
		Max:    25,
	}

	sawClamp := false

	for i := 0; i < 10000; i++ {
		got, err := s.Sample(d)
		if err != nil {
			t.Fatal(err)
		}

		if got < 0 {
			t.Fatalf("lognormal produced negative value: %v", got)
		}
		if got > d.Max {
			t.Fatalf("lognormal escaped maximum clamp: %v > %v", got, d.Max)
		}
		if got == d.Max {
			sawClamp = true
		}
	}

	if !sawClamp {
		t.Fatal("test never exercised the configured maximum clamp")
	}
}

func TestSamplerZipfBounds(t *testing.T) {
	s := NewSampler(7)
	d := Dist{
		Kind: "zipf",
		Min:  4,
		Max:  40,
		S:    1.3,
	}

	for i := 0; i < 10000; i++ {
		got, err := s.Sample(d)
		if err != nil {
			t.Fatal(err)
		}

		if got < d.Min || got > d.Max {
			t.Fatalf("zipf sample %v outside [%v,%v]", got, d.Min, d.Max)
		}
		if math.Trunc(got) != got {
			t.Fatalf("zipf produced non-integral sample %v", got)
		}
	}
}

func TestSamplerSameSeedIsDeterministic(t *testing.T) {
	a := NewSampler(12345)
	b := NewSampler(12345)

	d := Dist{
		Kind:   "lognormal",
		Median: 10,
		Sigma:  0.4,
		Min:    0,
		Max:    100,
	}

	for i := 0; i < 100; i++ {
		av, err := a.Sample(d)
		if err != nil {
			t.Fatal(err)
		}
		bv, err := b.Sample(d)
		if err != nil {
			t.Fatal(err)
		}

		if av != bv {
			t.Fatalf(
				"same seed diverged at sample %d: %v != %v",
				i,
				av,
				bv,
			)
		}
	}
}

func TestSamplerConcurrentUse(t *testing.T) {
	s := NewSampler(8675309)
	d := Dist{
		Kind: "uniform",
		Min:  0,
		Max:  10,
	}

	const (
		workers = 16
		draws   = 1000
	)

	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for j := 0; j < draws; j++ {
				got, err := s.Sample(d)
				if err != nil {
					errs <- err
					return
				}
				if got < 0 || got > 10 {
					errs <- &sampleRangeError{value: got}
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}
}

type sampleRangeError struct {
	value float64
}

func (e *sampleRangeError) Error() string {
	return "sample escaped configured bounds"
}
