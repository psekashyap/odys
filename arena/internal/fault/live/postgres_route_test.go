package live

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// PostgreSQL route v2: with ForwardPostgres set the episode F4 attach dials the
// loopback port-forward of the datastore Service in the episode namespace,
// never the ClusterIP, and the forward is released with the resolver.
func TestNFEpisodePGRouteV2UsesThePortForward(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)
	var forwarded []string
	released := 0
	w.r.deps.ForwardPostgres = func(_ context.Context, ns, ds string) (string, func(), error) {
		forwarded = append(forwarded, ns+"/"+ds)

		return "postgres://arena:arena@127.0.0.1:43210/arena?sslmode=disable", func() { released++ }, nil
	}
	act := w.actuator(t, actuator.ActuatorPostgresLock)
	h := w.prepare(t, act, actuator.ActuatorPostgresLock, "ep/orders-db", f4Params)
	if st, err := act.Inject(context.Background(), h); err != nil || st != episode.ActuationApplied {
		t.Fatalf("inject: %s %v", st, err)
	}
	if len(forwarded) != 1 || forwarded[0] != epNS+"/"+f4Datastore {
		t.Fatalf("forwarded %v", forwarded)
	}
	if len(w.dsns) != 1 || !strings.Contains(w.dsns[0], "@127.0.0.1:43210/") || strings.Contains(w.dsns[0], f4IP) {
		t.Fatalf("attach dsns %v", w.dsns)
	}
	if err := w.r.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if released != 1 {
		t.Fatalf("forward released %d times", released)
	}
}

// A failing forward fails the binding closed (nothing held).
func TestNFEpisodePGRouteV2ForwardFailureIsUnreachable(t *testing.T) {
	t.Parallel()
	w := newF4World(t, true)
	w.r.deps.ForwardPostgres = func(context.Context, string, string) (string, func(), error) {
		return "", nil, errors.New("port-forward did not start")
	}
	if _, err := w.r.Resolve(context.Background(), "ep/orders-db"); err == nil || !strings.Contains(err.Error(), "UNREACHABLE") {
		t.Fatalf("resolve without a route: %v", err)
	}
	if w.held() || len(w.dsns) != 0 {
		t.Fatalf("held %v attaches %v", w.held(), w.dsns)
	}
}

func TestNFEpisodePGRouteSelection(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == EnvEpisodePGRoute {
				return v
			}
			return "kind-x"
		}
	}
	if episodePGRoute(env("")) != nil {
		t.Fatal("unset route is not the ClusterIP route")
	}
	if episodePGRoute(env("portforward")) == nil {
		t.Fatal("portforward route missing")
	}
	f := episodePGRoute(env("hostroute"))
	if _, _, err := f(context.Background(), "ns", "ds"); err == nil {
		t.Fatal("unknown route accepted")
	}
}
