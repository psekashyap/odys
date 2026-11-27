//go:build qualification

package actuator_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
)

// Live exact-ID qualification entry points (Gate A, run by the user after CP8):
//
//	ARENA_QUALIFY_TARGETS=/path/targets.json ARENA_QUALIFY_KUBE_CONTEXT=kind-arena \
//	  go test -tags qualification -run TestLiveQualifyF1 ./internal/fault/actuator
//
// Each test builds the real live.Resolver (shared kubectl adapter, arena-node
// runtime control through kubectl exec, the existing pgx backend) and runs the
// exact-ID harness through Registry.ResolveForQualification. A test skips only
// when the operator supplied no configuration; a supplied-but-broken
// configuration, or any failed step, fails. A passing run never changes a
// registered state: promotion to QUALIFIED is the user's decision.
func liveRun(t *testing.T, id string) {
	t.Helper()

	r, err := live.NewResolverFromEnv(os.Getenv)
	if errors.Is(err, live.ErrNotConfigured) {
		t.Skipf("live configuration not supplied (%v)", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	rep, err := live.RunQualification(ctx, id, r)
	for _, s := range rep.Steps {
		t.Logf("%s: %s", s.Name, s.Status)
	}
	if err != nil || !rep.Passed {
		t.Fatalf("%s: %v", id, err)
	}
}

func TestLiveQualifyF1(t *testing.T) { liveRun(t, actuator.ActuatorPodCrash) }
func TestLiveQualifyF2(t *testing.T) { liveRun(t, actuator.ActuatorServiceLatency) }
func TestLiveQualifyF3(t *testing.T) { liveRun(t, actuator.ActuatorErrorRate) }
func TestLiveQualifyF4(t *testing.T) { liveRun(t, actuator.ActuatorPostgresLock) }
func TestLiveQualifyF5(t *testing.T) { liveRun(t, actuator.ActuatorRedisLatency) }
func TestLiveQualifyF6(t *testing.T) { liveRun(t, actuator.ActuatorBadDeploy) }
