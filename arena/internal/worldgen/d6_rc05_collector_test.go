package worldgen

import (
	"strconv"
	"strings"
	"testing"
)

// D6-RC-05: the collector's sink exporter sends with at most as many
// concurrent consumers as the sink admits, and retries the sink's explicit
// ResourceExhausted backpressure instead of dropping.
func TestD6RC05CollectorExporterMatchesSinkAdmission(t *testing.T) {
	config := renderOTelConfigMap(true)
	block := config[strings.Index(config, "otlp/arena-trace-sink:"):]
	block = block[:strings.Index(block, "    service:")]
	for _, want := range []string{
		"sending_queue:",
		"enabled: true",
		"num_consumers: " + strconv.Itoa(TraceSinkExporterConsumers),
		"retry_on_failure:",
	} {
		if !strings.Contains(block, want) {
			t.Fatalf("sink exporter lacks %q:\n%s", want, block)
		}
	}
	if TraceSinkExporterConsumers < 1 {
		t.Fatalf("TraceSinkExporterConsumers=%d", TraceSinkExporterConsumers)
	}
	// DAY4_FINAL collector without a sink is unchanged.
	if strings.Contains(renderOTelConfigMap(false), "sending_queue") {
		t.Fatal("a world without the trace sink gained exporter queue settings")
	}
}
