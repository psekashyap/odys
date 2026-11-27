package productionrun

import (
	"context"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// lateReturnRunner returns a fixed real time after the Sim's Run returned,
// as a CPU-starved runner goroutine (or a wrapper doing post-run work)
// would: the Sim already reports the episode returned while the
// controller's done channel is still empty.
type lateReturnRunner struct {
	sim   *Sim
	delay time.Duration
}

func (r lateReturnRunner) Run(ctx context.Context, p production.SlotPlan) error {
	err := r.sim.Run(ctx, p)
	time.Sleep(r.delay)

	return err
}

// D9-014: while the runner has returned to the Sim but not yet to the
// controller, the episode poll must block, not spin. A spinning loop
// appends an OBSERVATION record per iteration with frozen logical time (H24
// never fires): under CPU contention the test binary grew until the cgroup
// OOM-killed it. The bound here is a handful of observations per slot.
func TestDay9A1P3EpisodePollNeverSpinsWhileTheRunnerReturns(t *testing.T) {
	h := fullHarness(t)
	_, err := h.run(1, func(c *Config) {})
	if err != nil {
		t.Fatal(err)
	}
	before := 0
	_, l, _ := Status(h.root, ModeDryRun)
	for _, e := range l.Entries() {
		if e.Kind == KindObservation {
			before++
		}
	}
	c := h.controller(func(cfg *Config) { cfg.StopAfter = 1 })
	c.Runner = lateReturnRunner{sim: h.sim, delay: 1500 * time.Millisecond}
	if _, err := c.Run(context.Background(), h.auth, h.sha); err != nil {
		t.Fatal(err)
	}
	_, l, _ = Status(h.root, ModeDryRun)
	n := 0
	for _, e := range l.Entries() {
		if e.Kind == KindObservation {
			n++
		}
	}
	if spun := n - before; spun > 5 {
		t.Fatalf("the episode poll spun %d OBSERVATION records in 1.5 s of real time without logical progress (D9-014)", spun)
	}
}
