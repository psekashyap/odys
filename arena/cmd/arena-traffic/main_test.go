package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/traffic"
)

func TestLoadConfigUsesStrictJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "traffic.json")

	raw := `{
  "profile": "steady",
  "baseline_utilization_target": 0.35,
  "entry_services": ["svc-004"],
  "requests_per_second": 10,
  "burst_multiplier": 2
}`

	if err := os.WriteFile(
		path,
		[]byte(raw),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatalf(
			"load valid config: %v",
			err,
		)
	}

	if cfg.Profile != "steady" {
		t.Fatalf(
			"profile=%q want steady",
			cfg.Profile,
		)
	}
}

func TestLoadConfigRejectsUnknownJSONField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "traffic.json")

	raw := `{
  "profile": "steady",
  "baseline_utilization_target": 0.35,
  "entry_services": ["svc-004"],
  "requests_per_second": 10,
  "burst_multiplier": 2,
  "hidden_topology": "forbidden"
}`

	if err := os.WriteFile(
		path,
		[]byte(raw),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := loadConfig(path); err == nil {
		t.Fatal(
			"unknown traffic JSON field unexpectedly accepted",
		)
	}
}

type recordingSender struct {
	targets []string
}

func (r *recordingSender) Send(
	_ context.Context,
	target string,
) error {
	r.targets = append(r.targets, target)
	return nil
}

func TestRunOneRequestUsesDeterministicRoundRobin(t *testing.T) {
	cfg := traffic.Config{
		Profile:                   "steady",
		BaselineUtilizationTarget: 0.35,
		EntryServices:             []string{"svc-004", "svc-019"},
		RequestsPerSecond:         10,
		BurstMultiplier:           2,
	}

	sender := &recordingSender{}

	for sequence := uint64(0); sequence < 4; sequence++ {
		if err := runOneRequest(
			context.Background(),
			cfg,
			sender,
			sequence,
		); err != nil {
			t.Fatalf(
				"sequence=%d: %v",
				sequence,
				err,
			)
		}
	}

	want := []string{
		"http://svc-004:8080/work",
		"http://svc-019:8080/work",
		"http://svc-004:8080/work",
		"http://svc-019:8080/work",
	}

	if len(sender.targets) != len(want) {
		t.Fatalf(
			"targets=%v want=%v",
			sender.targets,
			want,
		)
	}

	for i := range want {
		if sender.targets[i] != want[i] {
			t.Fatalf(
				"target[%d]=%q want=%q",
				i,
				sender.targets[i],
				want[i],
			)
		}
	}
}
