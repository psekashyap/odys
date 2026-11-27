package main

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// DRAIN-NOQ-1: the bound world's declared queues reach the drain check.
func TestDrainNOQ1BoundQueues(t *testing.T) {
	var q boundQueues
	if q.any() {
		t.Fatal("an unbound world declares queues")
	}
	q.record(episodeharness.World{Slots: map[string]config.SlotGroundTruth{"svc-001": {Calls: map[string]string{"svc-002": "c0"}}}})
	if q.any() {
		t.Fatal("a world without queue slots declares queues")
	}
	q.record(episodeharness.World{Slots: map[string]config.SlotGroundTruth{
		"svc-001": {Queues: map[string]string{"queue-001": "q0"}}, "svc-002": {Queues: map[string]string{"queue-001": "q0"}}}})
	if !q.any() {
		t.Fatal("a world with a queue does not declare it")
	}
}
