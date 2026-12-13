package brainview

import (
	"testing"
	"time"
)

func TestV7BacklogKnownStateIsBrainVisibleWithoutProviderIdentity(t *testing.T) {
	start := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	w := Window{Start: start, End: start.Add(time.Minute)}
	s, ok := projectSeries(RawSeries{
		Labels: map[string]string{"job": WorldScrapeJob, "__name__": "queue_depth_known", "service": "svc-orders", "queue_slot": "q0",
			"provider": "kafka", "topic": "private-orders"},
		Samples: []RawSample{{At: start.Add(time.Second), Value: "0"}},
	}, w)
	if !ok || s.Name != "queue_depth_known" || s.QueueSlot != "q0" || len(s.Samples) != 1 || s.Samples[0].Value != 0 {
		t.Fatalf("unknown marker absent: %+v, ok=%v", s, ok)
	}
	if s.Service != "svc-orders" {
		t.Fatalf("wrong service %+v", s)
	}
}
