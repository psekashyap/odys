package config

import (
	"fmt"
	"sort"
	"strings"
)

type CallRef struct {
	Endpoint int
	Call     int
}

// SlotAssignments are deterministic and service-local.
//
// Runtime telemetry should consume only the slot lookup methods. GroundTruth
// exposes the actual mapping for later evaluator-only serialization; this package
// does not persist it.
type SlotAssignments struct {
	callSlots      map[CallRef]string
	routingSlots   map[int]string
	queueSlots     map[string]string
	datastoreSlots map[string]string

	callTruth      map[string]string
	routeTruth     map[string][]string
	queueTruth     map[string]string
	datastoreTruth map[string]string
}

type SlotGroundTruth struct {
	Calls      map[string]string   `json:"calls"`
	Routes     map[string][]string `json:"routes"`
	Queues     map[string]string   `json:"queues"`
	Datastores map[string]string   `json:"datastores"`
}

func AssignSlots(c Config) SlotAssignments {
	s := SlotAssignments{
		callSlots:      make(map[CallRef]string),
		routingSlots:   make(map[int]string),
		queueSlots:     make(map[string]string),
		datastoreSlots: make(map[string]string),
		callTruth:      make(map[string]string),
		routeTruth:     make(map[string][]string),
		queueTruth:     make(map[string]string),
		datastoreTruth: make(map[string]string),
	}

	callN := 0
	for ei, ep := range c.Endpoints {
		for ci, call := range ep.Calls {
			slot := fmt.Sprintf("c%d", callN)
			ref := CallRef{Endpoint: ei, Call: ci}
			s.callSlots[ref] = slot
			s.callTruth[slot] = call.Target
			callN++
		}
	}

	routeN := 0
	for ei, ep := range c.Endpoints {
		if ep.Routing.Policy == "" {
			continue
		}

		slot := fmt.Sprintf("r%d", routeN)
		s.routingSlots[ei] = slot
		s.routeTruth[slot] = append(
			[]string(nil),
			ep.Routing.Targets...,
		)
		routeN++
	}

	// Queue slots are assigned by first appearance in stable configuration
	// order: async publish calls first (endpoint/call order), then consumers.
	// This gives producer-only services a queue slot without relying on map
	// iteration or exposing queue identity in telemetry.
	queueN := 0

	for _, ep := range c.Endpoints {
		for _, call := range ep.Calls {
			if call.Kind != "async_publish" {
				continue
			}

			queue := strings.TrimPrefix(call.Target, "queue:")
			if _, exists := s.queueSlots[queue]; exists {
				continue
			}

			slot := fmt.Sprintf("q%d", queueN)
			s.queueSlots[queue] = slot
			s.queueTruth[slot] = queue
			queueN++
		}
	}

	for _, consumer := range c.Consumers {
		if _, exists := s.queueSlots[consumer.Queue]; exists {
			continue
		}

		slot := fmt.Sprintf("q%d", queueN)
		s.queueSlots[consumer.Queue] = slot
		s.queueTruth[slot] = consumer.Queue
		queueN++
	}

	// Datastore resource slots are assigned by first appearance in endpoint
	// configuration order. Configured-but-unused resources are appended in
	// lexical ref order so map iteration can never affect slot assignment.
	nextDatastore := 0
	for _, ep := range c.Endpoints {
		for _, op := range ep.Datastore {
			if _, exists := s.datastoreSlots[op.Ref]; exists {
				continue
			}
			slot := fmt.Sprintf("d%d", nextDatastore)
			s.datastoreSlots[op.Ref] = slot
			s.datastoreTruth[slot] = op.Ref
			nextDatastore++
		}
	}

	remaining := make([]string, 0, len(c.Datastores))
	for ref := range c.Datastores {
		if _, assigned := s.datastoreSlots[ref]; !assigned {
			remaining = append(remaining, ref)
		}
	}
	sort.Strings(remaining)

	for _, ref := range remaining {
		slot := fmt.Sprintf("d%d", nextDatastore)
		s.datastoreSlots[ref] = slot
		s.datastoreTruth[slot] = ref
		nextDatastore++
	}

	return s
}

func (s SlotAssignments) CallSlot(endpoint, call int) (string, bool) {
	slot, ok := s.callSlots[CallRef{Endpoint: endpoint, Call: call}]
	return slot, ok
}

func (s SlotAssignments) RoutingSlot(endpoint int) (string, bool) {
	slot, ok := s.routingSlots[endpoint]
	return slot, ok
}

func (s SlotAssignments) QueueSlot(queue string) (string, bool) {
	slot, ok := s.queueSlots[queue]
	return slot, ok
}

func (s SlotAssignments) DatastoreSlot(ref string) (string, bool) {
	slot, ok := s.datastoreSlots[ref]
	return slot, ok
}

func (s SlotAssignments) GroundTruth() SlotGroundTruth {
	return SlotGroundTruth{
		Calls:      cloneMap(s.callTruth),
		Routes:     cloneSliceMap(s.routeTruth),
		Queues:     cloneMap(s.queueTruth),
		Datastores: cloneMap(s.datastoreTruth),
	}
}

func cloneSliceMap(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, values := range in {
		out[k] = append([]string(nil), values...)
	}
	return out
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
