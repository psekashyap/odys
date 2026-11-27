package episodeharness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// World is what materialization binds before the truth is sealed: the world
// seed and identity and the private per-service slot -> target mapping. It
// goes into EvaluatorTruth only.
type World struct {
	Seed     int64
	Identity evaluator.WorldIdentity
	// Namespace and MaterializedBundleSHA256 are operational ownership
	// inputs. They bind fault journal records to the exact deployed world;
	// neither is exposed to the Brain.
	Namespace                string
	MaterializedBundleSHA256 string
	Slots                    map[string]config.SlotGroundTruth
	// ContentionReachable is, per PostgreSQL datastore, whether the world's
	// own admitted traffic statically reaches an ordinary update of its
	// contention row. It is eligibility only, never a rate; it binds the
	// provider seam only, is not sealed into the truth and is never
	// Brain-visible.
	ContentionReachable map[string]bool
	// DatastoreAddresses are the cluster IPs of the world's PostgreSQL
	// datastores, read after materialization. Provider binding only.
	DatastoreAddresses map[string]string
}

// OperationalOwnerID returns a stable opaque identity for the exact
// materialized world and namespace that owns fault mutations.
func (w World) OperationalOwnerID() (string, error) {
	parts := []string{
		w.Namespace,
		w.Identity.WorldBundleSHA256,
		w.Identity.WorldTruthSHA256,
		w.MaterializedBundleSHA256,
		w.Identity.GeneratorSHA,
	}
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			return "", fmt.Errorf("episodeharness: incomplete operational world identity")
		}
	}

	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte{byte(len(part) >> 24), byte(len(part) >> 16), byte(len(part) >> 8), byte(len(part))})
		_, _ = h.Write([]byte(part))
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// Environment is the provisional environment one episode runs in. The
// runner calls each stage once, in episode order, and advances the CP1
// episode state only after the stage succeeds:
//
//	Materialize      CREATED    -> MATERIALIZED
//	Deploy           DEPLOYING  -> READY (returns once workloads are ready)
//	Warm             WARMING
//	CaptureBaseline  WARMING    -> BASELINE_CAPTURED
//	DriveTraffic     OBSERVING, across exactly the observation window
//	Collect          RECOVERY_OBSERVING, after the window closed
//	Destroy          RunEnvelope DESTROYING, after the episode is ARCHIVED
//
// Resolver is the provider seam the fault controller injects through; it
// must be the same resolver the registered actuators were built with.
//
// Collect returns raw collector material. It never reaches the archive's
// Brain entry directly: the runner projects it with brainview.Build, the
// constructive allowlist, and the raw Kubernetes plane is never archived.
type Environment interface {
	Materialize(ctx context.Context) (World, error)
	Deploy(ctx context.Context) error
	Warm(ctx context.Context, traffic trafficprofile.Profile) error
	// CaptureBaseline proves the planes the scenario requires answer before
	// OBSERVING opens. It is given the scenario's own policy, so a baseline
	// whose required planes are dead ends the episode here instead of
	// wasting the whole observation window (DB5-013).
	CaptureBaseline(ctx context.Context, policy TelemetryPolicy) error
	Resolver() provider.Resolver
	DriveTraffic(ctx context.Context, traffic trafficprofile.Profile, window fault.ObservationWindow) error
	Collect(ctx context.Context, window brainview.Window) (brainview.Input, error)
	Destroy(ctx context.Context) error
}

// TrafficRealization is what one episode's world was asked to drive and
// what it actually drove, kept apart. Nothing here is Brain-visible: the
// Brain sees traffic only through the world's own telemetry.
type TrafficRealization struct {
	// PlannedRPS is the plan's steady arrival rate.
	PlannedRPS int
	// EffectiveRPS is what the world's generator is configured to drive,
	// after the world's own capacity clamped the planned rate.
	EffectiveRPS int
	// PlannedMilliRPS / EffectiveMilliRPS are the same rates exactly; a
	// fractional load-profile episode has only these.
	PlannedMilliRPS   int64
	EffectiveMilliRPS int64
	// Profile is the arrival shape the generator runs.
	Profile string
	// ObservedBaselineRPS is the arrival rate the world's own entry-service
	// counters showed across the baseline window.
	ObservedBaselineRPS float64
	// WorldRequestedRPS and WorldProfile are the generated world's own
	// traffic, which an episode replaces with its plan's.
	WorldRequestedRPS int
	WorldProfile      string
	// LimitingQueue and LimitingService name the async consumer whose
	// capacity bounded the rate, empty when nothing did.
	LimitingQueue   string
	LimitingService string
	Reason          string
	// TargetedStreams are the V2 targeted-load streams the world drives in
	// addition to its entry traffic (none for every world without them).
	TargetedStreams []worldgen.TargetedStream
}

// TrafficReporter is an Environment that can report the traffic its world
// drives. The runner records it on the Result for the operator; an
// environment that cannot report it simply does not.
type TrafficReporter interface {
	Traffic() TrafficRealization
}

// Clock is the time source of a run. The same clock must back the
// registered actuators and the provider seam.
type Clock interface {
	Now() time.Time
	// SleepUntil blocks until t or until ctx is done.
	SleepUntil(ctx context.Context, t time.Time) error
}

// WallClock is the real clock.
type WallClock struct{}

func (WallClock) Now() time.Time { return time.Now() }

func (WallClock) SleepUntil(ctx context.Context, t time.Time) error {
	d := time.Until(t)
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
