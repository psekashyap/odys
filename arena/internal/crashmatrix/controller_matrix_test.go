package crashmatrix

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const matrixEpisode = "ep-cp7-matrix"

// The test lease actuator must itself pass the unmodified generic actuator
// contract suite before it may stand for EXTERNAL_LEASE_TTL in the matrix.
func TestLeaseActuatorPassesGenericContractSuite(t *testing.T) {
	s := leaseSubject()
	subject := fault.ContractSubject{
		Descriptor: s.descriptor(),
		Params:     s.params,
		NewActuator: func(env fault.ContractEnv) fault.Actuator {
			return s.new(actuator.Env{Resolver: env.Resolver, Now: env.Now})
		},
	}
	for _, c := range fault.ContractCases(subject) {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			if err := c.Run(ctxT(t)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// crashRun is one cell of a crash matrix.
type crashRun struct {
	placements []placement
	sc         scenario
	// crashes lists, per successive process, the effect it dies before
	// (0 = runs to completion). The last process never crashes.
	crashes []int
}

func (r crashRun) String() string {
	var ks []string
	for _, k := range r.crashes {
		ks = append(ks, fmt.Sprint(k))
	}

	return fmt.Sprintf("%s crash-before-effects=[%s]", r.sc, strings.Join(ks, ","))
}

// run executes the cell and returns the first invariant violation, with the
// effect trace of every crashed process.
func (r crashRun) run(t *testing.T) error {
	t.Helper()
	ctx := ctxT(t)
	h := newHarness(t, matrixEpisode, r.placements...)
	var traces []string
	fail := func(err error) error {
		return fmt.Errorf("%s: %w\n  traces:\n  %s", r, err, strings.Join(traces, "\n  --\n  "))
	}

	for i, k := range r.crashes {
		plan := newPlan(k)
		p, err := h.open(plan)
		if err == nil {
			if i == 0 {
				err = p.runOriginal(ctx)
			} else {
				err = p.resumeAndComplete(ctx, r.sc.unreachable)
			}
		}
		traces = append(traces, plan.String())
		if err != nil && !plan.isDead() {
			return fail(fmt.Errorf("process %d failed without crashing: %w", i+1, err))
		}
		if p != nil {
			p.exit()
		}
		h.restart(r.sc)
		if p != nil {
			if err := h.checkDurable(ctx, p); err != nil {
				return fail(err)
			}
		}
	}

	final, err := h.open(newPlan(0))
	if err != nil {
		return fail(err)
	}
	if err := final.resumeAndComplete(ctx, r.sc.unreachable); err != nil {
		return fail(fmt.Errorf("final process: %w", err))
	}
	final.exit()
	if err := h.checkFinal(ctx, r.sc); err != nil {
		return fail(err)
	}
	if !r.sc.unreachable {
		if err := h.checkQuiescent(ctx); err != nil {
			return fail(err)
		}
	}
	h.disk.checkMirror(t)

	return nil
}

func (p *process) resumeAndComplete(ctx context.Context, tolerate bool) error {
	if _, err := p.ctrl.Resume(ctx); err != nil && !tolerate {
		return fmt.Errorf("resume: %w", err)
	}

	return p.complete(ctx, tolerate)
}

// effectsOf counts the effects of an uncrashed original run, after checking
// that the uncrashed run itself satisfies every invariant.
func effectsOf(t *testing.T, ps ...placement) int {
	t.Helper()
	ctx := ctxT(t)
	h := newHarness(t, matrixEpisode, ps...)
	plan := newPlan(0)
	p := h.mustOpen(plan)
	if err := p.runOriginal(ctx); err != nil {
		t.Fatalf("uncrashed run: %v", err)
	}
	p.exit()
	if err := h.checkFinal(ctx, scenario{}); err != nil {
		t.Fatalf("uncrashed run: %v", err)
	}
	recs, err := h.journalRecords(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, fc := range h.faults {
		if recs[fc.key()].State != episode.FaultRecoveryVerified {
			t.Fatalf("uncrashed %s ended %s", fc.s.id, recs[fc.key()].State)
		}
	}

	return plan.effects()
}

// resumeEffectsOf counts the effects of the first restarted process after
// the original crashed before effect k1.
func resumeEffectsOf(t *testing.T, sc scenario, k1 int, ps ...placement) int {
	t.Helper()
	ctx := ctxT(t)
	h := newHarness(t, matrixEpisode, ps...)
	if p, err := h.open(newPlan(k1)); err == nil {
		_ = p.runOriginal(ctx)
		p.exit()
	}
	h.restart(sc)
	plan := newPlan(0)
	q, err := h.open(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.resumeAndComplete(ctx, sc.unreachable); err != nil {
		t.Fatalf("resume after crash at %d: %v", k1, err)
	}

	return plan.effects()
}

var restartScenarios = []scenario{
	{},
	{powerLoss: true},
	{targetRestart: true},
	{powerLoss: true, targetRestart: true},
	{late: true},
	{powerLoss: true, late: true},
	{unreachable: true},
}

// Single crash: every actuator (all three recovery modes, all ten
// registrations), every crash point of a whole lifecycle, every restart
// scenario, with a brand-new process afterwards.
func TestControllerSingleCrashMatrix(t *testing.T) {
	// Each cell owns its disk, journal and fake providers. Run the three
	// independent matrices concurrently so the package timeout covers the
	// longest matrix, rather than the sum of all matrix runtimes under -race.
	t.Parallel()
	for _, s := range allSubjects() {
		s := s
		t.Run(s.id, func(t *testing.T) {
			t.Parallel()
			ps := []placement{ownTarget(s)}
			n := effectsOf(t, ps...)
			t.Logf("%s (%s): %d effects, %d crash points x %d scenarios", s.id, s.mode, n, n+1, len(restartScenarios))
			for _, sc := range restartScenarios {
				for k := 1; k <= n+1; k++ {
					if err := (crashRun{placements: ps, sc: sc, crashes: []int{k}}).run(t); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// Double crash: the restarted process crashes too, at every one of its own
// effects, with power loss both times. One actuator per recovery mode.
func TestControllerDoubleCrashMatrix(t *testing.T) {
	t.Parallel()
	for _, id := range []string{actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency, leaseActuatorID} {
		s := subjectByID(t, id)
		t.Run(s.id, func(t *testing.T) {
			t.Parallel()
			ps := []placement{ownTarget(s)}
			sc := scenario{powerLoss: true}
			n := effectsOf(t, ps...)
			cells := 0
			defer func() { t.Logf("%s (%s): %d double-crash cells", s.id, s.mode, cells) }()
			for k1 := 1; k1 <= n; k1++ {
				m := resumeEffectsOf(t, sc, k1, ps...)
				for k2 := 1; k2 <= m; k2++ {
					cells++
					if err := (crashRun{placements: ps, sc: sc, crashes: []int{k1, k2}}).run(t); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

// Overlapping faults in one episode: every recovery mode at once, two faults
// sharing one target, all ACTIVE together; a single crash anywhere in the
// combined run, every restart scenario.
func TestControllerOverlappingFaultsCrashMatrix(t *testing.T) {
	t.Parallel()
	shared := provider.Ref("target/arena-node")
	ps := []placement{
		ownTarget(subjectByID(t, actuator.ActuatorPodCrash)),
		ownTarget(subjectByID(t, actuator.ActuatorRedisLatency)),
		ownTarget(subjectByID(t, leaseActuatorID)),
		on(subjectByID(t, actuator.ActuatorServiceLatency), shared),
		on(subjectByID(t, actuator.ActuatorErrorRate), shared),
	}
	n := effectsOf(t, ps...)
	t.Logf("overlapping run: %d effects, %d crash points x %d scenarios", n, n+1, len(restartScenarios))
	for _, sc := range restartScenarios {
		sc := sc
		t.Run(sc.String(), func(t *testing.T) {
			t.Parallel()
			for k := 1; k <= n+1; k++ {
				if err := (crashRun{placements: ps, sc: sc, crashes: []int{k}}).run(t); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
