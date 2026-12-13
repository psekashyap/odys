package brainview

import (
	"testing"
	"time"
)

// The F07 Kafka offset evidence families are evaluator-only: the BrainView metric plane
// never projects them and the episode telemetry query never selects them.
func TestC13KafkaOffsetFamiliesAreNotBrainVisible(t *testing.T) {
	for _, name := range []string{"queue_kafka_partition_offset", "queue_kafka_offsets_sampled_timestamp_seconds"} {
		for _, n := range MetricSeriesNames() {
			if n == name {
				t.Fatalf("%s is in the BrainView metric plane", name)
			}
		}
		at := time.Unix(1700000000, 0)
		rs := RawSeries{Labels: map[string]string{"__name__": name, "service": "svc-007", "queue_slot": "q0", "partition": "0", "offset": "log_end"},
			Samples: []RawSample{{At: at, Value: "10"}}}
		if _, ok := projectSeries(rs, Window{Start: at.Add(-time.Minute), End: at.Add(time.Minute)}); ok {
			t.Fatalf("%s projected into a BrainView", name)
		}
	}
}
