package liveenv

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
)

// resourceSession is the fake session with a CPU/memory sampler.
type resourceSession struct {
	*fakeSession
	startErr error
	samplers []*fakeResourceSampler
}

type fakeResourceSampler struct {
	s                 *fakeSession
	finished, stopped int
}

func (f *fakeResourceSampler) Finish(context.Context) resourceusage.Evidence {
	f.finished++
	_ = f.s.record("finish-resource-sampling")

	return resourceusage.Evidence{Namespace: "arena-ep-r4", Nodes: []string{"w1"}, Rounds: []resourceusage.Round{}, Pods: []resourceusage.Pod{}}
}

func (f *fakeResourceSampler) Stop() { f.stopped++ }

func (s *resourceSession) StartResourceSampling(context.Context, func() time.Time) (liveworld.EpisodeResourceSampler, error) {
	_ = s.record("start-resource-sampling")
	if s.startErr != nil {
		return nil, s.startErr
	}
	f := &fakeResourceSampler{s: s.fakeSession}
	s.samplers = append(s.samplers, f)

	return f, nil
}

func resourceRunner(t *testing.T, s session, fs *fakeSession, enable bool) (episodeharness.Runner, *Environment) {
	t.Helper()
	clock := harnesstest.NewScaledClock(liveClockScale)
	fs.now = clock.Now
	env, err := New(Options{Session: s, Resolver: stubResolver{}, Clock: clock, Warm: 2 * time.Minute, MetricStep: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if enable {
		env.EnableResourceSampling()
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	return episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: env, Clock: clock}, env
}

func runE1(t *testing.T, r episodeharness.Runner, id string) {
	t.Helper()
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Run(context.Background(), sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: 11})
	if err != nil || res.State != episode.EpisodeArchived {
		t.Fatalf("run: %v (%s)", err, res.State)
	}
}

// Repair4: an enabled sampler shares the log capture's lifecycle -- it
// starts after the admitted baseline, before the observation window, and
// finishes once with the window's collection -- and never changes the
// episode; a disabled one never runs.
func TestRepair4ResourceSamplingSpansTheObservationWindow(t *testing.T) {
	fs := liveSessionForEpisode()
	s := &resourceSession{fakeSession: fs}
	r, env := resourceRunner(t, s, fs, true)
	runE1(t, r, "ep-r4-sampling")

	if len(s.samplers) != 1 || s.samplers[0].finished != 1 {
		t.Fatalf("samplers %+v", s.samplers)
	}
	calls := fs.Calls()
	idx := func(name string) int {
		for i, c := range calls {
			if c == name {
				return i
			}
		}

		return -1
	}
	if a, b, c := idx("start-log-capture"), idx("start-resource-sampling"), idx("finish-resource-sampling"); a < 0 || b < a || c < b {
		t.Fatalf("sampler lifecycle out of order: %v", calls)
	}
	if ev := env.ResourceEvidence(); ev == nil || ev.Namespace != "arena-ep-r4" {
		t.Fatalf("evidence %+v", ev)
	}
	if err := env.Destroy(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Disabled (every pre-Factory-v4 run): no sampler, no evidence.
	fs2 := liveSessionForEpisode()
	s2 := &resourceSession{fakeSession: fs2}
	r2, env2 := resourceRunner(t, s2, fs2, false)
	runE1(t, r2, "ep-r4-off")
	if len(s2.samplers) != 0 || env2.ResourceEvidence() != nil {
		t.Fatal("a run without resource sampling sampled")
	}
}

// A sampler that cannot start never fails the episode: it is recorded as
// failed collection evidence (COLLECTION_FAILED downstream, never zero).
func TestRepair4ResourceSamplerStartFailureIsEvidence(t *testing.T) {
	fs := liveSessionForEpisode()
	s := &resourceSession{fakeSession: fs, startErr: errors.New("no kubectl reader")}
	r, env := resourceRunner(t, s, fs, true)
	runE1(t, r, "ep-r4-nostart")
	ev := env.ResourceEvidence()
	if ev == nil || ev.NodesError == "" || len(ev.Rounds) != 0 {
		t.Fatalf("a sampler that did not start: %+v", ev)
	}

	// Destroy stops a sampler still running.
	fs2 := healthySession()
	s2 := &resourceSession{fakeSession: fs2}
	env2, err := New(Options{Session: s2, Resolver: stubResolver{}, Clock: fastClock{}, Warm: time.Millisecond, MetricStep: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	env2.EnableResourceSampling()
	env2.startResourceSampling(context.Background())
	if err := env2.Destroy(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s2.samplers) != 1 || s2.samplers[0].stopped != 1 || s2.samplers[0].finished != 0 {
		t.Fatalf("Destroy left the sampler running: %+v", s2.samplers)
	}
}
