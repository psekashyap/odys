package canary

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func authority() Authority {
	return Authority{
		SourceManifestSHA256: "src", ArenaGateSHA256: "gate", ArenaCtlSHA256: "ctl", RuntimeImageID: "sha256:img",
		FrozenDatasets: map[string]map[string]string{
			"dataset-v1":          {"corpus-selection.jsonl": "65db"},
			"dataset-v1.1-pre-v4": {"corpus-selection.jsonl": "8140"},
		},
	}
}

func clean(phase string) Observation {
	a := authority()

	return Observation{
		At: time.Unix(1000, 0), Phase: phase,
		SourceManifestSHA256: a.SourceManifestSHA256, ArenaGateSHA256: a.ArenaGateSHA256, ArenaCtlSHA256: a.ArenaCtlSHA256,
		RuntimeImageID: a.RuntimeImageID, FrozenDatasets: a.FrozenDatasets, OldCampaignPaused: true,
	}
}

func goodEvidence(ep string) *EpisodeEvidence {
	return &EpisodeEvidence{EpisodeID: ep, ManifestRead: true, ArchiveComplete: true, ArchiveSHA256: "arch",
		ManifestVerdict: "TRAINABLE", SidecarValid: true, SidecarVerdict: "TRAINABLE", SidecarManifestOK: true}
}

func codes(vs []Violation) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Code)
	}

	return out
}

func only(t *testing.T, vs []Violation, code string) {
	t.Helper()
	if len(vs) == 0 {
		t.Fatalf("no violation, want %s", code)
	}
	for _, v := range vs {
		if v.Code != code {
			t.Fatalf("violations %v, want only %s", codes(vs), code)
		}
	}
}

func TestEvaluateRules(t *testing.T) {
	a, l := authority(), DefaultLimits()
	for _, phase := range []string{PhasePreflight, PhaseEpisode} {
		if vs := Evaluate(a, l, clean(phase)); len(vs) != 0 {
			t.Fatalf("%s: clean observation violates %v", phase, vs)
		}
	}
	post := clean(PhasePostflight)
	ret := post.At.Add(-time.Minute)
	post.EpisodeReturned, post.Evidence = &ret, goodEvidence("ep-1")
	if vs := Evaluate(a, l, post); len(vs) != 0 {
		t.Fatalf("clean postflight violates %v", vs)
	}

	mut := func(phase string, f func(*Observation)) []Violation {
		o := clean(phase)
		if phase == PhasePostflight {
			r := o.At.Add(-time.Minute)
			o.EpisodeReturned, o.Evidence = &r, goodEvidence("ep-1")
		}
		f(&o)

		return Evaluate(a, l, o)
	}
	only(t, mut(PhasePreflight, func(o *Observation) { o.Worlds = []string{"arena-ep-x"} }), ViolationConcurrentWorlds)
	only(t, mut(PhasePreflight, func(o *Observation) { o.OtherArenaGateRunning = true }), ViolationConcurrentWorlds)
	only(t, mut(PhaseEpisode, func(o *Observation) { o.Worlds = []string{"arena-ep-a", "arena-ep-b"} }), ViolationConcurrentWorlds)
	if vs := mut(PhaseEpisode, func(o *Observation) { o.Worlds = []string{"arena-ep-a"} }); len(vs) != 0 {
		t.Fatalf("the episode's own world: %v", vs)
	}
	only(t, mut(PhaseEpisode, func(o *Observation) { s := o.At.Add(-2 * time.Hour); o.EpisodeStarted = &s }), ViolationRunawayEpisode)
	only(t, mut(PhasePostflight, func(o *Observation) {
		r := o.At.Add(-time.Hour)
		o.EpisodeReturned, o.Worlds, o.Terminating = &r, []string{"arena-ep-a"}, []string{"arena-ep-a"}
	}), ViolationStuckCleanup)
	if vs := mut(PhasePostflight, func(o *Observation) { o.Worlds = []string{"arena-ep-a"} }); len(vs) != 0 {
		t.Fatalf("a world still terminating within the grace: %v", vs)
	}
	only(t, mut(PhasePostflight, func(o *Observation) { o.Evidence.ArchiveComplete = false }), ViolationArchiveFinalization)
	only(t, mut(PhasePostflight, func(o *Observation) { o.Evidence.ManifestRead, o.Evidence.ManifestError = false, "missing" }), ViolationArchiveFinalization)
	only(t, mut(PhasePostflight, func(o *Observation) { o.Evidence.SidecarValid, o.Evidence.SidecarError = false, "missing" }), ViolationSidecarProduction)
	only(t, mut(PhasePostflight, func(o *Observation) { o.Evidence.SidecarVerdict = "NOT_TRAINABLE" }), ViolationVerdictRewritten)
	only(t, mut(PhasePostflight, func(o *Observation) { o.Evidence.SidecarManifestOK = false }), ViolationVerdictRewritten)
	for name, f := range map[string]func(*Observation){
		"source": func(o *Observation) { o.SourceManifestSHA256 = "other" },
		"gate":   func(o *Observation) { o.ArenaGateSHA256 = "other" },
		"ctl":    func(o *Observation) { o.ArenaCtlSHA256 = "other" },
		"image":  func(o *Observation) { o.RuntimeImageID = "sha256:other" },
	} {
		vs := mut(PhaseEpisode, f)
		if len(vs) != 1 || vs[0].Code != ViolationAuthorityMismatch {
			t.Fatalf("%s mismatch: %v", name, vs)
		}
	}
	only(t, mut(PhaseEpisode, func(o *Observation) {
		o.FrozenDatasets = map[string]map[string]string{"dataset-v1": {"corpus-selection.jsonl": "65db"}, "dataset-v1.1-pre-v4": {"corpus-selection.jsonl": "beef"}}
	}), ViolationFrozenDatasetMutated)
	only(t, mut(PhaseEpisode, func(o *Observation) {
		o.FrozenDatasets = map[string]map[string]string{"dataset-v1": {"corpus-selection.jsonl": "65db", "new": "x"}, "dataset-v1.1-pre-v4": {"corpus-selection.jsonl": "8140"}}
	}), ViolationFrozenDatasetMutated)
	only(t, mut(PhasePreflight, func(o *Observation) { o.OldCampaignPaused = false }), ViolationOldCampaignActive)
	only(t, mut(PhasePreflight, func(o *Observation) { o.OldSupervisorRunning = true }), ViolationOldCampaignActive)
	only(t, mut(PhaseEpisode, func(o *Observation) { o.Errors = []string{"kubectl: connection refused"} }), ViolationObservationFailed)
}

// fakeProbe scripts observations: worlds exist only while an episode runs
// (unless a hook changes that); hooks can inject faults.
type fakeProbe struct {
	mu      sync.Mutex
	running map[string]bool
	hook    func(phase string, c *Candidate, o *Observation)
}

func (p *fakeProbe) Observe(_ context.Context, phase string, c *Candidate) Observation {
	p.mu.Lock()
	defer p.mu.Unlock()
	o := clean(phase)
	o.At = time.Now()
	for ep := range p.running {
		o.Worlds = append(o.Worlds, "arena-"+ep)
	}
	if phase == PhasePostflight && c != nil {
		o.Evidence = goodEvidence(c.EpisodeID)
	}
	if p.hook != nil {
		p.hook(phase, c, &o)
	}

	return o
}

// fakeRunner holds the episode's world for a while and records overlap.
type fakeRunner struct {
	probe    *fakeProbe
	hold     time.Duration
	mu       sync.Mutex
	active   int
	maxSeen  int
	ran      []string
	blockCtx bool
}

func (r *fakeRunner) Run(ctx context.Context, c Candidate) error {
	r.mu.Lock()
	r.active++
	r.maxSeen = max(r.maxSeen, r.active)
	r.ran = append(r.ran, c.ID)
	r.mu.Unlock()
	r.probe.mu.Lock()
	if r.probe.running == nil {
		r.probe.running = map[string]bool{}
	}
	r.probe.running[c.EpisodeID] = true
	r.probe.mu.Unlock()
	defer func() {
		r.probe.mu.Lock()
		delete(r.probe.running, c.EpisodeID)
		r.probe.mu.Unlock()
		r.mu.Lock()
		r.active--
		r.mu.Unlock()
	}()
	if r.blockCtx {
		<-ctx.Done()

		return ctx.Err()
	}
	select {
	case <-time.After(r.hold):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func plan(n int) RunPlan {
	p := RunPlan{Schema: RunPlanSchema}
	for i := 0; i < n; i++ {
		id := string(rune('a' + i))
		p.Candidates = append(p.Candidates, Candidate{ID: "cand-" + id, EpisodeID: "ep-" + id, Regime: "small_sparse", Seed: int64(i), LoadProfile: "HEALTHY_NORMAL"})
	}

	return p
}

func controller(t *testing.T, probe *fakeProbe, runner Runner) *Controller {
	dir := t.TempDir()
	l := DefaultLimits()
	l.PollInterval, l.CleanupGrace, l.MaxEpisodeDuration = 5*time.Millisecond, 200*time.Millisecond, 2*time.Second

	return &Controller{Authority: authority(), Limits: l, Probe: probe, Runner: runner,
		LatchPath: filepath.Join(dir, "STOP"), LedgerPath: filepath.Join(dir, "ledger.jsonl"),
		Sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}}
}

func TestControllerRunsSequentiallyWithOneWorld(t *testing.T) {
	probe := &fakeProbe{}
	runner := &fakeRunner{probe: probe, hold: 30 * time.Millisecond}
	c := controller(t, probe, runner)
	res, err := c.Run(context.Background(), plan(3))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Completed) != 3 || runner.maxSeen != 1 || strings.Join(runner.ran, ",") != "cand-a,cand-b,cand-c" {
		t.Fatalf("result %+v, max concurrent episodes %d, order %v", res, runner.maxSeen, runner.ran)
	}
	if _, err := os.Stat(c.LatchPath); !os.IsNotExist(err) {
		t.Fatal("a clean run latched")
	}
	raw, _ := os.ReadFile(c.LedgerPath)
	if !strings.Contains(string(raw), `"kind":"CANDIDATE_COMPLETE"`) || !strings.Contains(string(raw), LedgerSchema) {
		t.Fatal("ledger lacks records")
	}
}

// stopsBeforeNext runs a two-candidate plan with a fault injected into the
// first and requires the stop, the latch and that the second never ran.
func stopsBeforeNext(t *testing.T, code string, runner func(*fakeProbe) *fakeRunner, hook func(phase string, c *Candidate, o *Observation)) {
	t.Helper()
	probe := &fakeProbe{hook: hook}
	r := runner(probe)
	c := controller(t, probe, r)
	res, err := c.Run(context.Background(), plan(2))
	if !errors.Is(err, ErrStopped) || res.StoppedAt != "cand-a" {
		t.Fatalf("%s: err=%v result=%+v", code, err, res)
	}
	found := false
	for _, v := range res.Violations {
		found = found || v.Code == code
	}
	if !found {
		t.Fatalf("violations %v, want %s", codes(res.Violations), code)
	}
	if strings.Join(r.ran, ",") != "cand-a" && len(r.ran) != 0 {
		t.Fatalf("%s: the next candidate ran: %v", code, r.ran)
	}
	latch, err := os.ReadFile(c.LatchPath)
	if err != nil || !strings.Contains(string(latch), code) {
		t.Fatalf("%s: latch %q %v", code, latch, err)
	}
	// A latched controller refuses to start at all.
	again := &fakeRunner{probe: &fakeProbe{}, hold: time.Millisecond}
	c.Runner = again
	c.Probe = again.probe
	if _, err := c.Run(context.Background(), plan(1)); !errors.Is(err, ErrStopped) || len(again.ran) != 0 {
		t.Fatalf("%s: a latched controller started: %v %v", code, err, again.ran)
	}
}

func TestControllerStopsBeforeTheNextCandidate(t *testing.T) {
	normal := func(p *fakeProbe) *fakeRunner { return &fakeRunner{probe: p, hold: 40 * time.Millisecond} }
	first := func(c *Candidate) bool { return c != nil && c.ID == "cand-a" }

	stopsBeforeNext(t, ViolationConcurrentWorlds, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhaseEpisode {
			o.Worlds = append(o.Worlds, "arena-ep-intruder")
		}
	})
	stopsBeforeNext(t, ViolationRunawayEpisode, func(p *fakeProbe) *fakeRunner {
		return &fakeRunner{probe: p, blockCtx: true}
	}, nil)
	stopsBeforeNext(t, ViolationStuckCleanup, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhasePostflight {
			o.Worlds, o.Terminating = []string{"arena-ep-a"}, []string{"arena-ep-a"}
		}
	})
	stopsBeforeNext(t, ViolationArchiveFinalization, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhasePostflight && first(c) {
			o.Evidence.ArchiveComplete = false
		}
	})
	stopsBeforeNext(t, ViolationSidecarProduction, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhasePostflight && first(c) {
			o.Evidence.SidecarValid, o.Evidence.SidecarError = false, "no sidecar"
		}
	})
	stopsBeforeNext(t, ViolationAuthorityMismatch, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhaseEpisode {
			o.RuntimeImageID = "sha256:swapped"
		}
	})
	stopsBeforeNext(t, ViolationFrozenDatasetMutated, normal, func(phase string, c *Candidate, o *Observation) {
		if phase == PhaseEpisode {
			o.FrozenDatasets = map[string]map[string]string{"dataset-v1": {"corpus-selection.jsonl": "changed"}, "dataset-v1.1-pre-v4": {"corpus-selection.jsonl": "8140"}}
		}
	})
	stopsBeforeNext(t, ViolationOldCampaignActive, normal, func(phase string, c *Candidate, o *Observation) {
		o.OldSupervisorRunning = true
	})
}

// A preflight violation stops before any episode runs.
func TestControllerPreflightRunsNothing(t *testing.T) {
	probe := &fakeProbe{hook: func(phase string, c *Candidate, o *Observation) {
		if phase == PhasePreflight {
			o.Worlds = []string{"arena-ep-leftover"}
		}
	}}
	r := &fakeRunner{probe: probe, hold: time.Millisecond}
	c := controller(t, probe, r)
	if _, err := c.Run(context.Background(), plan(2)); !errors.Is(err, ErrStopped) || len(r.ran) != 0 {
		t.Fatalf("err=%v ran=%v", err, r.ran)
	}
}

func TestControllerRefusesUnsafePlans(t *testing.T) {
	probe := &fakeProbe{}
	r := &fakeRunner{probe: probe, hold: time.Millisecond}
	c := controller(t, probe, r)
	dup := plan(2)
	dup.Candidates[1].EpisodeID = dup.Candidates[0].EpisodeID
	for name, p := range map[string]RunPlan{"empty": {Schema: RunPlanSchema}, "schema": {Schema: "x", Candidates: plan(1).Candidates}, "duplicate episode": dup} {
		if _, err := c.Run(context.Background(), p); err == nil {
			t.Fatalf("%s plan accepted", name)
		}
	}
	c.Limits.MaxConcurrentWorlds = 2
	if _, err := c.Run(context.Background(), plan(1)); err == nil {
		t.Fatal("two concurrent worlds accepted")
	}
	if len(r.ran) != 0 {
		t.Fatal("an episode ran")
	}
}
