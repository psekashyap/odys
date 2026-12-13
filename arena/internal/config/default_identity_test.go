package config

import (
	"encoding/json"
	"strings"
	"testing"
)

// Integration 46a74ce defect: the deployment identity (materialize) hashes
// json.Marshal(Config); an absent V2 field must add no JSON key there.
func TestDefaultConfigJSONCarriesNoV2Key(t *testing.T) {
	raw, err := json.Marshal(validConfig())
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"HistogramBucketsS", "histogram_buckets_s", "LockTimeoutMs"} {
		if strings.Contains(string(raw), k) {
			t.Fatalf("default config JSON carries %s: %s", k, raw)
		}
	}
}
