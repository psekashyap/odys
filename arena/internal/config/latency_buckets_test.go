package config

import (
	"bytes"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// telemetry.histogram_buckets_s: omitted when absent (config bytes
// unchanged), strictly bounded when present.
func TestHistogramBucketsConfig(t *testing.T) {
	c := validConfig()
	raw, err := yaml.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("histogram_buckets_s")) {
		t.Fatal("an absent histogram_buckets_s is rendered")
	}
	c.Telemetry.HistogramBucketsS = []float64{0.005, 0.00575, 0.0066125, 0.00760437}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, _ = yaml.Marshal(c)
	back, err := Load(bytes.NewReader(raw))
	if err != nil || len(back.Telemetry.HistogramBucketsS) != 4 || back.Telemetry.HistogramBucketsS[3] != 0.00760437 {
		t.Fatalf("round trip: %v", err)
	}
	for name, b := range map[string][]float64{
		"too few":     {0.1, 0.2, 0.3},
		"too many":    make([]float64, MaxHistogramBuckets+1),
		"descending":  {0.1, 0.2, 0.15, 0.3},
		"duplicate":   {0.1, 0.2, 0.2, 0.3},
		"below 0.1ms": {0.00005, 0.1, 0.2, 0.3},
		"above 60 s":  {0.1, 0.2, 0.3, 61},
	} {
		c.Telemetry.HistogramBucketsS = b
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "histogram_buckets_s") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
