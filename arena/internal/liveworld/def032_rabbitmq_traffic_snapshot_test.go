package liveworld

// DEF-032 (Day 8, DIAGNOSTIC/UNQUALIFIED, offline): post-activation RabbitMQ
// traffic qualification reads each broker once per sample instead of once
// per queue per sample, and spaces its samples so that a stopped consumer
// still fails. These tests prove that the per-queue verdicts are those of
// the serial observeRabbitMQExpectation, that the broker cost no longer
// grows with the queue count, that every negative path still fails, and
// they pin the schedule the sealed worlds get.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// def032Broker is a static RabbitMQ broker: fixed list_queues and
// list_consumers outputs and optional read failures. It serves the serial
// observer and the batched snapshot identically.
type def032Broker struct {
	queues      string
	consumers   string
	pingErr     error
	queueErr    error
	consumerErr error

	pings, queueReads, consumerReads int
}

func (b *def032Broker) Run(_ context.Context, args ...string) (kubectlResult, error) {
	joined := strings.Join(args, " ")
	switch {
	case len(args) > 0 && args[0] == "get":
		return kubectlResult{Stdout: []byte(`{"items":[{"metadata":{"name":"mq-rabbit-001-pod"},"status":{"phase":"Running","containerStatuses":[{"name":"rabbitmq","ready":true}]}}]}`)}, nil
	case strings.Contains(joined, "rabbitmq-diagnostics"):
		b.pings++
		return kubectlResult{}, b.pingErr
	case strings.Contains(joined, "list_queues"):
		b.queueReads++
		if b.queueErr != nil {
			return kubectlResult{}, b.queueErr
		}
		return kubectlResult{Stdout: []byte(b.queues)}, nil
	case strings.Contains(joined, "list_consumers"):
		b.consumerReads++
		if b.consumerErr != nil {
			return kubectlResult{}, b.consumerErr
		}
		return kubectlResult{Stdout: []byte(b.consumers)}, nil
	}

	return kubectlResult{}, fmt.Errorf("unexpected kubectl call: %v", args)
}

func def032Expectations(n int) []asyncExpectation {
	out := make([]asyncExpectation, n)
	for i := range out {
		out[i] = asyncExpectation{
			Provider:        "rabbitmq",
			Queue:           fmt.Sprintf("queue-%03d", i+1),
			Consumer:        fmt.Sprintf("svc-%03d", 100+i),
			BackingResource: "mq-rabbit-001",
		}
	}

	return out
}

// def032HealthyBroker lists every queue with one consumer and the given
// backlog, an empty DLQ per queue, and every expected consumer tag.
func def032HealthyBroker(expectations []asyncExpectation, backlog func(i int) int64) *def032Broker {
	var queues, consumers strings.Builder
	for i, e := range expectations {
		fmt.Fprintf(&queues, "%s\t1\t%d\t0\n%s.dlq\t0\t0\t0\n", e.Queue, backlog(i), e.Queue)
		fmt.Fprintf(&consumers, "%s\t<rabbit@node.1.%d>\t%s\ttrue\t1\t[]\n", e.Queue, i, e.Consumer)
	}

	return &def032Broker{queues: queues.String(), consumers: consumers.String()}
}

type def032Observed struct {
	observation rabbitMQExpectationObservation
	settled     bool
	reason      string
	err         string
	deadLetter  bool
}

func def032Result(o rabbitMQExpectationObservation, settled bool, reason string, err error) def032Observed {
	r := def032Observed{observation: o, settled: settled, reason: reason}
	if err != nil {
		r.err = err.Error()
		r.deadLetter = errors.Is(err, errDeadLetterObserved)
	}

	return r
}

// The batched snapshot gives every queue exactly the verdict (observation,
// settled, reason, error text, dead-letter class) of the serial
// observeRabbitMQExpectation over the same broker state, in the serial
// order, including every failure path.
func TestDEF032RabbitMQSnapshotMatchesSerialObservation(t *testing.T) {
	t.Parallel()

	exp := def032Expectations(4)
	healthy := def032HealthyBroker(exp, func(i int) int64 { return int64(i) })
	readErr := errors.New("exec failed")

	brokers := map[string]*def032Broker{
		"healthy":                 healthy,
		"queue missing":           {queues: strings.Replace(healthy.queues, "queue-002\t1\t1\t0\n", "", 1), consumers: healthy.consumers},
		"no consumers":            {queues: strings.Replace(healthy.queues, "queue-003\t1\t2\t0", "queue-003\t0\t9\t0", 1), consumers: healthy.consumers},
		"consumer tag missing":    {queues: healthy.queues, consumers: strings.Replace(healthy.consumers, "\tsvc-101\t", "\tsvc-999\t", 1)},
		"dlq ready":               {queues: strings.Replace(healthy.queues, "queue-002.dlq\t0\t0\t0", "queue-002.dlq\t0\t3\t0", 1), consumers: healthy.consumers},
		"dlq unacked":             {queues: strings.Replace(healthy.queues, "queue-004.dlq\t0\t0\t0", "queue-004.dlq\t0\t0\t2", 1), consumers: healthy.consumers},
		"ping fails":              {queues: healthy.queues, consumers: healthy.consumers, pingErr: readErr},
		"list_queues fails":       {queues: healthy.queues, consumers: healthy.consumers, queueErr: readErr},
		"list_consumers fails":    {queues: healthy.queues, consumers: healthy.consumers, consumerErr: readErr},
		"list_queues unparseable": {queues: "queue-001\t1\tx\t0\n", consumers: healthy.consumers},
		"consumers unparseable":   {queues: healthy.queues, consumers: "queue-001\tonly-two\n"},
		"first queue unconsumed":  {queues: strings.Replace(healthy.queues, "queue-001\t1\t0\t0", "queue-001\t0\t0\t0", 1), consumers: healthy.consumers, consumerErr: readErr},
		"empty broker":            {},
		"duplicate queue listing": {queues: healthy.queues + "queue-001\t1\t0\t0\n", consumers: healthy.consumers},
		"backlog ready + unacked": {queues: strings.Replace(healthy.queues, "queue-003\t1\t2\t0", "queue-003\t1\t7\t5", 1), consumers: healthy.consumers},
	}

	for name, broker := range brokers {
		snapshotBroker := *broker
		snapshot := &rabbitMQTrafficSnapshot{runner: &snapshotBroker, namespace: "ns", pod: "mq-rabbit-001-pod"}
		for _, e := range exp {
			serialBroker := *broker
			want := def032Result((kubectlAsyncQualificationVerifier{runner: &serialBroker}).observeRabbitMQExpectation(
				context.Background(), "ns", "mq-rabbit-001-pod", e))
			got := def032Result(snapshot.observe(context.Background(), e))
			if got != want {
				t.Errorf("%s / %s: snapshot %+v, serial %+v", name, e.Queue, got, want)
			}
			if got.err != "" || !got.settled {
				// The serial loop stops at the first unsettled queue.
				break
			}
		}
		if snapshotBroker.pings > 1 || snapshotBroker.queueReads > 1 || snapshotBroker.consumerReads > 1 {
			t.Errorf("%s: one sample read the broker more than once: ping=%d list_queues=%d list_consumers=%d",
				name, snapshotBroker.pings, snapshotBroker.queueReads, snapshotBroker.consumerReads)
		}
	}
}

// Randomised equivalence over generated broker states.
func TestDEF032RabbitMQSnapshotMatchesSerialObservationRandomised(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(91000035))
	for round := 0; round < 400; round++ {
		exp := def032Expectations(1 + rng.Intn(18))
		var queues, consumers strings.Builder
		for i, e := range exp {
			if rng.Intn(12) == 0 {
				continue // queue absent
			}
			fmt.Fprintf(&queues, "%s\t%d\t%d\t%d\n", e.Queue, rng.Intn(3)/2+rng.Intn(2), rng.Intn(50), rng.Intn(4))
			if rng.Intn(3) > 0 {
				dlq := 0
				if rng.Intn(15) == 0 {
					dlq = 1 + rng.Intn(3)
				}
				fmt.Fprintf(&queues, "%s.dlq\t0\t%d\t0\n", e.Queue, dlq)
			}
			if rng.Intn(10) > 0 {
				fmt.Fprintf(&consumers, "%s\t<rabbit@n.%d>\t%s\ttrue\t1\t[]\n", e.Queue, i, e.Consumer)
			}
		}
		broker := &def032Broker{queues: queues.String(), consumers: consumers.String()}
		snapshotBroker := *broker
		snapshot := &rabbitMQTrafficSnapshot{runner: &snapshotBroker, namespace: "ns", pod: "p"}
		for _, e := range exp {
			serialBroker := *broker
			want := def032Result((kubectlAsyncQualificationVerifier{runner: &serialBroker}).observeRabbitMQExpectation(
				context.Background(), "ns", "p", e))
			got := def032Result(snapshot.observe(context.Background(), e))
			if got != want {
				t.Fatalf("round %d %s: snapshot %+v, serial %+v\nqueues:\n%s\nconsumers:\n%s",
					round, e.Queue, got, want, broker.queues, broker.consumers)
			}
			if got.err != "" || !got.settled {
				break
			}
		}
	}
}

func def032Prepared(exp []asyncExpectation) PreparedDeployment {
	prepared := r6DBRabbitPrepared()
	prepared.asyncExpectations = exp

	return prepared
}

type def032Waits struct{ waits []time.Duration }

func (w *def032Waits) wait(ctx context.Context, d time.Duration) error {
	w.waits = append(w.waits, d)

	return ctx.Err()
}

// The broker cost of one qualification no longer grows with the queue
// count: 6 samples x 3 reads for 1 or 16 queues (the serial loop issued
// 6 x 3 x 16 = 288 for 16 queues), with the ingress probed after every
// sample and five waits between samples.
func TestDEF032RabbitMQTrafficReadsEachBrokerOncePerSample(t *testing.T) {
	t.Parallel()

	for _, n := range []int{1, 4, 16} {
		exp := def032Expectations(n)
		broker := def032HealthyBroker(exp, func(int) int64 { return 0 })
		prober := &r6DBHealthyProber{}
		waits := &def032Waits{}
		err := kubectlTrafficQualificationVerifier{
			runner: broker, prober: prober, rabbitMQWait: waits.wait,
		}.Verify(context.Background(), def032Prepared(exp))
		if err != nil {
			t.Fatalf("%d healthy queues refused: %v", n, err)
		}
		if broker.pings != 6 || broker.queueReads != 6 || broker.consumerReads != 6 {
			t.Fatalf("%d queues: ping=%d list_queues=%d list_consumers=%d, want 6 each",
				n, broker.pings, broker.queueReads, broker.consumerReads)
		}
		if prober.calls != 6 {
			t.Fatalf("%d queues: ingress probes=%d want 6", n, prober.calls)
		}
		if len(waits.waits) != 5 {
			t.Fatalf("%d queues: waits=%v want 5", n, waits.waits)
		}
		for _, w := range waits.waits {
			// No noise model in this fixture: the 2 s poll interval only.
			if w < defaultTrafficQualificationPollInterval || w > defaultTrafficQualificationPollInterval {
				t.Fatalf("%d queues: wait %s, want the %s poll interval", n, w, defaultTrafficQualificationPollInterval)
			}
		}
	}
}

// Negative paths: a queue that never flows still fails, at any position of
// a 16-queue world and at any sample.
func TestDEF032RabbitMQQueueThatNeverFlowsStillFails(t *testing.T) {
	t.Parallel()

	exp := def032Expectations(16)
	healthy := def032HealthyBroker(exp, func(int) int64 { return 0 })
	cases := []struct {
		name   string
		broken func(sample int) *def032Broker
		want   string
	}{
		{"consumer gone at sample 3", func(sample int) *def032Broker {
			b := *healthy
			if sample >= 3 {
				b.queues = strings.Replace(b.queues, "queue-011\t1\t0\t0", "queue-011\t0\t4\t0", 1)
			}
			return &b
		}, "RabbitMQ queue queue-011 unhealthy at sample 3: queue has no consumers"},
		{"queue never declared", func(int) *def032Broker {
			b := *healthy
			b.queues = strings.Replace(b.queues, "queue-016\t1\t0\t0\n", "", 1)
			return &b
		}, "RabbitMQ queue queue-016 unhealthy at sample 1: queue is not present"},
		{"expected consumer never subscribed", func(int) *def032Broker {
			b := *healthy
			b.consumers = strings.Replace(b.consumers, "\tsvc-107\t", "\tsvc-777\t", 1)
			return &b
		}, "RabbitMQ queue queue-008 unhealthy at sample 1: consumer tag svc-107 is not present"},
		{"dead-letter at the last sample", func(sample int) *def032Broker {
			b := *healthy
			if sample == 6 {
				b.queues = strings.Replace(b.queues, "queue-005.dlq\t0\t0\t0", "queue-005.dlq\t0\t1\t0", 1)
			}
			return &b
		}, "RabbitMQ queue queue-005 failed at sample 6: queue queue-005 RabbitMQ DLQ depth=1"},
	}
	for _, c := range cases {
		runner := &def032SampledRunner{brokers: c.broken}
		err := kubectlTrafficQualificationVerifier{
			runner: runner, prober: &r6DBHealthyProber{}, rabbitMQWait: (&def032Waits{}).wait,
		}.Verify(context.Background(), def032Prepared(exp))
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: err=%v want %q", c.name, err, c.want)
		}
	}
}

// def032SampledRunner serves a broker state per sample (a sample begins at
// each diagnostics ping).
type def032SampledRunner struct {
	brokers func(sample int) *def032Broker
	sample  int
	current *def032Broker
}

func (r *def032SampledRunner) Run(ctx context.Context, args ...string) (kubectlResult, error) {
	if strings.Contains(strings.Join(args, " "), "rabbitmq-diagnostics") {
		r.sample++
		r.current = r.brokers(r.sample)
	}
	if r.current == nil {
		r.current = r.brokers(1)
	}

	return r.current.Run(ctx, args...)
}

// A consumer that stays subscribed but stops acknowledging (consumer and
// tag checks pass) fails through sustained divergence, end to end, in a
// 16-queue world whose other queues are healthy.
func TestDEF032RabbitMQStalledConsumerFailsEndToEnd(t *testing.T) {
	t.Parallel()

	exp := def032Expectations(16)
	for i := range exp {
		exp[i].Noise = queueNoiseModel{ArrivalPerSecond: 2000, BurstRecords: 1, ConsumerConcurrency: 1}
	}
	runner := &def032SampledRunner{brokers: func(sample int) *def032Broker {
		return def032HealthyBroker(exp, func(i int) int64 {
			if i == 9 {
				// The stalled queue: grows by far more than one gap's
				// arrivals at every sample.
				return int64(sample) * 5000
			}
			return int64(sample % 2)
		})
	}}
	err := kubectlTrafficQualificationVerifier{
		runner: runner, prober: &r6DBHealthyProber{}, pollInterval: time.Millisecond,
	}.Verify(context.Background(), def032Prepared(exp))
	if err == nil || !strings.Contains(err.Error(), "queue queue-010 RabbitMQ backlog sustained divergence") {
		t.Fatalf("stalled consumer accepted or misattributed: %v", err)
	}
}

// The spacing rule guarantees that a fully stopped consumer fails for every
// modelled queue, whatever the extra delay of individual gaps, the phase of
// its bursts or the sample count; and that a queue that keeps up (backlog
// bounded by one burst plus its in-flight records) still passes.
func TestDEF032RabbitMQSpacingDetectsStoppedConsumer(t *testing.T) {
	t.Parallel()

	rng := rand.New(rand.NewSource(482302501))
	for round := 0; round < 20000; round++ {
		n := 3 + rng.Intn(6)
		model := queueNoiseModel{
			ArrivalPerSecond:    math.Pow(10, -1.5+rng.Float64()*4), // 0.03 .. 300 records/s
			BurstRecords:        int64(1 + rng.Intn(8)),
			ConsumerConcurrency: int64(1 + rng.Intn(10)),
		}
		spacing := rabbitMQTrafficSampleSpacing([]asyncExpectation{{Noise: model}}, n, 2*time.Second)
		if def032WantSpacing(model, n) > maxRabbitMQTrafficSampleSpacing.Seconds() {
			// Capped: the guarantee is not claimed for this queue (see
			// TestDEF032RabbitMQSampleSpacing).
			continue
		}

		base := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
		requestEvery := float64(model.BurstRecords) / model.ArrivalPerSecond
		phase := rng.Float64() * requestEvery
		start := float64(rng.Intn(50))
		stalled := make([]divergenceSample, n)
		bounded := make([]divergenceSample, n)
		at := 0.0
		for i := 0; i < n; i++ {
			if i > 0 {
				at += spacing.Seconds() + rng.Float64()*3*spacing.Seconds()*float64(rng.Intn(2))
			}
			// Whole bursts that arrived since the window opened.
			bursts := math.Floor((at + phase) / requestEvery)
			ts := base.Add(time.Duration(at * float64(time.Second)))
			stalled[i] = divergenceSample{At: ts, Backlog: int64(start) + int64(bursts)*model.BurstRecords}
			bounded[i] = divergenceSample{At: ts, Backlog: rng.Int63n(model.BurstRecords + model.ConsumerConcurrency + 1)}
		}
		if err := evaluateSustainedDivergence("RabbitMQ", "q", model, stalled); err == nil {
			t.Fatalf("round %d: stopped consumer passed: model %+v n=%d spacing=%s samples=%v", round, model, n, spacing, stalled)
		}
		if err := evaluateSustainedDivergence("RabbitMQ", "q", model, bounded); err != nil {
			t.Fatalf("round %d: healthy queue refused: %v", round, err)
		}
	}
}

func def032WantSpacing(m queueNoiseModel, n int) float64 {
	stall := float64(3*m.BurstRecords+m.ConsumerConcurrency+2) / (m.ArrivalPerSecond * float64(n-2))
	if d := rabbitMQTrafficOverloadFraction*float64(n-1) - 1; d > 0 {
		return math.Max(stall, float64(2+m.BurstRecords+m.ConsumerConcurrency)/(m.ArrivalPerSecond*d))
	}

	return stall
}

func TestDEF032RabbitMQSampleSpacing(t *testing.T) {
	t.Parallel()

	poll := 2 * time.Second
	if got := rabbitMQTrafficSampleSpacing(def032Expectations(16), 6, poll); got != poll {
		t.Fatalf("unknown-rate queues: spacing %s want the poll interval", got)
	}
	fast := queueNoiseModel{ArrivalPerSecond: 3.1, BurstRecords: 4, ConsumerConcurrency: 1}  // stall 1.21 s, overload 7/(3.1*2/3) = 3.39 s
	slow := queueNoiseModel{ArrivalPerSecond: 0.25, BurstRecords: 1, ConsumerConcurrency: 2} // stall 7 s, overload 5/(0.25*2/3) = 30 s
	near := func(got time.Duration, want float64) bool {
		return math.Abs(got.Seconds()-want) < 0.003
	}
	if got := rabbitMQTrafficSampleSpacing([]asyncExpectation{{Noise: fast}, {Noise: slow}}, 6, poll); !near(got, 30) {
		t.Fatalf("spacing %s want 30s (the slowest queue's overload rule)", got)
	}
	if got := rabbitMQTrafficSampleSpacing([]asyncExpectation{{Noise: fast}}, 6, poll); !near(got, def032WantSpacing(fast, 6)) || got < poll {
		t.Fatalf("fast queue: spacing %s want %.3fs", got, def032WantSpacing(fast, 6))
	}
	// n=4: f*(n-1) = 1, so only the stall rule applies.
	if got := rabbitMQTrafficSampleSpacing([]asyncExpectation{{Noise: slow}}, 4, poll); !near(got, 14) {
		t.Fatalf("n=4: spacing %s want 14s (stall rule only: 7/(0.25*2))", got)
	}
	tiny := []asyncExpectation{{Noise: queueNoiseModel{ArrivalPerSecond: 0.001, BurstRecords: 1, ConsumerConcurrency: 1}}}
	if got := rabbitMQTrafficSampleSpacing(tiny, 6, poll); got != maxRabbitMQTrafficSampleSpacing {
		t.Fatalf("very slow queue: spacing %s want the %s cap", got, maxRabbitMQTrafficSampleSpacing)
	}
	if got := rabbitMQTrafficSampleSpacing(tiny, 6, 90*time.Second); got != 90*time.Second {
		t.Fatalf("poll interval above the cap: spacing %s want 90s", got)
	}
	if got := rabbitMQTrafficSampleSpacing(tiny, 2, poll); got != poll {
		t.Fatalf("n<3: spacing %s want the poll interval", got)
	}
}

// At the production sample count, a consumer that sustains an excess of at
// least rabbitMQTrafficOverloadFraction of its arrival rate fails, at the
// nominal equal spacing, for every modelled queue below the cap; and a
// queue that keeps up still passes.
func TestDEF032RabbitMQSpacingDetectsSustainedOverload(t *testing.T) {
	t.Parallel()

	const n = defaultTrafficQualificationSampleCount
	rng := rand.New(rand.NewSource(1025543874))
	for round := 0; round < 20000; round++ {
		model := queueNoiseModel{
			ArrivalPerSecond:    math.Pow(10, -1.5+rng.Float64()*4),
			BurstRecords:        int64(1 + rng.Intn(8)),
			ConsumerConcurrency: int64(1 + rng.Intn(10)),
		}
		if def032WantSpacing(model, n) > maxRabbitMQTrafficSampleSpacing.Seconds() {
			continue
		}
		spacing := rabbitMQTrafficSampleSpacing([]asyncExpectation{{Noise: model}}, n, defaultTrafficQualificationPollInterval)
		f := rabbitMQTrafficOverloadFraction + rng.Float64()*(1-rabbitMQTrafficOverloadFraction)
		excess := f * model.ArrivalPerSecond
		base := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
		start := float64(rng.Intn(50)) + rng.Float64()
		samples := make([]divergenceSample, n)
		for i := 0; i < n; i++ {
			at := float64(i) * spacing.Seconds()
			samples[i] = divergenceSample{
				At:      base.Add(time.Duration(at * float64(time.Second))),
				Backlog: int64(math.Floor(start + excess*at)),
			}
		}
		if err := evaluateSustainedDivergence("RabbitMQ", "q", model, samples); err == nil {
			t.Fatalf("round %d: sustained overload f=%.3f passed: model %+v spacing=%s samples=%v", round, f, model, spacing, samples)
		}
	}
}

// Each wait tops the sample up to the spacing and never drops below the
// poll interval.
func TestDEF032RabbitMQWaitsHonourSpacing(t *testing.T) {
	t.Parallel()

	exp := def032Expectations(3)
	for i := range exp {
		exp[i].Noise = queueNoiseModel{ArrivalPerSecond: 0.25, BurstRecords: 1, ConsumerConcurrency: 2} // 30 s
	}
	waits := &def032Waits{}
	err := kubectlTrafficQualificationVerifier{
		runner: def032HealthyBroker(exp, func(int) int64 { return 0 }), prober: &r6DBHealthyProber{}, rabbitMQWait: waits.wait,
	}.Verify(context.Background(), def032Prepared(exp))
	if err != nil {
		t.Fatal(err)
	}
	if len(waits.waits) != 5 {
		t.Fatalf("waits %v", waits.waits)
	}
	for _, w := range waits.waits {
		if w < 29*time.Second || w > 30*time.Second+2*time.Millisecond {
			t.Fatalf("wait %s want ~30s less the sample's own cost", w)
		}
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	err = kubectlTrafficQualificationVerifier{
		runner: def032HealthyBroker(exp, func(int) int64 { return 0 }), prober: &r6DBHealthyProber{}, sampleCount: 3,
	}.Verify(canceled, def032Prepared(exp))
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("canceled context: %v", err)
	}
}

// def032WorldPlan builds the deploy plan a campaign episode deploys for a
// sealed world (the TARGETS.json world block of the live04 package).
func def032WorldPlan(t *testing.T, regime string, seed int64) (worldgen.Bundle, deployPlan) {
	t.Helper()

	return def032WorldPlanFor(t, regime, seed, "aeb3767a36688a79bb954c846569feca94719fe9")
}

func def032WorldPlanFor(t *testing.T, regime string, seed int64, generatorSHA string) (worldgen.Bundle, deployPlan) {
	t.Helper()
	spec := EpisodeSpec{
		Seed: seed, Regime: regime, GeneratorSHA: generatorSHA,
		WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: "HEALTHY_NORMAL",
		EpisodeID: "d8lv3-def032offline", ProfileName: "kind-local",
		ArenaImageRepository: "registry.example.invalid/retired-project/arena-dependencies/arena-runtime",
		ArenaImageDigest:     "sha256:c93b741557bcacc9e73c92b1210cf49745e1f971b930e6c87b161c9f3b7dae8e",
		ClusterCPUMilli:      12000, ClusterMemoryMiB: 48128, ClusterPods: 165, TraceSink: true, LoadProfileTraffic: true,
	}
	request, err := parseDeployRequest(spec.Args())
	if err != nil {
		t.Fatalf("parse deploy request: %v", err)
	}
	bundle, err := worldgen.Generate(request.GenerationInput)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	profile, err := effectiveDeploymentProfileForWorld(bundle.World, request.Profile)
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	materialized, err := materialize.Materialize(bundle, request.EpisodeID, profile)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	plan, err := buildEpisodeDeployPlanForTraffic(bundle, materialized, episodeTraffic{
		SteadyRPS: request.EpisodeSteadyRPS, LoadProfile: request.EpisodeLoadProfileTraffic,
	})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}

	return bundle, plan
}

// The repaired schedule of the sealed RabbitMQ worlds, from their real
// deploy plans (bundle-pinned to the sealed candidate generator): the
// number of broker pods (reads per sample), the spacing and the resulting
// qualification window. It replaces a serial window that grew with the
// queue count.
func TestDEF032RabbitMQScheduleOfSealedWorlds(t *testing.T) {
	cases := []struct {
		regime string
		seed   int64
		bundle string
		queues int
		capped bool
	}{
		{"small_sparse", 91000001, "2006c08bc9f1207e2f2f8a2eb970ebc0b5805c0fa30762bbc530612f49f3df1c", 4, false},
		{"small_dense", 91000035, "b8772b4bef55e8cce50d3b48f6aa3cda1a10c2cf46e8779fedc175f019fdac5b", 16, false},
		// queue-034 arrives at 0.051 records/s: its overload rule asks for
		// more than the cap, so it is qualified at the cap (its stall rule,
		// 29.4 s, is still met).
		{"small_dense", 670547661, "edba04f36d65ebabae1a6d47ae538127cacdafd642ead62f8caa1341085552e5", 24, true},
	}
	for _, c := range cases {
		bundle, plan := def032WorldPlan(t, c.regime, c.seed)
		if bundle.WorldBundleSHA256 != c.bundle {
			t.Fatalf("%s/%d: bundle %s want %s", c.regime, c.seed, bundle.WorldBundleSHA256, c.bundle)
		}
		// The complete world is the baseline world plus the traffic
		// generator, nothing else: every other workload is proven ready
		// before traffic is applied.
		withTraffic := append(append([]string(nil), plan.BaselineWorld.ExpectedWorkloads...), "arena-traffic")
		sort.Strings(withTraffic)
		complete := append([]string(nil), plan.CompleteWorld.ExpectedWorkloads...)
		sort.Strings(complete)
		if strings.Join(complete, ",") != strings.Join(withTraffic, ",") {
			t.Fatalf("%s/%d: complete world %v is not baseline %v + arena-traffic", c.regime, c.seed,
				plan.CompleteWorld.ExpectedWorkloads, plan.BaselineWorld.ExpectedWorkloads)
		}
		provider, err := uniformAsyncExpectationProvider(plan.asyncExpectations)
		if err != nil || provider != "rabbitmq" {
			t.Fatalf("%s/%d: provider %q err %v", c.regime, c.seed, provider, err)
		}
		if c.queues >= 0 && len(plan.asyncExpectations) != c.queues {
			t.Fatalf("%s/%d: %d queues want %d", c.regime, c.seed, len(plan.asyncExpectations), c.queues)
		}
		pods := map[string]struct{}{}
		rows := []string{}
		for _, e := range plan.asyncExpectations {
			pods[e.BackingResource] = struct{}{}
			if e.Noise.ArrivalPerSecond <= 0 {
				t.Fatalf("%s/%d: %s has no modelled arrival rate", c.regime, c.seed, e.Queue)
			}
			own := rabbitMQTrafficSampleSpacing([]asyncExpectation{e}, defaultTrafficQualificationSampleCount, 0)
			stall := float64(3*e.Noise.BurstRecords+e.Noise.ConsumerConcurrency+2) /
				(e.Noise.ArrivalPerSecond * float64(defaultTrafficQualificationSampleCount-2))
			if stall >= maxRabbitMQTrafficSampleSpacing.Seconds() {
				t.Fatalf("%s/%d: %s stall rule %.1fs is beyond the cap", c.regime, c.seed, e.Queue, stall)
			}
			rows = append(rows, fmt.Sprintf("%s lambda=%.3f/s b=%d c=%d stall=%.3fs s_q=%s", e.Queue, e.Noise.ArrivalPerSecond,
				e.Noise.BurstRecords, e.Noise.ConsumerConcurrency, stall, own.Round(time.Millisecond)))
		}
		sort.Strings(rows)
		spacing := rabbitMQTrafficSampleSpacing(plan.asyncExpectations, defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval)
		if (spacing >= maxRabbitMQTrafficSampleSpacing) != c.capped {
			t.Fatalf("%s/%d: spacing %s, capped=%v", c.regime, c.seed, spacing, c.capped)
		}
		if len(pods) != 1 {
			t.Fatalf("%s/%d: %d RabbitMQ pods, want 1", c.regime, c.seed, len(pods))
		}
		t.Logf("DEF032_SCHEDULE %s/%d queues=%d pods=%d spacing=%s window>=%s reads/sample=%d serial_reads=%d\n  %s",
			c.regime, c.seed, len(plan.asyncExpectations), len(pods), spacing,
			time.Duration(defaultTrafficQualificationSampleCount-1)*spacing, 3*len(pods),
			3*len(plan.asyncExpectations), strings.Join(rows, "\n  "))
	}
}

// def032DeployFacts are the deploy-path facts span_budget_v3 needs in a world
// record: provider, queue count, broker pods (Kafka brokers / RabbitMQ
// pods, i.e. reads per sample) and the repaired RabbitMQ sample spacing.
func def032DeployFacts(t *testing.T, regime string, seed int64, generatorSHA string) map[string]any {
	t.Helper()
	bundle, plan := def032WorldPlanFor(t, regime, seed, generatorSHA)
	provider, err := uniformAsyncExpectationProvider(plan.asyncExpectations)
	if err != nil {
		t.Fatalf("%s/%d: %v", regime, seed, err)
	}
	pods := map[string]struct{}{}
	for _, e := range plan.asyncExpectations {
		pods[e.BackingResource] = struct{}{}
	}
	facts := map[string]any{
		"schema": "day8-eng.def032.deploy-facts.v1", "world": fmt.Sprintf("%s/%d", regime, seed),
		"generator_sha": generatorSHA, "bundle": bundle.WorldBundleSHA256,
		"async_provider": provider, "async_queues": len(plan.asyncExpectations), "async_brokers": len(pods),
		"traffic_sample_count": defaultTrafficQualificationSampleCount,
	}
	if provider == "" {
		facts["async_provider"] = nil
	}
	if provider == "rabbitmq" {
		spacing := rabbitMQTrafficSampleSpacing(plan.asyncExpectations, defaultTrafficQualificationSampleCount,
			defaultTrafficQualificationPollInterval)
		facts["rabbitmq_spacing_s"] = math.Round(spacing.Seconds()*1000) / 1000
	}

	return facts
}

// TestDEF032WorldDeployFacts pins the deploy facts of the generator-aeb3767a
// evidence worlds (span_budget_v3 AEB3767A_DEPLOY_FACTS) and, with
// DEF032_WORLDS=regime/seed[,regime/seed...] and optionally
// DEF032_GENERATOR_SHA=<40-hex>, prints them for any world (offline).
func TestDEF032WorldDeployFacts(t *testing.T) {
	pinned := []struct {
		regime string
		seed   int64
		facts  string
	}{
		{"small_sparse", 91000001, `{"async_brokers":1,"async_provider":"rabbitmq","async_queues":4,"rabbitmq_spacing_s":22.347}`},
		{"small_dense", 91000035, `{"async_brokers":1,"async_provider":"rabbitmq","async_queues":16,"rabbitmq_spacing_s":13.016}`},
		{"small_dense", 670547661, `{"async_brokers":1,"async_provider":"rabbitmq","async_queues":24,"rabbitmq_spacing_s":60}`},
		{"small_dense", 482302501, `{"async_brokers":1,"async_provider":"kafka","async_queues":18}`},
		{"medium_mixed", 1025543874, `{"async_brokers":1,"async_provider":"kafka","async_queues":19}`},
	}
	for _, p := range pinned {
		facts := def032DeployFacts(t, p.regime, p.seed, "aeb3767a36688a79bb954c846569feca94719fe9")
		var want map[string]any
		if err := json.Unmarshal([]byte(p.facts), &want); err != nil {
			t.Fatal(err)
		}
		for k, v := range want {
			got := fmt.Sprint(facts[k])
			if got != fmt.Sprint(v) {
				t.Errorf("%s/%d %s=%s want %v", p.regime, p.seed, k, got, v)
			}
		}
		raw, _ := json.Marshal(facts)
		t.Logf("DEF032_DEPLOY_FACTS %s", raw)
	}
	worlds := os.Getenv("DEF032_WORLDS")
	if worlds == "" {
		return
	}
	sha := os.Getenv("DEF032_GENERATOR_SHA")
	if sha == "" {
		sha = "aeb3767a36688a79bb954c846569feca94719fe9"
	}
	if validateBuildProvenanceRevision(sha) != nil {
		t.Fatalf("DEF032_GENERATOR_SHA %q is not a 40-hex revision", sha)
	}
	for _, w := range strings.Split(worlds, ",") {
		regime, seedText, ok := strings.Cut(strings.TrimSpace(w), "/")
		seed, err := strconv.ParseInt(seedText, 10, 64)
		if !ok || err != nil {
			t.Fatalf("DEF032_WORLDS entry %q is not regime/seed", w)
		}
		raw, _ := json.Marshal(def032DeployFacts(t, regime, seed, sha))
		t.Logf("DEF032_DEPLOY_FACTS %s", raw)
	}
}
