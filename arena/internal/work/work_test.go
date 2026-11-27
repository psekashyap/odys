package work

import (
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

func TestExecuteAllocatesApproximatelyConfiguredKB(t *testing.T) {
	s := config.NewSampler(1)

	result, err := Execute(s, config.WorkConfig{
		CPUMs: config.Dist{
			Kind:  "fixed",
			Value: 0,
		},
		AllocKB: config.Dist{
			Kind:  "fixed",
			Value: 8,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got, want := len(result.Allocation), 8*1024; got != want {
		t.Fatalf("allocation length = %d, want %d", got, want)
	}

	// Keep the allocation observably reachable through the result.
	if result.Allocation == nil {
		t.Fatal("allocation unexpectedly nil")
	}
}

func TestExecuteHonoursAllocationClamp(t *testing.T) {
	s := config.NewSampler(2)

	result, err := Execute(s, config.WorkConfig{
		CPUMs: config.Dist{
			Kind:  "fixed",
			Value: 0,
		},
		AllocKB: config.Dist{
			Kind:   "lognormal",
			Median: 100000,
			Sigma:  2,
			Min:    0,
			Max:    4,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got, max := len(result.Allocation), 4*1024; got > max {
		t.Fatalf("allocation escaped clamp: %d > %d", got, max)
	}
}

func TestCPUBurnRunsForApproximatelyConfiguredDuration(t *testing.T) {
	const target = 10 * time.Millisecond

	beforeSink := SinkValue()
	start := time.Now()

	burnCPU(target)

	elapsed := time.Since(start)
	afterSink := SinkValue()

	if elapsed < target {
		t.Fatalf("CPU burn returned early: elapsed=%v target=%v", elapsed, target)
	}

	// Very generous upper limit avoids turning transient machine load into a
	// flaky statistical test while still detecting a pathological implementation.
	if elapsed > 2*time.Second {
		t.Fatalf("CPU burn took pathologically long: %v", elapsed)
	}

	if afterSink == beforeSink {
		t.Fatal("CPU sink did not change; work may have become unobservable")
	}
}

func TestExecuteConcurrentRaceSafety(t *testing.T) {
	s := config.NewSampler(123)

	cfg := config.WorkConfig{
		CPUMs: config.Dist{
			Kind:  "fixed",
			Value: 0.2,
		},
		AllocKB: config.Dist{
			Kind: "uniform",
			Min:  1,
			Max:  4,
		},
	}

	const workers = 16

	var wg sync.WaitGroup
	errs := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			result, err := Execute(s, cfg)
			if err != nil {
				errs <- err
				return
			}
			if len(result.Allocation) < 1024 ||
				len(result.Allocation) > 4*1024 {
				errs <- &allocationRangeError{}
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}
}

func TestConversionRejectsImpossibleValues(t *testing.T) {
	if _, err := millisecondsDuration(-1); err == nil {
		t.Fatal("negative CPU duration accepted")
	}

	if _, err := kibibytesToBytes(-1); err == nil {
		t.Fatal("negative allocation accepted")
	}

	if _, err := millisecondsDuration(1e30); err == nil {
		t.Fatal("unrepresentable CPU duration accepted")
	}

	if _, err := kibibytesToBytes(1e30); err == nil {
		t.Fatal("unrepresentable allocation accepted")
	}
}

type allocationRangeError struct{}

func (*allocationRangeError) Error() string {
	return "allocation escaped configured range"
}
