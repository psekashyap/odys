package telemetry

import "testing"

func TestV7UnknownBacklogRemovesStaleDepth(t *testing.T) {
	m, err := NewMetrics("svc-orders")
	if err != nil {
		t.Fatal(err)
	}
	m.SetQueueDepth("q0", 7)
	m.SetQueueDepthUnknown("q0")
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var depth, known bool
	for _, f := range families {
		switch f.GetName() {
		case "queue_depth":
			depth = len(f.Metric) != 0
		case "queue_depth_known":
			known = true
			if len(f.Metric) != 1 || f.Metric[0].GetGauge().GetValue() != 0 {
				t.Fatalf("unknown state: %+v", f.Metric)
			}
		}
	}
	if depth || !known {
		t.Fatalf("stale depth present=%v, unknown marker present=%v", depth, known)
	}
	m.SetQueueDepth("q0", 0)
	families, err = m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "queue_depth_known" && f.Metric[0].GetGauge().GetValue() != 1 {
			t.Fatal("valid zero did not restore known state")
		}
	}
}
