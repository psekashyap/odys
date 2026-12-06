package liveworld

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D6-RC-04: one provider-consistent sustained-divergence evaluator.

// d6RC04Samples spaces a backlog vector at a fixed sampling gap.
func d6RC04Samples(gap time.Duration, backlog ...int64) []divergenceSample {
	base := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)
	out := make([]divergenceSample, len(backlog))
	for i, b := range backlog {
		out[i] = divergenceSample{At: base.Add(time.Duration(i) * gap), Backlog: b}
	}

	return out
}

// d6RC04LiveQueue025 is D6_POSTREPAIR_FULL_VALIDATION_02 M1's queue-025:
// 1 RPS, m_q 3.1 (observed 3.12 records/s), one consumer.
var d6RC04LiveQueue025 = queueNoiseModel{ArrivalPerSecond: 3.1, BurstRecords: 4, ConsumerConcurrency: 1}

// d6RC04Historical is the 950180-class overload (queue-009, m_q 49.5 at the
// 7 RPS the pre-repair model admitted).
var d6RC04Historical = queueNoiseModel{ArrivalPerSecond: 7 * 49.5, BurstRecords: 50, ConsumerConcurrency: 1}

// d6RC04OldRule is the pre-repair Kafka/RabbitMQ rule, verbatim in effect:
// fail on any three consecutive samples whose first increase is positive
// and whose second increase is larger.
func d6RC04OldRule(backlog []int64) bool {
	for i := 2; i < len(backlog); i++ {
		first, second := backlog[i-1]-backlog[i-2], backlog[i]-backlog[i-1]
		if first > 0 && second > first {
			return true
		}
	}

	return false
}

func TestD6RC04RequiredVectors(t *testing.T) {
	t.Parallel()

	const gap = 2 * time.Second
	cases := []struct {
		name    string
		model   queueNoiseModel
		backlog []int64
		fail    bool
	}{
		{"bounded burst that drains (live M1 shape)", d6RC04LiveQueue025, []int64{0, 1, 5, 0}, false},
		{"live M1 trip before draining", d6RC04LiveQueue025, []int64{0, 1, 5}, false},
		{"small bounded oscillation", d6RC04LiveQueue025, []int64{0, 3, 4, 1, 0}, false},
		{"linear overload", d6RC04LiveQueue025, []int64{100, 200, 300}, true},
		{"accelerating overload", d6RC04LiveQueue025, []int64{100, 250, 500}, true},
		{"historical large divergence", d6RC04Historical, []int64{7863, 14817, 22197}, true},
		{"overload through a dip", d6RC04LiveQueue025, []int64{100, 90, 95, 200, 300, 400}, true},
		{"steady nonzero backlog", d6RC04LiveQueue025, []int64{4, 4, 4, 4}, false},
	}
	for _, c := range cases {
		err := evaluateSustainedDivergence("Kafka", "queue-025", c.model, d6RC04Samples(gap, c.backlog...))
		if c.fail && (err == nil || !strings.Contains(err.Error(), "sustained divergence")) {
			t.Errorf("%s %v: err=%v want sustained divergence", c.name, c.backlog, err)
		}
		if !c.fail && err != nil {
			t.Errorf("%s %v: healthy queue refused: %v", c.name, c.backlog, err)
		}
	}
}

// The floor is derived from the queue's own traffic and the measured
// sampling gap, and stays tiny relative to real overload.
func TestD6RC04NoiseFloorIsDerivedAndSmall(t *testing.T) {
	t.Parallel()

	// queue-025 at a 2 s gap: ceil(3.1 x 2) + 4 + 1 = 12 records.
	if got := d6RC04LiveQueue025.noiseFloor(2 * time.Second); got != 12 {
		t.Fatalf("queue-025 floor=%d want 12", got)
	}
	// A longer measured gap (queue-by-queue kubectl sampling) raises it.
	if d6RC04LiveQueue025.noiseFloor(6*time.Second) <= d6RC04LiveQueue025.noiseFloor(2*time.Second) {
		t.Fatal("the floor does not grow with the measured sampling gap")
	}
	// More traffic, burst or concurrency raise it; nothing lowers it below
	// max(1,burst)+max(1,concurrency).
	if (queueNoiseModel{}).noiseFloor(time.Hour) != 2 {
		t.Fatal("a queue with no known traffic does not get the strictest floor")
	}
	// Historical overload grew ~7000 records per 2 s interval against a
	// floor of ~744: the floor is about a tenth of one interval's excess.
	h := d6RC04Historical.noiseFloor(2 * time.Second)
	if h != 744 || float64(h) > 0.12*float64(14817-7863) {
		t.Fatalf("historical floor=%d is not small against the %d-record interval growth", h, 14817-7863)
	}
}

// The new evaluator is stricter than the old rule on true linear overload,
// and no longer fails bounded noise the old rule failed.
func TestD6RC04StricterThanOldRuleOnLinearOverload(t *testing.T) {
	t.Parallel()

	linear := []int64{100, 200, 300}
	if d6RC04OldRule(linear) {
		t.Fatal("fixture: the old rule already failed linear overload")
	}
	if evaluateSustainedDivergence("RabbitMQ", "q", d6RC04LiveQueue025, d6RC04Samples(2*time.Second, linear...)) == nil {
		t.Fatal("linear overload the old rule accepted is still accepted")
	}
	noise := []int64{0, 1, 5}
	if !d6RC04OldRule(noise) {
		t.Fatal("fixture: the old rule did not fail the live M1 vector")
	}
	if err := evaluateSustainedDivergence("RabbitMQ", "q", d6RC04LiveQueue025, d6RC04Samples(2*time.Second, noise...)); err != nil {
		t.Fatalf("bounded noise is still refused: %v", err)
	}
}

// Property: over random queue models and windows, every linear overload
// whose excess over the window exceeds the floor fails, and every backlog
// that stays within the floor of its start and ends where it began passes.
func TestD6RC04OverloadBeyondFloorAlwaysFailsNoiseWithinFloorPasses(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(404))
	for trial := 0; trial < 2000; trial++ {
		model := queueNoiseModel{
			ArrivalPerSecond:    rng.Float64() * 400,
			BurstRecords:        int64(1 + rng.Intn(60)),
			ConsumerConcurrency: int64(1 + rng.Intn(4)),
		}
		gap := time.Duration(1+rng.Intn(8000)) * time.Millisecond
		n := 3 + rng.Intn(6)
		floor := model.noiseFloor(gap)
		start := int64(rng.Intn(1000))

		// Linear growth of (floor+1+k) over the window.
		total := floor + 1 + int64(rng.Intn(1000))
		over := make([]int64, n)
		for i := range over {
			over[i] = start + total*int64(i)/int64(n-1)
		}
		if evaluateSustainedDivergence("Redis", "q", model, d6RC04Samples(gap, over...)) == nil {
			t.Fatalf("trial %d: overload %v beyond floor %d accepted", trial, over, floor)
		}

		// Noise within the floor that returns to its start.
		noise := make([]int64, n)
		noise[0], noise[n-1] = start, start
		for i := 1; i < n-1; i++ {
			noise[i] = start + rng.Int63n(floor+1)
		}
		if err := evaluateSustainedDivergence("Redis", "q", model, d6RC04Samples(gap, noise...)); err != nil {
			t.Fatalf("trial %d: bounded noise %v (floor %d) refused: %v", trial, noise, floor, err)
		}
	}
}

func TestD6RC04MalformedSeriesFailClosed(t *testing.T) {
	t.Parallel()

	m := d6RC04LiveQueue025
	if evaluateSustainedDivergence("Kafka", "q", m, d6RC04Samples(time.Second, 0, 1)) == nil {
		t.Error("two samples were accepted")
	}
	if evaluateSustainedDivergence("Kafka", "q", m, d6RC04Samples(time.Second, 0, -1, 0)) == nil {
		t.Error("a negative backlog was accepted")
	}
	s := d6RC04Samples(time.Second, 0, 0, 0)
	s[2].At = s[0].At.Add(-time.Second)
	if evaluateSustainedDivergence("Kafka", "q", m, s) == nil {
		t.Error("out-of-order samples were accepted")
	}
}

// ---- provider parity: the same backlog vector gets the same verdict from
// the Kafka and RabbitMQ traffic verifiers and the Redis window evaluator.

func d6RC04Kafka(t *testing.T, model queueNoiseModel, lag []int64) error {
	t.Helper()
	outputs := [][]byte{k6BGroupOutput(0, 0, 0, "consumer-1")}
	for i, l := range lag {
		current := int64(10 * (i + 1))
		outputs = append(outputs, k6BGroupOutput(current, current+l, l, "consumer-1"))
	}
	prepared := k6BPrepared()
	prepared.asyncExpectations[0].Noise = model
	verifier := k6BVerifier(&k6BTrafficRunner{groupOutputs: outputs}, &k6BProber{})
	verifier.sampleCount = len(lag)

	return verifier.Verify(context.Background(), prepared)
}

func d6RC04Rabbit(t *testing.T, model queueNoiseModel, backlog []int64) error {
	t.Helper()
	outputs := make([][]byte, 0, len(backlog))
	for _, b := range backlog {
		// Split the backlog between ready and unacknowledged.
		unacked := b
		if unacked > 1 {
			unacked = 1
		}
		outputs = append(outputs, []byte(fmt.Sprintf("queue-001\t1\t%d\t%d\n", b-unacked, unacked)))
	}
	prepared := r6DBRabbitPrepared()
	prepared.asyncExpectations[0].Noise = model
	verifier := kubectlTrafficQualificationVerifier{
		runner:       &r6DBRabbitRunner{queueOutputs: outputs},
		prober:       &r6DBHealthyProber{},
		sampleCount:  len(backlog),
		pollInterval: time.Millisecond,
		// DEF-032: the noise model now also sets a sample spacing (seconds
		// for this queue); the parity vectors are about the evaluator, so
		// keep their original millisecond timing.
		rabbitMQWait: func(ctx context.Context, _ time.Duration) error {
			time.Sleep(time.Millisecond)
			return ctx.Err()
		},
	}

	return verifier.Verify(context.Background(), prepared)
}

func d6RC04Redis(t *testing.T, model queueNoiseModel, lag []int64) error {
	t.Helper()
	obs := make([]redisTrafficObservation, len(lag))
	base := time.Now()
	for i, l := range lag {
		consumed := int64(100 + 10*i)
		obs[i] = redisTrafficObservation{
			At: base.Add(time.Duration(i) * time.Millisecond), Produced: consumed + l,
			Consumed: consumed, Lag: l, Consumers: 1,
		}
	}

	return evaluateRedisTrafficWindow("queue-001", model, obs)
}

func TestD6RC04ProviderParity(t *testing.T) {
	t.Parallel()

	vectors := []struct {
		backlog []int64
		fail    bool
	}{
		{[]int64{0, 1, 5, 0}, false},
		{[]int64{0, 3, 4, 1, 0}, false},
		{[]int64{0, 1, 5}, false},
		{[]int64{100, 200, 300}, true},
		{[]int64{100, 250, 500}, true},
		{[]int64{7863, 14817, 22197}, true},
	}
	model := d6RC04LiveQueue025
	for _, v := range vectors {
		verdicts := map[string]error{
			"Kafka":    d6RC04Kafka(t, model, v.backlog),
			"RabbitMQ": d6RC04Rabbit(t, model, v.backlog),
			"Redis":    d6RC04Redis(t, model, v.backlog),
		}
		for provider, err := range verdicts {
			diverged := err != nil && strings.Contains(err.Error(), "sustained divergence")
			if err != nil && !diverged {
				t.Fatalf("%s %v: unexpected non-divergence error: %v", provider, v.backlog, err)
			}
			if diverged != v.fail {
				t.Errorf("%s %v: diverged=%v want %v (err=%v)", provider, v.backlog, diverged, v.fail, err)
			}
			if diverged && !strings.Contains(err.Error(), SustainedDivergenceEvaluatorVersion) {
				t.Errorf("%s: verdict does not name the evaluator: %v", provider, err)
			}
		}
	}
}

// DLQ, consumer and ingress failures are still hard failures, independent
// of the divergence verdict: a queue with a DLQ record fails even when its
// backlog is flat.
func TestD6RC04DLQStillFailsWithHealthyBacklog(t *testing.T) {
	t.Parallel()

	obs := []redisTrafficObservation{
		{Produced: 100, Consumed: 100, Consumers: 1},
		{Produced: 110, Consumed: 110, Consumers: 1, DLQ: 1},
		{Produced: 120, Consumed: 120, Consumers: 1},
	}
	if err := evaluateRedisTrafficWindow("queue-001", d6RC04LiveQueue025, obs); err == nil || !strings.Contains(err.Error(), "DLQ") {
		t.Fatalf("DLQ>0 accepted: %v", err)
	}
	runner := &r6DBRabbitRunner{queueOutputs: [][]byte{
		[]byte("queue-001\t1\t0\t0\nqueue-001.dlq\t0\t1\t0\n"),
	}}
	prepared := r6DBRabbitPrepared()
	prepared.asyncExpectations[0].Noise = d6RC04LiveQueue025
	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: &r6DBHealthyProber{}, sampleCount: 3, pollInterval: time.Millisecond,
	}.Verify(context.Background(), prepared)
	if err == nil {
		t.Fatal("RabbitMQ DLQ>0 accepted")
	}
}

// Every queue of a real generated world carries its noise model, derived
// from the world's execution model at the qualification rate.
func TestD6RC04DeployPlanAttachesNoiseModelsFromTheExecutionModel(t *testing.T) {
	t.Parallel()

	bundle, err := worldgen.Generate(worldgen.GenerationInput{
		Seed: 697253, Regime: "medium_mixed", GeneratorSHA: "007c33c1e4c72621a6348ad14e9169e79723bc9a",
		WorldSchemaVersion: "v1", GenerationConfigVersion: worldgen.GenerationConfigVersion, TraceSink: true,
		LoadProfile: worldgen.LoadProfileHealthyNormal,
	})
	if err != nil {
		t.Fatal(err)
	}
	world := bundle.World
	if len(world.Queues) == 0 {
		t.Fatal("fixture world has no queues")
	}
	decision, err := deriveQualificationTrafficDecision(episodeTrafficWorld(world, 10))
	if err != nil {
		t.Fatal(err)
	}
	expectations := make([]asyncExpectation, 0, len(world.Queues))
	for _, q := range world.Queues {
		e, err := buildAsyncExpectation(world, q)
		if err != nil {
			t.Fatal(err)
		}
		expectations = append(expectations, e)
	}
	if err := attachQueueNoiseModels(world, decision, expectations); err != nil {
		t.Fatal(err)
	}
	amp, err := worldgen.EvaluateWorldRequestAmplification(world)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range expectations {
		m := amp.QueueMultiplicity[e.Queue]
		want := float64(decision.EffectiveRPS) * decision.EffectiveBurstMultiplier * m
		if e.Noise.ArrivalPerSecond != want || e.Noise.BurstRecords != int64(math.Ceil(m-1e-9)) || e.Noise.ConsumerConcurrency != 1 {
			t.Fatalf("%s: noise %+v, want arrival %.3f burst ceil(%.2f) concurrency 1", e.Queue, e.Noise, want, m)
		}
		if e.Noise.ArrivalPerSecond <= 0 {
			t.Fatalf("%s has no arrival rate", e.Queue)
		}
	}
}
