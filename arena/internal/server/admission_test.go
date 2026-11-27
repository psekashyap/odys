package server

import (
	"sync"
	"testing"
)

func mustController(
	t *testing.T,
	max int,
	threshold float64,
	graceful bool,
) *AdmissionController {
	t.Helper()

	c, err := NewAdmissionController(max, threshold, graceful)
	if err != nil {
		t.Fatal(err)
	}

	return c
}

func TestBelowThresholdIsNormal(t *testing.T) {
	c := mustController(t, 10, 0.8, true)

	admissions := make([]*Admission, 0, 7)
	for i := 0; i < 7; i++ {
		a := c.Admit()
		admissions = append(admissions, a)

		if a.Mode() != AdmissionNormal {
			t.Fatalf(
				"request %d mode=%v, want normal",
				i+1,
				a.Mode(),
			)
		}
	}

	for _, a := range admissions {
		a.Release()
	}

	if c.Inflight() != 0 {
		t.Fatalf("inflight=%d after release, want 0", c.Inflight())
	}
}

func TestGracefulThresholdAdmitsButSkipsOptional(t *testing.T) {
	c := mustController(t, 10, 0.8, true)

	admissions := make([]*Admission, 0, 8)
	for i := 0; i < 8; i++ {
		admissions = append(admissions, c.Admit())
	}

	target := admissions[7]

	if target.Inflight() != 8 {
		t.Fatalf("inflight=%d, want 8", target.Inflight())
	}
	if target.Utilisation() != 0.8 {
		t.Fatalf("utilisation=%v, want 0.8", target.Utilisation())
	}
	if target.Mode() != AdmissionDegraded {
		t.Fatalf("mode=%v, want degraded", target.Mode())
	}
	if !target.SkipOptional() {
		t.Fatal("degraded admission did not request optional-work skip")
	}

	for _, a := range admissions {
		a.Release()
	}
}

func TestThresholdWithoutGracefulDegradeSheds(t *testing.T) {
	c := mustController(t, 10, 0.8, false)

	admissions := make([]*Admission, 0, 8)
	for i := 0; i < 8; i++ {
		admissions = append(admissions, c.Admit())
	}

	if admissions[7].Mode() != AdmissionShed {
		t.Fatalf("mode=%v, want shed", admissions[7].Mode())
	}

	for _, a := range admissions {
		a.Release()
	}
}

func TestMaxConcurrentAlwaysShedsEvenWhenGraceful(t *testing.T) {
	c := mustController(t, 4, 0.5, true)

	admissions := []*Admission{
		c.Admit(),
		c.Admit(),
		c.Admit(),
		c.Admit(),
	}

	if admissions[3].Inflight() != 4 {
		t.Fatalf("inflight=%d, want 4", admissions[3].Inflight())
	}
	if admissions[3].Mode() != AdmissionShed {
		t.Fatalf(
			"at max_concurrent mode=%v, want shed",
			admissions[3].Mode(),
		)
	}

	for _, a := range admissions {
		a.Release()
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	c := mustController(t, 10, 0.8, true)

	a := c.Admit()
	a.Release()
	a.Release()

	if c.Inflight() != 0 {
		t.Fatalf("double release corrupted inflight: %d", c.Inflight())
	}
}

func TestAdmissionControllerConcurrentAccounting(t *testing.T) {
	c := mustController(t, 1000, 0.9, true)

	const workers = 128

	start := make(chan struct{})
	release := make(chan struct{})

	var ready sync.WaitGroup
	ready.Add(workers)

	var done sync.WaitGroup
	done.Add(workers)

	for i := 0; i < workers; i++ {
		go func() {
			defer done.Done()

			<-start
			a := c.Admit()
			ready.Done()

			<-release
			a.Release()
		}()
	}

	close(start)
	ready.Wait()

	if got := c.Inflight(); got != workers {
		t.Fatalf("inflight=%d, want %d", got, workers)
	}

	close(release)
	done.Wait()

	if got := c.Inflight(); got != 0 {
		t.Fatalf("inflight after completion=%d, want 0", got)
	}
}
