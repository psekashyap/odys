package evalplane

import "github.com/psekashyap/odys/apps/odys-mission-control/internal/science"

// WorldOf projects a verified materialized world to the declared-world DTO.
func WorldOf(m science.MaterializedWorld) World {
	s := m.Spec
	w := World{WorldID: "world-" + m.WorldBundleSHA256[:12], Regime: s.Regime, Services: []WService{},
		Datastores: []WResource{}, Queues: []WQueue{}, Bindings: []Binding{}, SlotMap: []SlotRef{}}
	for _, sv := range s.Services {
		w.Services = append(w.Services, WService{Name: sv.Name, Role: sv.Role, Layer: sv.Layer})
		for _, c := range sv.Slots.Calls {
			w.SlotMap = append(w.SlotMap, SlotRef{Service: sv.Name, Slot: c.Slot, Target: Ref{Kind: "actor", Name: c.Target}})
		}
		for _, r := range sv.Slots.Routes {
			for _, t := range r.Targets {
				w.SlotMap = append(w.SlotMap, SlotRef{Service: sv.Name, Slot: r.Slot, Target: Ref{Kind: "actor", Name: t}})
			}
		}
		for _, q := range sv.Slots.Queues {
			w.SlotMap = append(w.SlotMap, SlotRef{Service: sv.Name, Slot: q.Slot, Target: Ref{Kind: "logical_resource", Name: q.Target}})
		}
		for _, d := range sv.Slots.Datastores {
			w.SlotMap = append(w.SlotMap, SlotRef{Service: sv.Name, Slot: d.Slot, Target: Ref{Kind: "resource", Name: d.Target}})
		}
	}
	for _, d := range s.Datastores {
		w.Datastores = append(w.Datastores, WResource{Name: d.Name, Kind: d.Kind})
	}
	for _, q := range s.Queues {
		w.Queues = append(w.Queues, WQueue{Name: q.Name, Producer: q.Producer, Consumer: q.Consumer})
	}
	for _, b := range s.Bindings {
		w.Bindings = append(w.Bindings, Binding{Kind: b.Kind, Source: Ref{Kind: b.Source.Kind, Name: b.Source.Name},
			Target: Ref{Kind: b.Target.Kind, Name: b.Target.Name}})
	}

	return w
}
