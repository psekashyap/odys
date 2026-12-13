package episodestore

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fsseam"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

const testEpisodeID = "ep-cp6-0001"

// Distinctive privileged values that must never reach a Brain-safe reader.
const (
	sentinelProviderRef = "postgresql/orders-db"
	sentinelFault       = "F-REDIS-LATENCY"
)

func ctxT(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)

	return c
}

func truthInput(id string) evaluator.TruthInput {
	return evaluator.TruthInput{
		EpisodeID: id,
		Plan: episode.EpisodePlan{
			ID:                "plan-" + id,
			Arm:               episode.ArmFaulted,
			Traffic:           trafficprofile.Profile{Kind: trafficprofile.Burst, BaseRPS: 5, PeakRPS: 20, BurstDuration: 10 * time.Second, BurstPeriod: time.Minute},
			ObservationWindow: 10 * time.Minute,
			Relationship:      episode.RelationshipIndependent,
			Faults: []episode.FaultSchedule{
				{FaultID: sentinelFault, Offset: 2 * time.Minute, TTL: 2 * time.Minute, Expected: episode.ExpectedRequired},
				{FaultID: "F-PG-LOCK-CONTENTION", Offset: time.Minute, TTL: 3 * time.Minute, Expected: episode.ExpectedPermitted},
			},
		},
		Bindings: map[string]evaluator.FaultBinding{
			sentinelFault: {
				Target:       evaluator.FaultTarget{Service: "svc-cart", Slot: "d1", ProviderKind: provider.KindRedis, ProviderRef: "redis/cache-a"},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"latency_ms": 200, "jitter_ms": 5, "ttl_s": 120},
			},
			"F-PG-LOCK-CONTENTION": {
				Target:       evaluator.FaultTarget{Service: "svc-orders", Slot: "d0", ProviderKind: provider.KindPostgreSQL, ProviderRef: sentinelProviderRef},
				RecoveryMode: controlstate.TargetNativeTTL,
				Params:       map[string]int64{"hold_ms": 5000, "rows": 3},
			},
		},
		Seeds: evaluator.Seeds{World: 424242, Episode: 737373},
		World: evaluator.WorldIdentity{
			WorldBundleSHA256: strings.Repeat("a", 64),
			WorldTruthSHA256:  strings.Repeat("b", 64),
			GeneratorSHA:      "gen-0f3c",
		},
		Slots: map[string]config.SlotGroundTruth{
			"svc-orders": {Calls: map[string]string{"c0": "svc-cart"}, Datastores: map[string]string{"d0": "orders-db"}},
			"svc-cart":   {Datastores: map[string]string{"d0": "cart-db", "d1": "cache-a"}},
		},
	}
}

func sealedTruth(t *testing.T, id string) evaluator.SealedTruth {
	t.Helper()
	tr, err := evaluator.NewTruth(truthInput(id))
	if err != nil {
		t.Fatal(err)
	}
	s, err := evaluator.Seal(tr)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

func archivedEpisode(t *testing.T, id string) episode.SealedEpisode {
	t.Helper()
	sched, err := episode.NewInterventionScheduler()
	if err != nil {
		t.Fatal(err)
	}
	ep, err := episode.NewEpisode(id, sched)
	if err != nil {
		t.Fatal(err)
	}
	adv := func(states ...episode.EpisodeState) {
		for _, s := range states {
			if err := ep.Advance(s); err != nil {
				t.Fatalf("advance %s: %v", s, err)
			}
		}
	}
	adv(episode.EpisodeMaterialized, episode.EpisodeDeploying, episode.EpisodeReady, episode.EpisodeWarming,
		episode.EpisodeBaselineCaptured, episode.EpisodeTruthSealed, episode.EpisodeObserving)
	if err := ep.StartInterventions(ctxT(t), func(context.Context, *episode.FaultLifecycle) error { return nil }); err != nil {
		t.Fatal(err)
	}
	<-ep.Scheduler().RecoveryPhaseReached()
	adv(episode.EpisodeRecoveryObserving)
	<-ep.Scheduler().Done()
	adv(episode.EpisodeValidating)
	if _, err := ep.Validate(); err != nil {
		t.Fatal(err)
	}
	adv(episode.EpisodeArchiving, episode.EpisodeArchived)
	sealed, err := ep.Seal()
	if err != nil {
		t.Fatal(err)
	}

	return sealed
}

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func brainView(t *testing.T, window time.Duration) brainview.BrainView {
	t.Helper()
	v, err := brainview.Build(brainview.Input{Window: brainview.Window{Start: t0, End: t0.Add(window)}})
	if err != nil {
		t.Fatal(err)
	}

	return v
}

func fixture(t *testing.T, id string) Input {
	t.Helper()
	truth := sealedTruth(t, id)
	res := func(id string) evaluator.FaultResult {
		return evaluator.FaultResult{
			FaultID: id, Actuation: episode.ActuationApplied, Effect: episode.EffectObserved, Recovery: episode.RecoveryRecovered,
			AppliedAt: t0.Add(time.Minute), RemovedAt: t0.Add(3 * time.Minute),
		}
	}
	outcome, err := evaluator.DeriveOutcome(truth, []evaluator.FaultResult{res(sentinelFault), res("F-PG-LOCK-CONTENTION")})
	if err != nil {
		t.Fatal(err)
	}

	return Input{
		Sealed:    archivedEpisode(t, id),
		BrainView: brainView(t, 10*time.Minute),
		Truth:     truth,
		Outcome:   outcome,
		Observations: Observations{
			Logs:    []byte(`{"raw":"logs"}`),
			Traces:  []byte(`{"raw":"traces","peer":"orders-db"}`),
			Metrics: []byte(`{"raw":"metrics"}`),
		},
	}
}

func newStore(t *testing.T, hook func(fsseam.Op) error) (*LocalStore, string) {
	t.Helper()
	dir := t.TempDir()
	var fsys fsseam.FS = fsseam.OS{}
	if hook != nil {
		fsys = fsseam.Faulty{Inner: fsseam.OS{}, Hook: hook}
	}
	s, err := NewLocalStore(dir, fsys)
	if err != nil {
		t.Fatal(err)
	}

	return s, dir
}

func mustFinalize(t *testing.T, s *LocalStore, in Input) Result {
	t.Helper()
	res, err := s.Finalize(ctxT(t), in)
	if err != nil {
		t.Fatalf("Finalize: %v", err)
	}

	return res
}

func jsonIndent(dst *bytes.Buffer, src []byte) error { return json.Indent(dst, src, "", "  ") }
