package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/downstream"
	"github.com/psekashyap/odys/arena/internal/intervention"
)

// routeSpy records the passive routed-call hook as well as the downstream one.
type routeSpy struct {
	observerSpy
	routes []string
}

func (o *routeSpy) Route(slot string, target int, failed bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	s := fmt.Sprintf("%s/%d", slot, target)
	if failed {
		s += ":failed"
	}
	o.routes = append(o.routes, s)
}

var _ RouteObserver = (*intervention.Registry)(nil)

// TestRoutedCallsReachThePassiveObserverPerTargetIndex: a routed call is
// handed to the registry with its routing slot and the index of the target it
// was routed to, so the failure of one routed-to service is attributable to
// that service alone (F01 ep-8f2a8ab6a329a4bcdfb5: the front door's routed
// call to the crashed service failed while no call slot saw the outage). The
// routed call itself is unchanged.
func TestRoutedCallsReachThePassiveObserverPerTargetIndex(t *testing.T) {
	cfg := serverTestConfig()
	cfg.Service.Role = "front_door"
	cfg.Endpoints[0].Calls = nil
	cfg.Endpoints[0].Routing = config.RoutingConfig{Policy: "round_robin", Targets: []string{"svc-016", "svc-001"}}
	spy := &routeSpy{}
	var routed []string
	srv, err := New(cfg, config.NewSampler(1), Dependencies{
		Intervention: spy,
		Work:         noWork,
		Downstream: downstreamFunc(func(_ context.Context, planned []downstream.PlannedCall) downstream.BatchResult {
			out := downstream.BatchResult{}
			for _, p := range planned {
				routed = append(routed, p.Config.Target)
				o := downstream.OutcomeOK
				if p.Config.Target == "svc-001" { // the crashed service: no Ready endpoint
					o = downstream.OutcomeError
				}
				out.Results = append(out.Results, downstream.Result{Slot: p.Slot, Required: true, Outcome: o, Attempts: 1})
			}

			return out
		}),
		MetricsHandler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}),
	})
	if err != nil {
		t.Fatal(err)
	}
	codes := []int{}
	for i := 0; i < 4; i++ {
		code, _ := timedGet(srv, "/work")
		codes = append(codes, code)
	}

	spy.mu.Lock()
	defer spy.mu.Unlock()
	if got := strings.Join(spy.routes, ","); got != "r0/0,r0/1:failed,r0/0,r0/1:failed" {
		t.Fatalf("route observer saw %v (routed to %v)", spy.routes, routed)
	}
	if fmt.Sprint(codes) != fmt.Sprint([]int{http.StatusOK, http.StatusBadGateway, http.StatusOK, http.StatusBadGateway}) {
		t.Fatalf("the routed requests changed: %v", codes)
	}
}
