package liveworld

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// queueProgressScreen is testdata/queue-progress-screen.json, shared with the
// Factory planner's world screen (factory/planner.py queue_progress_problem,
// factory/tests/test_planner_queue_progress.py): both sides read the same
// constants and cases, so the planner's prediction of the deploy's queue
// qualification cannot drift from the rule the deploy applies.
type queueProgressScreen struct {
	Kafka struct {
		ProgressWindowS    int     `json:"progress_window_s"`
		MinExpectedRecords float64 `json:"min_expected_records"`
		ModelMargin        float64 `json:"model_margin"`
	} `json:"kafka"`
	Redis struct {
		Samples       int `json:"samples"`
		PollIntervalS int `json:"poll_interval_s"`
	} `json:"redis"`
	Cases []struct {
		Name              string             `json:"name"`
		Provider          string             `json:"provider"`
		EffectiveMilliRPS int64              `json:"effective_milli_rps"`
		BurstMultiplier   float64            `json:"burst_multiplier"`
		Queues            map[string]float64 `json:"queues"`
		Refusal           *string            `json:"refusal"`
	} `json:"cases"`
}

func loadQueueProgressScreen(t *testing.T) queueProgressScreen {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "queue-progress-screen.json"))
	if err != nil {
		t.Fatal(err)
	}
	var s queueProgressScreen
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}

	return s
}

func TestQueueProgressScreenFixtureMatchesTheDeployConstants(t *testing.T) {
	s := loadQueueProgressScreen(t)
	if time.Duration(s.Kafka.ProgressWindowS)*time.Second != kafkaTrafficProgressWindow ||
		s.Kafka.MinExpectedRecords != kafkaMinExpectedProgressRecords || s.Kafka.ModelMargin != kafkaProgressModelMargin {
		t.Fatalf("fixture kafka %+v, deploy window %s, records %v, margin %v", s.Kafka, kafkaTrafficProgressWindow,
			kafkaMinExpectedProgressRecords, kafkaProgressModelMargin)
	}
	if s.Redis.Samples != defaultTrafficQualificationSampleCount ||
		time.Duration(s.Redis.PollIntervalS)*time.Second != defaultTrafficQualificationPollInterval {
		t.Fatalf("fixture redis %+v, deploy samples %d, poll %s", s.Redis, defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval)
	}
}

// TestQueueProgressScreenFixtureMatchesTheDeployRule: every Kafka case of the
// shared fixture gets exactly the deploy's verdict and message, through the
// deploy's own arrival formula (queueArrivalPerSecond, as attachQueueNoiseModels
// applies it) and its own check, run with the production sample settings.
func TestQueueProgressScreenFixtureMatchesTheDeployRule(t *testing.T) {
	s := loadQueueProgressScreen(t)
	n := 0
	for _, c := range s.Cases {
		if c.Provider != "kafka" {
			continue
		}
		if c.Refusal == nil {
			t.Fatalf("%s: a kafka case names its refusal (empty: admitted)", c.Name)
		}
		n++
		decision := qualificationTrafficDecision{EffectiveMilliRPS: c.EffectiveMilliRPS, EffectiveBurstMultiplier: c.BurstMultiplier}
		queues := make([]string, 0, len(c.Queues))
		for q := range c.Queues {
			queues = append(queues, q)
		}
		sort.Strings(queues)
		expectations := make([]asyncExpectation, 0, len(queues))
		for _, q := range queues {
			expectations = append(expectations, asyncExpectation{
				Queue: q, Provider: "kafka", BackingResource: "kafka-0",
				Noise: queueNoiseModel{ArrivalPerSecond: queueArrivalPerSecond(decision, c.Queues[q])},
			})
		}
		got := ""
		if err := checkKafkaTrafficQualificationFeasible(expectations, defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval); err != nil {
			got = err.Error()
		}
		if got != *c.Refusal {
			t.Errorf("%s:\n got %q\nwant %q", c.Name, got, *c.Refusal)
		}
	}
	if n < 3 {
		t.Fatalf("only %d kafka cases", n)
	}
}
