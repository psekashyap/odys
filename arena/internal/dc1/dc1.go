// Package dc1 holds the DC-1 compound constants and the dependency proof of
// the one pre-registered dependent compound scenario S-DEPENDENT-COMPOUND/DC-1
// (proposal document sha256 a720b41e..., not in this repository):
// A = F-SERVICE-LATENCY on a caller X, B = F-POD-CRASH on X's direct
// synchronous callee Y. It is a leaf (it imports config only) so that both
// the harness (episodeharness) and the selector (factory/production) use the
// one proof without an import cycle. It is DC-1 specific by construction:
// there is no general N-fault model here.
package dc1

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

// DC-1 identities and the pinned schedule, timing and rules.
const (
	// ScenarioVersion is the harness scenario version of DC-1
	// (episodeharness.FactoryCompoundVersion).
	ScenarioVersion = 6
	// TopologyRule names the pair rule ProveDependent proves.
	// V2 adds the required clause (q01c design notes, not in this repository):
	// some endpoint of X makes a required synchronous call on
	// an X->Y edge slot.
	TopologyRule = "DOWN1_REQUIRED_SYNC_CALLEE_NO_QUEUE_CONSUMER_ACYCLIC_V2"
	// DrainRule is the O2 deferred drain (Q2).
	DrainRule = "DEFERRED_DRAIN_O2_V1"
	// MemberRule is the F01 member semantics.
	MemberRule = "C13_ADAPTIVE_EFFECT_MEMBER_V1"
	// MemberA / MemberB are the DC-1 actuators, in schedule order
	// (fault/actuator ActuatorServiceLatency, ActuatorPodCrash).
	MemberA = "F-SERVICE-LATENCY"
	MemberB = "F-POD-CRASH"

	// Schedule (before the onset shift): A at 2m, B at 4m, each 4m; the
	// v6 onset rule leaves exactly the 60 s shift.
	AOffset    = 2 * time.Minute
	BOffset    = 4 * time.Minute
	TTL        = 4 * time.Minute
	OnsetShift = time.Minute
	// Timing.
	ObservationWindow   = 17 * time.Minute
	RecoveryObservation = time.Minute
	RecoveryGrace       = 5 * time.Minute
	PollInterval        = 2 * time.Second
	// Read windows: B_EFFECT is [a_B, a_B + BEffectRead), POST starts
	// PostReadOffset after the last removal (q01c INTERFACE.md 4).
	BEffectRead    = 60 * time.Second
	PostReadOffset = 20 * time.Second
)

// Required-call bases of a DependentProof.
const (
	RequiredBasisConfig    = "WORLD_CONFIG"
	RequiredBasisSlotTruth = "SLOT_TRUTH_ONLY"
)

// RequiredCallSlots is, per service config, every call slot cN some
// endpoint makes as a required synchronous call (kind "sync", required).
func RequiredCallSlots(cfgs []config.Config) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, c := range cfgs {
		a := config.AssignSlots(c)
		m := map[string]bool{}
		for ei, ep := range c.Endpoints {
			for ci, call := range ep.Calls {
				if slot, ok := a.CallSlot(ei, ci); ok && call.Kind == "sync" && call.Required {
					m[slot] = true
				}
			}
		}
		out[c.Service.Name] = m
	}

	return out
}

// ErrUnproven reports a DC-1 pair a world's own dependency graph does not
// prove.
var ErrUnproven = errors.New("compound dependence is not proven by the world's dependency graph")

// CallerSlot is one (caller service, call slot) whose target is a service.
type CallerSlot struct {
	Service string `json:"service"`
	Slot    string `json:"slot"`
}

// DependentProof is the sealed result of ProveDependent: the DC-1 pair and
// the observation points the compound contract reads. Evaluator material
// only: never Brain-visible.
type DependentProof struct {
	Rule string `json:"rule"`
	// CallerX / CalleeY are A's and B's target services.
	CallerX string `json:"caller_x"`
	CalleeY string `json:"callee_y"`
	// EdgeSlots are X's synchronous call slots whose target is Y.
	EdgeSlots []string `json:"edge_slots"`
	// XCallers / YCallers are every (caller, call slot) targeting X / Y.
	XCallers []CallerSlot `json:"x_callers"`
	YCallers []CallerSlot `json:"y_callers"`
	// EntryServices are the world's entry services (front doors): its
	// declared entry services when the caller has them (EntryBasis
	// WORLD_DECLARED: production selection and admission, from world.json
	// entry_services), else the services no in-world synchronous call or
	// route reaches and that consume no queue (STRUCTURAL: the run-time
	// proof over the slot truth alone). Both kinds are refused as members.
	EntryServices []string `json:"entry_services"`
	EntryBasis    string   `json:"entry_basis"`
	// RequiredEdgeSlots are X's edge slots whose call is a required
	// synchronous call (config kind sync, required true) on some endpoint
	// of X; RequiredBasis says whether the world's configs were read
	// (WORLD_CONFIG: selection and admission) or not (SLOT_TRUTH_ONLY: the
	// run-time proof, whose world carries the slot truth only; the clause is
	// then proven by the selector and arena-gate's admission before deploy).
	RequiredEdgeSlots []string `json:"required_edge_slots"`
	RequiredBasis     string   `json:"required_basis"`
}

// Entry-service bases of a DependentProof.
const (
	EntryBasisDeclared   = "WORLD_DECLARED"
	EntryBasisStructural = "STRUCTURAL"
)

// ProveDependent proves, from a world's private slot ground truth, the DC-1
// topology rule (TopologyRule) for caller x and callee y. It is
// the structural inverse of proveIndependent and refuses only:
//
//   - x and y are two different mapped services, neither an entry service;
//   - x has at least one synchronous call slot cN whose target is the
//     service y (an async publish names a queue; a routing target is not a
//     call slot, and the F01 effect is observed on call slots only);
//   - x has at least one in-world synchronous caller (an observation point);
//   - y consumes no world queue (KCR-1 is out of scope);
//   - y's downstream closure (the proveIndependent graph: callees, routed
//     targets, datastores, published queues, queue consumers) does not
//     contain x: no cycle.
//
// declared, when non-nil, is the world's declared entry-service list
// (recorded as EntryServices, WORLD_DECLARED); a structural entry service is
// refused as a member either way. Anything the graph cannot resolve is
// unproven.
//
// required, when non-nil, maps service -> call slot -> whether some endpoint
// of the service makes that call as a required synchronous call (the
// world's configs, RequiredCallSlots); X->Y must then be required on at
// least one edge slot.
func ProveDependent(slots map[string]config.SlotGroundTruth, x, y string, declared []string, required map[string]map[string]bool) (DependentProof, error) {
	bad := func(format string, args ...any) (DependentProof, error) {
		return DependentProof{}, fmt.Errorf("%w: %s", ErrUnproven, fmt.Sprintf(format, args...))
	}
	if len(slots) == 0 {
		return bad("the world carries no dependency graph")
	}
	_, okx := slots[x]
	sy, oky := slots[y]
	if !okx || !oky || x == y {
		return bad("caller %q and callee %q must be two different mapped services", x, y)
	}
	p := DependentProof{Rule: TopologyRule, CallerX: x, CalleeY: y, EdgeSlots: []string{}, XCallers: []CallerSlot{}, YCallers: []CallerSlot{}}
	inbound := map[string]bool{}
	services := make([]string, 0, len(slots))
	for svc := range slots {
		services = append(services, svc)
	}
	sort.Strings(services)
	for _, svc := range services {
		s := slots[svc]
		for _, slot := range sortedKeys(s.Calls) {
			target := s.Calls[slot]
			if strings.HasPrefix(target, "queue:") || !strings.HasPrefix(slot, "c") {
				continue
			}
			inbound[target] = true
			if target == x {
				p.XCallers = append(p.XCallers, CallerSlot{Service: svc, Slot: slot})
			}
			if target == y {
				p.YCallers = append(p.YCallers, CallerSlot{Service: svc, Slot: slot})
				if svc == x {
					p.EdgeSlots = append(p.EdgeSlots, slot)
				}
			}
		}
		for _, route := range sortedKeys(s.Routes) {
			for _, target := range s.Routes[route] {
				inbound[target] = true
			}
		}
	}
	consumes := func(s config.SlotGroundTruth) bool {
		published := map[string]bool{}
		for _, target := range s.Calls {
			if q, ok := strings.CutPrefix(target, "queue:"); ok {
				published[q] = true
			}
		}
		for _, q := range s.Queues {
			if !published[q] {
				return true
			}
		}

		return false
	}
	var structural []string
	for _, svc := range services {
		if !inbound[svc] && !consumes(slots[svc]) {
			structural = append(structural, svc)
		}
	}
	p.EntryServices, p.EntryBasis = append([]string{}, structural...), EntryBasisStructural
	if declared != nil {
		p.EntryServices, p.EntryBasis = append([]string{}, declared...), EntryBasisDeclared
		sort.Strings(p.EntryServices)
	}
	for _, e := range append(append([]string(nil), structural...), p.EntryServices...) {
		if e == x || e == y {
			return bad("%s is an entry service of the world", e)
		}
	}
	p.RequiredEdgeSlots, p.RequiredBasis = []string{}, RequiredBasisSlotTruth
	if required != nil {
		p.RequiredBasis = RequiredBasisConfig
		for _, s := range p.EdgeSlots {
			if required[x][s] {
				p.RequiredEdgeSlots = append(p.RequiredEdgeSlots, s)
			}
		}
		if len(p.EdgeSlots) > 0 && len(p.RequiredEdgeSlots) == 0 {
			return bad("no endpoint of %s makes a required synchronous call to %s", x, y)
		}
	}
	if len(p.EdgeSlots) == 0 {
		return bad("%s has no synchronous call slot to %s (DOWN1)", x, y)
	}
	if len(p.XCallers) == 0 {
		return bad("%s has no in-world synchronous caller", x)
	}
	if consumes(sy) {
		return bad("%s consumes a world queue", y)
	}
	if downstream(slots, y)["service:"+x] {
		return bad("%s is downstream of %s (cycle)", x, y)
	}

	return p, nil
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

// downstream is every node reachable from service y in the world's
// downstream graph, y included: the proveIndependent graph
// (episodeharness independence.go: a service reaches its callees, routed
// targets, datastores and the queues it publishes to; a queue reaches its
// consumers), as node names "service:<s>", "datastore:<d>", "queue:<q>". A
// test pins it to the harness graph.
func downstream(slots map[string]config.SlotGroundTruth, y string) map[string]bool {
	g := map[string][]string{}
	edge := func(from, to string) { g[from] = append(g[from], to) }
	for svc, s := range slots {
		from := "service:" + svc
		published := map[string]bool{}
		for _, target := range s.Calls {
			if q, ok := strings.CutPrefix(target, "queue:"); ok {
				edge(from, "queue:"+q)
				published[q] = true
			} else {
				edge(from, "service:"+target)
			}
		}
		for _, targets := range s.Routes {
			for _, target := range targets {
				edge(from, "service:"+target)
			}
		}
		for _, ds := range s.Datastores {
			edge(from, "datastore:"+ds)
		}
		for _, q := range s.Queues {
			if published[q] {
				edge(from, "queue:"+q)
			} else {
				edge("queue:"+q, from)
			}
		}
	}
	seen := map[string]bool{}
	stack := []string{"service:" + y}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[n] {
			continue
		}
		seen[n] = true
		stack = append(stack, g[n]...)
	}

	return seen
}

// Downstream exposes downstream for the harness graph-parity test.
func Downstream(slots map[string]config.SlotGroundTruth, y string) map[string]bool {
	return downstream(slots, y)
}
