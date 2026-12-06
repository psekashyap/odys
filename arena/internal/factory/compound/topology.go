package compound

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
)

// topology is the DC-1 dependency re-derived from the stage's sealed world.
type topology struct {
	x, y      string
	frontDoor string
	edgeSlots []string
	xCallers  []Edge
	// The sealed world's runtime model inputs (Q01C-NOCASCADE): every
	// service configuration (sorted by name), the traffic entries and the
	// async provider, exactly what worldgen.EvaluateRequestAmplification
	// reads.
	cfgs          []config.Config
	trafficEntry  []string
	asyncProvider string
}

// edges are X's call slots to Y as caller-side edges.
func (t *topology) edges() []Edge {
	out := make([]Edge, 0, len(t.edgeSlots))
	for _, s := range t.edgeSlots {
		out = append(out, Edge{t.x, s})
	}

	return out
}

type worldService struct {
	Name  string `json:"name"`
	Role  string `json:"role"`
	Slots struct {
		Calls []struct {
			Slot   string `json:"slot"`
			Target string `json:"target"`
		} `json:"calls"`
		Routes []struct {
			Slot    string   `json:"slot"`
			Targets []string `json:"targets"`
		} `json:"routes"`
	} `json:"slots"`
}

func sortEdges(es []Edge) {
	sort.Slice(es, func(i, j int) bool {
		if es[i].Service != es[j].Service {
			return es[i].Service < es[j].Service
		}
		return es[i].Slot < es[j].Slot
	})
}

// topology is Q01C-TOPOLOGY: proveDependent re-derived from the sealed world
// (world.json and every service configuration decoded with config.Load) and
// compared with the sealed compound_proof. Refused (FAIL): no X->Y
// synchronous call slot, an X->Y call that is not a required synchronous
// call in X's configuration (B's failure could not propagate through X by
// construction), Y consuming a queue, a cycle (X in Y's downstream closure),
// X or Y the front door or an entry service, X without a caller, or any
// difference from the sealed proof. An unreadable or unbound world is
// MISSING.
func (e *evaluation) topology(run string) {
	const id = "Q01C-TOPOLOGY"
	in := e.in
	X, Y := in.A.TargetService, in.B.TargetService
	matches, _ := filepath.Glob(filepath.Join(run, "world-artifacts", "worlds", "*.json"))
	if len(matches) != 1 {
		e.add(id, StatusMissing, fmt.Sprintf("%d sealed materialized worlds (need exactly one)", len(matches)), nil)
		return
	}
	var wb struct {
		EpisodeID  string            `json:"EpisodeID"`
		Namespace  string            `json:"Namespace"`
		WorldFiles map[string][]byte `json:"WorldFiles"`
	}
	if err := readJSON(matches[0], &wb); err != nil {
		e.add(id, StatusMissing, "sealed materialized world: "+err.Error(), nil)
		return
	}
	if wb.EpisodeID != in.EpisodeID || wb.Namespace != "arena-"+in.EpisodeID {
		e.add(id, StatusFail, fmt.Sprintf("the sealed world is of episode %q namespace %q, not %s", wb.EpisodeID, wb.Namespace, in.EpisodeID), nil)
		return
	}
	var world struct {
		Services      []worldService `json:"services"`
		EntryServices []string       `json:"entry_services"`
		Queues        []any          `json:"queues"`
		Traffic       struct {
			EntryServices []string `json:"entry_services"`
		} `json:"traffic"`
		AsyncTransport *struct {
			Provider string `json:"provider"`
		} `json:"async_transport"`
	}
	if err := json.Unmarshal(wb.WorldFiles["world.json"], &world); err != nil || len(world.Services) == 0 {
		e.add(id, StatusMissing, fmt.Sprintf("sealed world.json unreadable (%v)", err), nil)
		return
	}
	svc := map[string]worldService{}
	var frontDoors []string
	for _, s := range world.Services {
		svc[s.Name] = s
		if s.Role == "front_door" {
			frontDoors = append(frontDoors, s.Name)
		}
	}
	cfgs := map[string]config.Config{}
	consumers := map[string][]string{} // queue -> consuming services
	names := make([]string, 0, len(wb.WorldFiles))
	for k := range wb.WorldFiles {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !strings.HasPrefix(k, "configs/") || !strings.HasSuffix(k, ".yaml") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(wb.WorldFiles[k]))
		if err != nil {
			e.add(id, StatusMissing, fmt.Sprintf("sealed world %s: %v", k, err), nil)
			return
		}
		cfgs[cfg.Service.Name] = cfg
		for _, c := range cfg.Consumers {
			consumers[c.Queue] = append(consumers[c.Queue], cfg.Service.Name)
		}
	}
	var fails []string
	need := func(ok bool, f string, a ...any) {
		if !ok {
			fails = append(fails, fmt.Sprintf(f, a...))
		}
	}
	_, okX := svc[X]
	_, okY := svc[Y]
	cx, okCX := cfgs[X]
	cy, okCY := cfgs[Y]
	if !okX || !okY || !okCX || !okCY {
		e.add(id, StatusFail, fmt.Sprintf("X %q or Y %q is not a service of the sealed world (with its configuration)", X, Y), nil)
		return
	}
	if len(frontDoors) != 1 {
		e.add(id, StatusMissing, fmt.Sprintf("the sealed world has %d front_door services (need exactly one)", len(frontDoors)), nil)
		return
	}
	t := &topology{x: X, y: Y, frontDoor: frontDoors[0], trafficEntry: append([]string{}, world.Traffic.EntryServices...)}
	// asyncProviderOf (worldgen/request_amplification.go), restated on the
	// sealed world.json.
	switch {
	case world.AsyncTransport != nil:
		t.asyncProvider = world.AsyncTransport.Provider
	case len(world.Queues) > 0:
		t.asyncProvider = "legacy_redis_streams"
	}
	cfgNames := make([]string, 0, len(cfgs))
	for n := range cfgs {
		cfgNames = append(cfgNames, n)
	}
	sort.Strings(cfgNames)
	for _, n := range cfgNames {
		t.cfgs = append(t.cfgs, cfgs[n])
	}
	entry := append([]string{}, world.EntryServices...)
	sort.Strings(entry)
	for _, s := range []string{X, Y} {
		need(s != t.frontDoor, "%s is the front door", s)
		for _, en := range entry {
			need(s != en, "%s is an entry service", s)
		}
	}
	for _, c := range svc[X].Slots.Calls {
		if c.Target == Y {
			t.edgeSlots = append(t.edgeSlots, c.Slot)
		}
	}
	sort.Strings(t.edgeSlots)
	need(len(t.edgeSlots) > 0, "X %s has no call slot whose target is Y %s (DOWN1 requires a direct call)", X, Y)
	required := false
	for _, ep := range cx.Endpoints {
		for _, c := range ep.Calls {
			if c.Target == Y {
				need(c.Kind == "sync", "X %s calls Y %s with kind %q (DC-1 requires a synchronous call)", X, Y, c.Kind)
				required = required || (c.Kind == "sync" && c.Required)
			}
		}
	}
	need(required, "no endpoint of X %s makes a required synchronous call to Y %s: B's failure cannot propagate through X by construction", X, Y)
	need(len(cy.Consumers) == 0, "Y %s consumes a world queue (%d consumers): outside the demonstrated F01 envelope (KCR-1 excluded)", Y, len(cy.Consumers))
	// Y's downstream closure: callees, routed targets, published queues'
	// consumers (as proveIndependent's reach); X in it is a cycle.
	seen, queue := map[string]bool{Y: true}, []string{Y}
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		var next []string
		for _, c := range svc[s].Slots.Calls {
			if q, ok := strings.CutPrefix(c.Target, "queue:"); ok {
				next = append(next, consumers[q]...)
			} else {
				next = append(next, c.Target)
			}
		}
		for _, r := range svc[s].Slots.Routes {
			next = append(next, r.Targets...)
		}
		for _, n := range next {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
	}
	need(!seen[X], "X %s is in Y %s's downstream closure (a cycle)", X, Y)
	// m3 (C14 integration, contract review): X lies on a synchronous path
	// from the front door (its synchronous calls and routes, transitively),
	// so the user-facing arms observe the compound at the entry it serves.
	fdSeen, fdQueue := map[string]bool{t.frontDoor: true}, []string{t.frontDoor}
	for len(fdQueue) > 0 {
		s := fdQueue[0]
		fdQueue = fdQueue[1:]
		var next []string
		for _, c := range svc[s].Slots.Calls {
			if !strings.HasPrefix(c.Target, "queue:") {
				next = append(next, c.Target)
			}
		}
		for _, r := range svc[s].Slots.Routes {
			next = append(next, r.Targets...)
		}
		for _, n := range next {
			if !fdSeen[n] {
				fdSeen[n] = true
				fdQueue = append(fdQueue, n)
			}
		}
	}
	need(fdSeen[X], "X %s is not on a synchronous path from the front door %s (no user-facing observation of the compound)", X, t.frontDoor)
	var yCallers []Edge
	for _, s := range world.Services {
		for _, c := range s.Slots.Calls {
			switch c.Target {
			case X:
				t.xCallers = append(t.xCallers, Edge{s.Name, c.Slot})
			case Y:
				yCallers = append(yCallers, Edge{s.Name, c.Slot})
			}
		}
	}
	sortEdges(t.xCallers)
	sortEdges(yCallers)
	need(len(t.xCallers) > 0, "X %s has no in-world caller call slot (its callers are the propagation observation point)", X)
	d := in.Dependency
	same := func(name string, got, want any) {
		if !reflect.DeepEqual(got, want) {
			fails = append(fails, fmt.Sprintf("sealed compound_proof %s %v differs from the sealed world's %v", name, got, want))
		}
	}
	norm := func(es []Edge) []Edge {
		if es == nil {
			return []Edge{}
		}
		return es
	}
	normS := func(ss []string) []string {
		if ss == nil {
			return []string{}
		}
		return ss
	}
	same("rule", d.Rule, DependencyRule)
	same("caller_x", d.CallerX, X)
	same("callee_y", d.CalleeY, Y)
	same("edge_slots", normS(d.EdgeSlots), normS(t.edgeSlots))
	same("x_callers", norm(d.XCallers), norm(t.xCallers))
	same("y_callers", norm(d.YCallers), norm(yCallers))
	same("entry_services", normS(d.EntryServices), normS(entry))
	e.topo = t
	vals := map[string]float64{"x_callers": float64(len(t.xCallers)), "edge_slots": float64(len(t.edgeSlots)), "y_callers": float64(len(yCallers))}
	if len(fails) > 0 {
		e.add(id, StatusFail, strings.Join(fails, "; "), vals)
		return
	}
	e.add(id, StatusPass, fmt.Sprintf("X %s -> Y %s via %v; X's callers %v; front door %s", X, Y, t.edgeSlots, t.xCallers, t.frontDoor), vals)
}
