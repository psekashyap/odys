package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

// urlSender counts requests per target URL.
type urlSender struct {
	mu   sync.Mutex
	hits map[string]int
}

func (s *urlSender) Send(_ context.Context, target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hits == nil {
		s.hits = map[string]int{}
	}
	s.hits[target]++

	return nil
}

// WP1 targeted load: a targeted stream is driven at its own exact rate to
// its own service's /work, in addition to the unchanged entry traffic.
func TestV2TargetedStreamDrivenBesideEntryTraffic(t *testing.T) {
	cfg := fractionalSteady(10_000)
	cfg.TargetedStreams = []traffic.TargetedStream{{Service: "svc-007", MilliRPS: 2_000}}
	s := &urlSender{}
	ctx, cancel := context.WithTimeout(context.Background(), 1100*time.Millisecond)
	defer cancel()
	if err := runTraffic(ctx, cfg, s); err != nil {
		t.Fatal(err)
	}
	front, target := s.hits["http://svc-000:8080/work"], s.hits["http://svc-007:8080/work"]
	if front < 9 || front > 11 || target < 1 || target > 2 || len(s.hits) != 2 {
		t.Fatalf("hits %v (want ~10 front door, 2 targeted)", s.hits)
	}
}

func TestV2TargetedStreamBoundsAndStrictJSON(t *testing.T) {
	for name, streams := range map[string][]traffic.TargetedStream{
		"over cap":  {{Service: "svc-007", MilliRPS: 3001}},
		"zero":      {{Service: "svc-007", MilliRPS: 0}},
		"sum":       {{Service: "svc-007", MilliRPS: 2000}, {Service: "svc-008", MilliRPS: 1001}},
		"duplicate": {{Service: "svc-007", MilliRPS: 1}, {Service: "svc-007", MilliRPS: 1}},
		"bad name":  {{Service: "redis", MilliRPS: 1}},
		"three":     {{Service: "svc-001", MilliRPS: 1}, {Service: "svc-002", MilliRPS: 1}, {Service: "svc-003", MilliRPS: 1}},
	} {
		cfg := fractionalSteady(500)
		cfg.TargetedStreams = streams
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Absent streams keep the encoded configuration byte-identical.
	b, _ := json.Marshal(fractionalSteady(500))
	if string(b) != `{"profile":"steady","baseline_utilization_target":0.35,"entry_services":["svc-000"],"requests_per_second":0,"burst_multiplier":1,"requests_per_second_milli":500}` {
		t.Fatalf("encoding changed: %s", b)
	}
	cfg := fractionalSteady(500)
	cfg.TargetedStreams = []traffic.TargetedStream{{Service: "svc-007", MilliRPS: 750}}
	raw, _ := json.Marshal(cfg)
	p := filepath.Join(t.TempDir(), "traffic.json")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loadConfig(p)
	if err != nil || len(got.TargetedStreams) != 1 || got.TargetedStreams[0] != cfg.TargetedStreams[0] {
		t.Fatalf("strict load: %+v %v", got, err)
	}
}
