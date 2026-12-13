package queue

import (
	"testing"
	"time"
)

type redeliveryMetrics struct{ slots []string }

func (m *redeliveryMetrics) SetQueueDepth(string, float64)             {}
func (m *redeliveryMetrics) ObserveQueueConsume(string, time.Duration) {}
func (m *redeliveryMetrics) IncQueueRedelivered(slot string)           { m.slots = append(m.slots, slot) }

type plainMetrics struct{}

func (plainMetrics) SetQueueDepth(string, float64)             {}
func (plainMetrics) ObserveQueueConsume(string, time.Duration) {}

// C-F08: a redelivered delivery is counted, a first delivery is not, a
// recorder without the capability is left alone, and the queue-depth
// filter forwards it.
func TestQueueRedeliveredRecorded(t *testing.T) {
	m := &redeliveryMetrics{}
	recordQueueRedelivered(m, "q0", false)
	recordQueueRedelivered(m, "q0", true)
	recordQueueRedelivered(FilterQueueDepthMetrics(m, false), "q1", true)
	recordQueueRedelivered(plainMetrics{}, "q2", true)
	recordQueueRedelivered(nil, "q3", true)
	if len(m.slots) != 2 || m.slots[0] != "q0" || m.slots[1] != "q1" {
		t.Fatalf("redeliveries %v", m.slots)
	}
}
