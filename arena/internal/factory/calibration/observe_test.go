package calibration

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"testing"

	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

type observationRunner struct {
	p           Plan
	active      bool
	unsupported bool
	wrongConfig bool
	live        map[string]map[string]string
	commands    [][]string
}

func (r *observationRunner) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	r.commands = append(r.commands, args)
	p := r.p
	var out any
	switch {
	case args[0] == "get" && args[1] == "namespace":
		out = map[string]any{"metadata": map[string]any{"uid": p.Target.Identity.NamespaceUID}}
	case args[0] == "get" && args[1] == "namespaces":
		out = map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": p.Target.Target.Namespace, "labels": map[string]string{"arena.aiops/owned": "true"}}}}}
	case args[0] == "get" && args[1] == "configmaps":
		// The live namespace holds MATERIALIZED configs (per-service
		// deploy identity), never the raw generated templates.
		live := r.live
		if live == nil {
			b, err := regenerate(p.Target.Identity)
			if err != nil {
				return kubectl.Result{}, err
			}
			if live, err = materializedLive(b, p.Target.Identity.RuntimeImage, p.Target.Target.Namespace); err != nil {
				return kubectl.Result{}, err
			}
		}
		if r.wrongConfig {
			live[p.Target.Identity.Fact.Service+"-config"] = map[string]string{"config.yaml": "wrong config"}
		}
		names := make([]string, 0, len(live))
		for name := range live {
			names = append(names, name)
		}
		sort.Strings(names)
		items := []any{}
		for _, name := range names {
			items = append(items, map[string]any{"metadata": map[string]any{"name": name}, "data": live[name]})
		}
		out = map[string]any{"items": items}
	case args[0] == "get" && args[1] == "deployment":
		out = map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]string{"app": "target"}}, "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "arena-node", "image": p.Target.Identity.RuntimeImage}}}}}}
	case args[0] == "get" && args[1] == "pods":
		out = map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"name": "target-pod", "uid": "test-pod-uid"}, "spec": map[string]any{"containers": []any{map[string]any{"name": "arena-node", "image": p.Target.Identity.RuntimeImage}}}, "status": map[string]any{"phase": "Running", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}}}}
	case args[0] == "exec":
		if r.unsupported {
			return kubectl.Result{}, fmt.Errorf("unknown action inventory")
		}
		entries := []intervention.InventoryEntry{}
		if r.active {
			entries = append(entries, intervention.InventoryEntry{Spec: intervention.Spec{Key: "unknown-prior-rung"}, Status: intervention.Status{Found: true, Active: true}})
		}
		out = intervention.Response{Inventory: &entries}
	default:
		return kubectl.Result{}, fmt.Errorf("unexpected (potential mutation) command %v", args)
	}
	raw, _ := json.Marshal(out)
	return kubectl.Result{Stdout: raw}, nil
}

func TestPrivateObserverBindsGeneratedWorldAndRefusesUnavailableInventory(t *testing.T) {
	p := planFixture(t, "SERVICE_ERROR")
	for name, runner := range map[string]*observationRunner{
		"valid": {p: p}, "active": {p: p, active: true}, "old runtime": {p: p, unsupported: true}, "wrong world config": {p: p, wrongConfig: true},
	} {
		t.Run(name, func(t *testing.T) {
			o := Observer{Kube: runner}
			state, err := o.State(context.Background(), p, 0)
			if err == nil {
				err = state.Check(p.Binding(0))
			}
			if name == "valid" && err != nil {
				t.Fatal(err)
			}
			if name != "valid" && err == nil {
				t.Fatal("invalid private observation accepted")
			}
			for _, args := range runner.commands {
				if args[0] != "get" && args[0] != "exec" {
					t.Fatal("observer mutated cluster")
				}
				if args[0] == "exec" && args[len(args)-2] != "inventory" {
					t.Fatal("observer used actuator command")
				}
			}
		})
	}
}
