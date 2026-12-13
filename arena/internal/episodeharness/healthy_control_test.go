package episodeharness_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The three healthy controls (healthy_control.go): E1 under the world's own
// load-profile plan, versions 15 (nothing), 16 (a harmless rollout) and 17 (a
// front-door traffic surge), with zero faults.

// ctlEnv is the fake environment with a recording healthy-control actuator.
type ctlEnv struct {
	*harnesstest.Environment
	mu    sync.Mutex
	calls []string
	at    []time.Time
	fail  map[string]error
}

func (e *ctlEnv) record(call string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
	e.at = append(e.at, e.Environment.Clock.Now())

	return e.fail[call]
}

func (e *ctlEnv) HarmlessRollout(_ context.Context, service, value string) (healthycontrol.RolloutEvidence, error) {
	err := e.record("ROLLOUT " + service + " " + value)

	return healthycontrol.RolloutEvidence{Service: service, Annotation: healthycontrol.RolloutAnnotation, Value: value, Replicas: 1,
		ReadyPods: 1, PodsBefore: []string{service + "-a"}, PodsAfter: []string{service + "-b"}}, err
}

func (e *ctlEnv) ScaleTraffic(_ context.Context, replicas int) (healthycontrol.ScaleEvidence, error) {
	err := e.record("SCALE " + string(rune('0'+replicas)))

	return healthycontrol.ScaleEvidence{Deployment: healthycontrol.TrafficDeployment, To: replicas, ReadyPods: replicas}, err
}

func lowPlan(t *testing.T) trafficprofile.Profile {
	t.Helper()
	req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 2000)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := req.TrafficProfile()
	if err != nil {
		t.Fatal(err)
	}

	return plan
}

func control(t *testing.T, kind healthycontrol.Kind, service string) episodeharness.Scenario {
	t.Helper()
	sc, err := episodeharness.NewFactoryHealthyControl(kind, lowPlan(t), service)

	return mustScenario(t, sc, err)
}

func TestHealthyControlScenarioShapes(t *testing.T) {
	for _, tc := range []struct {
		kind    healthycontrol.Kind
		service string
		version int
	}{
		{healthycontrol.KindNone, "", episodeharness.FactoryHealthyVersion},
		{healthycontrol.KindHarmlessRollout, "svc-001", episodeharness.FactoryHarmlessDeployVersion},
		{healthycontrol.KindTrafficSurge, "", episodeharness.FactoryTrafficSurgeVersion},
	} {
		sc := control(t, tc.kind, tc.service)
		if sc.ID != episodeharness.E1 || sc.Version != tc.version || len(sc.Plan.Faults) != 0 || len(sc.Faults) != 0 ||
			sc.Plan.Arm != episode.ArmHealthy || sc.Plan.ObservationWindow != episodeharness.ObservationWindow {
			t.Fatalf("%s: %+v", tc.kind, sc)
		}
		if !sc.DrivesWorldLoadProfile() {
			t.Fatalf("%s: a control runs its world's own load-profile plan", tc.kind)
		}
		if sc.Expectation().Validity != episode.Valid {
			t.Fatalf("%s: expectation %+v", tc.kind, sc.Expectation())
		}
		b, err := sc.Canonical()
		if err != nil || !strings.Contains(string(b), `"control":{"kind":"`+string(tc.kind)) {
			t.Fatalf("%s: canonical %s %v", tc.kind, b, err)
		}
	}
	// No existing scenario carries a control (its canonical bytes are unchanged).
	if b, _ := e1(t).Canonical(); strings.Contains(string(b), `"control"`) {
		t.Fatalf("E1 changed: %s", b)
	}
	// The three are distinct scenarios.
	seen := map[string]bool{}
	for _, k := range []healthycontrol.Kind{healthycontrol.KindNone, healthycontrol.KindHarmlessRollout, healthycontrol.KindTrafficSurge} {
		d, _ := control(t, k, map[bool]string{true: "svc-001"}[k == healthycontrol.KindHarmlessRollout]).Digest()
		if seen[d] {
			t.Fatalf("digest collision %s", d)
		}
		seen[d] = true
	}
}

func TestHealthyControlRefusals(t *testing.T) {
	plan := lowPlan(t)
	for name, f := range map[string]func() error{
		"rollout without a service": func() error {
			_, err := episodeharness.NewFactoryHealthyControl(healthycontrol.KindHarmlessRollout, plan, "")
			return err
		},
		"surge with a service": func() error {
			_, err := episodeharness.NewFactoryHealthyControl(healthycontrol.KindTrafficSurge, plan, "svc-001")
			return err
		},
		"the 10 rps tier": func() error {
			_, err := episodeharness.NewFactoryHealthyControl(healthycontrol.KindNone, episodeharness.Traffic, "")
			return err
		},
		"unknown kind": func() error {
			_, err := episodeharness.NewFactoryHealthyControl("CHAOS", plan, "")
			return err
		},
		"a surge above the ingress ceiling": func() error {
			req, err := worldgen.DeriveLoadProfile(worldgen.LoadProfileHealthyLow, 8000) // 2 rps, 4 rps at 2x
			if err != nil {
				return nil
			}
			p, _ := req.TrafficProfile()
			_, err = episodeharness.NewFactoryHealthyControl(healthycontrol.KindTrafficSurge, p, "")
			return err
		},
	} {
		if err := f(); !errors.Is(err, episodeharness.ErrInvalidScenario) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A control action on another version, or a control version without one.
	sc := control(t, healthycontrol.KindNone, "")
	sc.Control = nil
	if err := sc.Validate(); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("a control version without its action: %v", err)
	}
	e := e1(t)
	e.Control = &healthycontrol.Spec{Kind: healthycontrol.KindNone}
	if err := e.Validate(); !errors.Is(err, episodeharness.ErrInvalidScenario) {
		t.Fatalf("an E1 v12 with a control action: %v", err)
	}
}

func (r *rig) runControl(env *ctlEnv, sc episodeharness.Scenario, id string) (episodeharness.Result, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := r.runner()
	run.Env = env

	return run.Run(ctx, sc, episodeharness.RunInput{EpisodeID: id, EpisodeSeed: episodeSeed})
}

func TestHealthyControlsRunAsValidZeroFaultEpisodes(t *testing.T) {
	for _, tc := range []struct {
		kind    healthycontrol.Kind
		service string
		calls   []string
		offsets []time.Duration
	}{
		{healthycontrol.KindNone, "", nil, nil},
		{healthycontrol.KindHarmlessRollout, "svc-001", []string{"ROLLOUT svc-001 ep-ctl"},
			[]time.Duration{episodeharness.ControlOffset}},
		{healthycontrol.KindTrafficSurge, "", []string{"SCALE 2", "SCALE 1"},
			[]time.Duration{episodeharness.ControlOffset, episodeharness.ControlOffset + episodeharness.SurgeDuration}},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := newRig(t)
			env := &ctlEnv{Environment: r.env}
			sc := control(t, tc.kind, tc.service)
			res, err := r.runControl(env, sc, "ep-ctl")
			archived(t, r, sc, res, err)
			if len(res.Faults) != 0 || len(res.Phases.Faults) != 0 {
				t.Fatalf("a control has no fault: %+v", res.Faults)
			}
			if res.Verdict.Validity != episode.Valid {
				t.Fatalf("verdict %+v", res.Verdict)
			}
			if strings.Join(env.calls, "|") != strings.Join(tc.calls, "|") {
				t.Fatalf("actions %v, want %v", env.calls, tc.calls)
			}
			for i, at := range env.at {
				if got := at.Sub(res.Window.Start); got < tc.offsets[i] || got > tc.offsets[i]+time.Second {
					t.Fatalf("action %s at +%s, want +%s", env.calls[i], got, tc.offsets[i])
				}
			}
			c := res.Control
			if c == nil || c.Kind != tc.kind || c.Status != healthycontrol.StatusCompleted || len(c.Steps) != len(tc.calls) {
				t.Fatalf("control record %+v", c)
			}
			if tc.kind == healthycontrol.KindTrafficSurge && c.Multiplier != healthycontrol.SurgeReplicas {
				t.Fatalf("surge multiplier %d", c.Multiplier)
			}
			if _, err := json.Marshal(c); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHealthyControlActionFailureFailsTheEpisode(t *testing.T) {
	for _, tc := range []struct {
		kind    healthycontrol.Kind
		service string
		fail    string
		steps   int
	}{
		{healthycontrol.KindHarmlessRollout, "svc-001", "ROLLOUT svc-001 ep-ctl-fail", 1},
		// A failed raise still lowers the surge at its planned end.
		{healthycontrol.KindTrafficSurge, "", "SCALE 2", 2},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			r := newRig(t)
			env := &ctlEnv{Environment: r.env, fail: map[string]error{tc.fail: errors.New("fake: rollout stalled")}}
			res, err := r.runControl(env, control(t, tc.kind, tc.service), "ep-ctl-fail")
			if err == nil || res.State != episode.EpisodeFailed || res.Finalized() {
				t.Fatalf("err=%v state=%s finalized=%v", err, res.State, res.Finalized())
			}
			if c := res.Control; c == nil || c.Status != healthycontrol.StatusFailed || len(c.Steps) != tc.steps ||
				c.Steps[0].Status != healthycontrol.StatusFailed {
				t.Fatalf("control record %+v", res.Control)
			}
		})
	}
}

func TestHealthyControlNeedsAnActuator(t *testing.T) {
	r := newRig(t)
	_, err := r.run(control(t, healthycontrol.KindHarmlessRollout, "svc-001"), "ep-ctl-noact")
	if !errors.Is(err, episodeharness.ErrRunner) || len(r.env.Calls()) != 0 {
		t.Fatalf("err=%v calls=%v", err, r.env.Calls())
	}
	// The plain healthy control needs none.
	res, err := r.run(control(t, healthycontrol.KindNone, ""), "ep-ctl-plain")
	archived(t, r, control(t, healthycontrol.KindNone, ""), res, err)
}
