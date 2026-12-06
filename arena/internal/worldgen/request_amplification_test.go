package worldgen

import (
	"errors"
	"math"
	"sort"
	"testing"

	"github.com/psekashyap/odys/arena/internal/config"
)

// ---------------------------------------------------------------------------
// T1: hand-built request-amplification DAGs.
//
// The model reads generated arena-node configs, so these fixtures are
// ordinary config.Config values with the same shape buildServiceConfig
// emits: one /work endpoint, fixed distributions, sync calls, async
// publishes, round-robin routing, cache-aside, queue consumers.
// ---------------------------------------------------------------------------

type d6Call struct {
	target string
	async  bool
}

func d6Sync(target string) d6Call   { return d6Call{target: target} }
func d6Async(queue string) d6Call   { return d6Call{target: queue, async: true} }
func d6Fixed(v float64) config.Dist { return config.Dist{Kind: "fixed", Value: v} }

func d6Service(name string, cpu float64, calls ...d6Call) config.Config {
	cfg := config.Config{
		Service:    config.ServiceConfig{Name: name},
		Server:     config.ServerConfig{Port: 8080, MaxConcurrent: 32},
		Behaviour:  config.BehaviourConfig{ShedLoadAbove: 0.85},
		Datastores: map[string]config.DatastoreConfig{},
		Endpoints: []config.EndpointConfig{{
			Path:   serviceEndpointPath,
			Weight: 100,
			Work:   config.WorkConfig{CPUMs: d6Fixed(cpu), AllocKB: d6Fixed(1)},
		}},
	}
	for _, c := range calls {
		call := config.CallConfig{
			Target:    c.target,
			Path:      serviceEndpointPath,
			Kind:      "sync",
			TimeoutMs: 1000,
			Retries:   config.RetryConfig{Count: 1, BackoffMs: 10},
			Required:  true,
		}
		if c.async {
			call.Kind = "async_publish"
			call.Target = "queue:" + c.target
			call.Path = ""
			call.TimeoutMs = 0
			call.Retries = config.RetryConfig{}
		}
		cfg.Endpoints[0].Calls = append(cfg.Endpoints[0].Calls, call)
	}

	return cfg
}

func d6Consumes(cfg config.Config, queue string) config.Config {
	cfg.Consumers = append(cfg.Consumers, config.ConsumerConfig{
		Queue:        queue,
		Concurrency:  1,
		ContinuePath: serviceEndpointPath,
		Work:         cfg.Endpoints[0].Work,
		OnError:      config.OnErrConfig{Retry: 1, DLQ: true},
	})

	return cfg
}

func d6Near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v want %v", what, got, want)
	}
}

var d6NoOverhead = RuntimeOverhead{}

func TestD6RCAmplificationChain(t *testing.T) {
	report, err := EvaluateRequestAmplification([]config.Config{
		d6Service("a", 2, d6Sync("b")),
		d6Service("b", 3, d6Sync("c")),
		d6Service("c", 5),
	}, []string{"a"}, RuntimeOverhead{HTTPHopMs: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"a", "b", "c"} {
		d6Near(t, "m_http("+s+")", report.HTTPMultiplicity[s], 1)
	}
	// a = 2 + (2 + b) ; b = 3 + (2 + c) ; c = 5
	d6Near(t, "L(c)", report.HTTPLatencyMs["c"], 5)
	d6Near(t, "L(b)", report.HTTPLatencyMs["b"], 3+2+5)
	d6Near(t, "L(a)", report.HTTPLatencyMs["a"], 2+2+10)
}

func TestD6RCAmplificationDiamond(t *testing.T) {
	report, err := EvaluateRequestAmplification([]config.Config{
		d6Service("a", 1, d6Sync("b"), d6Sync("c")),
		d6Service("b", 1, d6Sync("d")),
		d6Service("c", 1, d6Sync("d")),
		d6Service("d", 4),
	}, []string{"a"}, d6NoOverhead)
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m_http(d)", report.HTTPMultiplicity["d"], 2)
	// Sequential: a runs b then c, each of which runs d.
	d6Near(t, "L(a)", report.HTTPLatencyMs["a"], 1+(1+4)+(1+4))
}

// The generator's chain-plus-skip shape: every path of the DAG executes.
func TestD6RCAmplificationChainPlusSkip(t *testing.T) {
	report, err := EvaluateRequestAmplification([]config.Config{
		d6Service("a", 1, d6Sync("b"), d6Sync("c"), d6Sync("d")),
		d6Service("b", 1, d6Sync("c"), d6Sync("d")),
		d6Service("c", 1, d6Sync("d")),
		d6Service("d", 1),
	}, []string{"a"}, d6NoOverhead)
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m(b)", report.HTTPMultiplicity["b"], 1)
	d6Near(t, "m(c)", report.HTTPMultiplicity["c"], 2) // a-c, a-b-c
	d6Near(t, "m(d)", report.HTTPMultiplicity["d"], 4) // a-d, a-b-d, a-c-d, a-b-c-d
	// L(d)=1, L(c)=1+L(d)=2, L(b)=1+L(c)+L(d)=4, L(a)=1+L(b)+L(c)+L(d)=8.
	d6Near(t, "L(a)", report.HTTPLatencyMs["a"], 8)
}

func TestD6RCAmplificationRoutesAreOneOfN(t *testing.T) {
	front := d6Service("front", 1)
	front.Endpoints[0].Routing = config.RoutingConfig{Policy: "round_robin", Targets: []string{"x", "y"}}
	// r both routes (HTTP only) and consumes q; its continuation must not route.
	r := d6Consumes(d6Service("r", 1), "q")
	r.Endpoints[0].Routing = config.RoutingConfig{Policy: "round_robin", Targets: []string{"z1", "z2"}}

	report, err := EvaluateRequestAmplification([]config.Config{
		front,
		d6Service("x", 1, d6Sync("z"), d6Async("q")),
		d6Service("y", 1, d6Sync("z")),
		d6Service("z", 1),
		r,
		d6Service("z1", 1),
		d6Service("z2", 1),
	}, []string{"front"}, d6NoOverhead)
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m(x)", report.HTTPMultiplicity["x"], 0.5)
	d6Near(t, "m(y)", report.HTTPMultiplicity["y"], 0.5)
	d6Near(t, "m(z)", report.HTTPMultiplicity["z"], 1)
	d6Near(t, "m_q(q)", report.QueueMultiplicity["q"], 0.5)
	d6Near(t, "m_http(r)", report.HTTPMultiplicity["r"], 0)
	d6Near(t, "m_exec(r)", report.ExecutionMultiplicity["r"], 0.5)
	d6Near(t, "m(z1) (continuation never routes)", report.HTTPMultiplicity["z1"], 0)
	// Expected latency averages the route targets; worst takes the maximum.
	d6Near(t, "L(front)", report.HTTPLatencyMs["front"], 1+0.5*(1+1)+0.5*(1+1))
}

func TestD6RCAmplificationCacheAsideOrigin(t *testing.T) {
	c := d6Service("c", 1, d6Sync("origin"), d6Sync("p"))
	c.Datastores["ds-001"] = config.DatastoreConfig{Kind: "redis"}
	c.Endpoints[0].Datastore = []config.DatastoreOp{{
		Ref: "ds-001", Op: "get", Rows: d6Fixed(1), CostMs: d6Fixed(1), HitRatio: 0.9, MissPenaltyMs: 2,
	}}
	c.Endpoints[0].Cache = &config.CacheConfig{Datastore: "ds-001", Origin: "origin"}

	report, err := EvaluateRequestAmplification([]config.Config{
		c,
		d6Service("origin", 10),
		d6Service("p", 1),
	}, []string{"c"}, d6NoOverhead)
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m(origin)", report.HTTPMultiplicity["origin"], 0.1)
	d6Near(t, "m(p)", report.HTTPMultiplicity["p"], 1)
	// Expected: work 1 + get 1 + 0.1*miss 2 + 0.1*origin 10 + p 1.
	d6Near(t, "L(c)", report.HTTPLatencyMs["c"], 1+1+0.2+1+1)
	// Worst: every lookup misses and the origin always runs.
	d6Near(t, "Lworst(c)", report.HTTPWorstLatencyMs["c"], 1+1+2+10+1)
}

func TestD6RCAmplificationContinuation(t *testing.T) {
	report, err := EvaluateRequestAmplification([]config.Config{
		d6Service("e", 1, d6Async("q1"), d6Sync("w")),
		d6Consumes(d6Service("w", 3, d6Sync("v"), d6Async("q2")), "q1"),
		d6Service("v", 2),
		d6Consumes(d6Service("u", 1), "q2"),
	}, []string{"e"}, RuntimeOverhead{HTTPHopMs: 2, PublishMs: 5, ConsumeRecordMs: 7})
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m_q(q1)", report.QueueMultiplicity["q1"], 1)
	d6Near(t, "m_http(w)", report.HTTPMultiplicity["w"], 1)
	d6Near(t, "m_exec(w)", report.ExecutionMultiplicity["w"], 2) // HTTP + q1 continuation
	d6Near(t, "m(v)", report.HTTPMultiplicity["v"], 2)
	d6Near(t, "m_q(q2)", report.QueueMultiplicity["q2"], 2) // fan-in of both executions
	// Continuation: record overhead + consumer work + (hop + v) + publish.
	d6Near(t, "s(q1)", report.QueueServiceMs["q1"], 7+3+(2+2)+5)
	d6Near(t, "s(q2)", report.QueueServiceMs["q2"], 7+1)
	if report.QueueConsumer["q2"] != "u" {
		t.Fatalf("consumer(q2)=%q", report.QueueConsumer["q2"])
	}
}

func TestD6RCAmplificationRefusesCycles(t *testing.T) {
	_, err := EvaluateRequestAmplification([]config.Config{
		d6Service("a", 1, d6Sync("b")),
		d6Service("b", 1, d6Async("q")),
		d6Consumes(d6Service("c", 1, d6Sync("a")), "q"),
	}, []string{"a"}, d6NoOverhead)
	if err == nil {
		t.Fatalf("a request cycle through a queue continuation was accepted")
	}
}

// ---------------------------------------------------------------------------
// T2: golden 950180.
// ---------------------------------------------------------------------------

func TestD6RC01Golden950180Multiplicity(t *testing.T) {
	world := d6EpisodeWorld(loadD6RootCauseWorld(t, "world-950180-v2.json"), 10)

	amp, err := EvaluateWorldRequestAmplification(world)
	if err != nil {
		t.Fatal(err)
	}
	d6Near(t, "m(queue-004)", amp.QueueMultiplicity["queue-004"], 7)
	d6Near(t, "m(queue-009)", amp.QueueMultiplicity["queue-009"], 49.5)

	report, err := EvaluateAsyncExecutionCapacity(world)
	if err != nil {
		t.Fatal(err)
	}
	if report.SafePeakRPS >= 7 {
		t.Fatalf("corrected model admits %d RPS", report.SafePeakRPS)
	}
	// queue-009 (49.5 records/request) cannot sustain even 1 RPS: the world
	// is below the executable minimum and must fail closed / be pruned.
	if report.RawSafePeakRPS >= 1 {
		t.Fatalf("raw safe peak %d; queue-009 alone needs %.1f records/s at 1 RPS",
			report.RawSafePeakRPS, amp.QueueMultiplicity["queue-009"])
	}
	for _, q := range report.Queues {
		if q.Queue == "queue-004" && q.ArrivalMultiplicity != 7 {
			t.Fatalf("report queue-004 multiplicity %v", q.ArrivalMultiplicity)
		}
	}
	if report.ArrivalMultiplicity <= 1 || report.PredictedUtilization <= 0 {
		t.Fatalf("report does not expose limiting multiplicity/utilization: %+v", report)
	}
}

// ---------------------------------------------------------------------------
// T3: golden 335556 against the live measurement (diagnostic run 04).
//
// Measured per-queue consume rates (records/s, median of 30 s Prometheus
// rates at 10 s steps over the post-activation window) and median consumer
// service times (ms). The entry rate is 1.04 req/s: every 0.5-multiplicity
// queue (one of the two front-door routes) measured 0.52 records/s.
//
// Tolerance 7%: the worst live/predicted ratio observed was 0.94 (queue-023,
// 1.52 vs 1.612), explained by a 30 s rate window over sparse arrivals.
// ---------------------------------------------------------------------------

var d6Run04Measured = map[string][2]float64{
	// queue: {records/s, median service ms}
	"queue-001": {0.52, 5.7}, "queue-002": {0.52, 205.4}, "queue-003": {0.52, 303.3},
	"queue-004": {0.52, 13.0}, "queue-005": {0.52, 251.8}, "queue-006": {2.04, 72.4},
	"queue-007": {2.08, 76.0}, "queue-008": {8.84, 4.4}, "queue-009": {9.88, 9.9},
	"queue-010": {21.32, 5.3}, "queue-011": {0.52, 1.5}, "queue-012": {0.52, 240.1},
	"queue-013": {0.52, 6.1}, "queue-014": {0.52, 16.9}, "queue-015": {0.52, 7.1},
	"queue-016": {0.52, 715.4}, "queue-017": {0.52, 111.6}, "queue-018": {0.52, 61.6},
	"queue-019": {0.52, 51.9}, "queue-020": {0.52, 6.0}, "queue-021": {2.6, 2.5},
	"queue-022": {3.08, 38.6}, "queue-023": {1.52, 42.4}, "queue-024": {1.56, 14.4},
	"queue-025": {5.2, 14.6}, "queue-026": {6.72, 88.8}, "queue-027": {18.76, 28.8},
}

const (
	d6Run04EntryRPS         = 1.04
	d6Run04ArrivalTolerance = 0.07
)

func TestD6RC01Golden335556MatchesLiveArrivals(t *testing.T) {
	world := d6EpisodeWorld(loadD6RootCauseWorld(t, "world-335556-v2.json"), 10)

	amp, err := EvaluateWorldRequestAmplification(world)
	if err != nil {
		t.Fatal(err)
	}
	if len(amp.QueueMultiplicity) != len(d6Run04Measured) {
		t.Fatalf("model has %d queues, measurement %d", len(amp.QueueMultiplicity), len(d6Run04Measured))
	}
	queues := make([]string, 0, len(d6Run04Measured))
	for q := range d6Run04Measured {
		queues = append(queues, q)
	}
	sort.Strings(queues)
	for _, q := range queues {
		measured := d6Run04Measured[q][0]
		predicted := amp.QueueMultiplicity[q] * d6Run04EntryRPS
		if math.Abs(predicted-measured) > d6Run04ArrivalTolerance*measured {
			t.Errorf("%s: predicted %.3f records/s (m=%.3f), measured %.3f", q, predicted, amp.QueueMultiplicity[q], measured)
		}
	}
}

// T3 (service time): with the documented legacy-Redis runtime overhead the
// per-record budget is a conservative upper bound of every measured median.
func TestD6RC03Golden335556BudgetsBoundLiveServiceTime(t *testing.T) {
	world := d6EpisodeWorld(loadD6RootCauseWorld(t, "world-335556-v2.json"), 10)

	amp, err := EvaluateWorldRequestAmplification(world)
	if err != nil {
		t.Fatal(err)
	}
	for q, m := range d6Run04Measured {
		if got := amp.QueueServiceMs[q]; got < m[1] {
			t.Errorf("%s: budget %.1f ms is below measured median %.1f ms", q, got, m[1])
		}
	}
}

// ---------------------------------------------------------------------------
// T9: overhead terms are monotonic.
// ---------------------------------------------------------------------------

func TestD6RC03OverheadIsMonotonic(t *testing.T) {
	for _, name := range []string{"world-950180-v2.json", "world-335556-v2.json"} {
		world := d6EpisodeWorld(loadD6RootCauseWorld(t, name), 10)
		provider := asyncProviderOf(world)
		base := RuntimeOverheadForProvider(provider)
		double := RuntimeOverhead{
			HTTPHopMs:        2 * base.HTTPHopMs,
			PublishMs:        2 * base.PublishMs,
			ConsumeRecordMs:  2 * base.ConsumeRecordMs,
			DatastoreExtraMs: map[string]float64{},
		}
		for k, v := range base.DatastoreExtraMs {
			double.DatastoreExtraMs[k] = 2 * v
		}

		var prev *ExecutionCapacityReport
		for _, overhead := range []RuntimeOverhead{{}, base, double} {
			report, err := EvaluateWorldExecutionCapacityWithOverhead(world, overhead)
			if err != nil {
				t.Fatal(err)
			}
			if prev != nil {
				if report.SyncRawSafePeakRPS > prev.SyncRawSafePeakRPS+1e-9 ||
					report.Async.RawSafePeakRPS > prev.Async.RawSafePeakRPS ||
					report.RawSafePeakRPS > prev.RawSafePeakRPS {
					t.Fatalf("%s: adding overhead increased capacity: %+v -> %+v", name, prev, report)
				}
				for q, s := range report.Amplification.QueueServiceMs {
					if s < prev.Amplification.QueueServiceMs[q] {
						t.Fatalf("%s: overhead reduced service time of %s", name, q)
					}
					if report.Amplification.QueueMultiplicity[q] != prev.Amplification.QueueMultiplicity[q] {
						t.Fatalf("%s: overhead changed arrival multiplicity of %s", name, q)
					}
				}
				for s, l := range report.Amplification.HTTPWorstLatencyMs {
					if l < prev.Amplification.HTTPWorstLatencyMs[s] {
						t.Fatalf("%s: overhead reduced worst latency of %s", name, s)
					}
				}
			}
			r := report
			prev = &r
		}
	}
}

// ---------------------------------------------------------------------------
// T5: deterministic pruning and fail-closed infeasibility.
// ---------------------------------------------------------------------------

func d6BackendService(name string, cpu int, maxConcurrent int) ServiceSpec {
	return ServiceSpec{
		Name:            name,
		Role:            "mid",
		Component:       "component-01",
		Domain:          "domain-01",
		Work:            WorkloadProfile{CPUMilliseconds: cpu, AllocKiB: 1},
		MaxConcurrent:   maxConcurrent,
		ShedLoadAbove:   0.85,
		GracefulDegrade: true,
		Datastores:      []string{},
		Slots: ServiceSlotMap{
			Calls: []SlotBinding{}, Routes: []RouteSlotBinding{},
			Queues: []SlotBinding{}, Datastores: []SlotBinding{},
		},
	}
}

func d6SyncEdge(from, to string) EdgeSpec {
	return EdgeSpec{From: from, To: to, Kind: "sync", TimeoutMs: 1000, RetryCount: 1, BackoffMs: 10, Required: true, PayloadBytes: 128}
}

func d6FeasibilityInput() GenerationInput {
	return GenerationInput{Seed: 1, Regime: "small_sparse", GeneratorSHA: "abc123", WorldSchemaVersion: "v1", GenerationConfigVersion: GenerationConfigVersion, LoadProfile: testLoadProfile}
}

func TestD6RC02PruningRemovesSkipEdgeAndKeepsChain(t *testing.T) {
	build := func() ([]ServiceSpec, []EdgeSpec) {
		services := []ServiceSpec{
			d6BackendService("svc-001", 1, 32),
			d6BackendService("svc-002", 1, 32),
			d6BackendService("svc-003", 260, 32),
			d6BackendService("svc-004", 1, 32),
		}
		services[0].Role = "entry"
		edges := []EdgeSpec{
			d6SyncEdge("svc-001", "svc-002"), // chain
			d6SyncEdge("svc-001", "svc-003"), // skip
			d6SyncEdge("svc-002", "svc-003"), // chain
		}
		return services, edges
	}
	chain := map[[2]string]bool{{"svc-001", "svc-002"}: true, {"svc-002", "svc-003"}: true}

	var first []EdgeSpec
	for run := 0; run < 2; run++ {
		services, edges := build()
		kept, queues, err := enforceExecutionFeasibility(
			d6FeasibilityInput(), services, edges, nil, nil,
			[]string{"svc-001"}, chain, 0.5, "", false,
		)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if len(queues) != 0 {
			t.Fatalf("queues appeared: %v", queues)
		}
		got := map[[2]string]bool{}
		for _, e := range kept {
			got[[2]string{e.From, e.To}] = true
		}
		if got[[2]string{"svc-001", "svc-003"}] {
			t.Fatalf("infeasible skip edge svc-001->svc-003 was kept: %v", kept)
		}
		if !got[[2]string{"svc-001", "svc-002"}] || !got[[2]string{"svc-002", "svc-003"}] {
			t.Fatalf("a mandatory chain edge was removed: %v", kept)
		}
		if run == 0 {
			first = kept
		} else if len(first) != len(kept) {
			t.Fatalf("pruning is not deterministic: %v vs %v", first, kept)
		} else {
			for i := range kept {
				if kept[i] != first[i] {
					t.Fatalf("pruning is not deterministic: %v vs %v", first, kept)
				}
			}
		}
	}
}

func TestD6RC02MandatoryChainInfeasibilityFailsClosed(t *testing.T) {
	services := []ServiceSpec{
		d6BackendService("svc-001", 1, 32),
		d6BackendService("svc-002", 700, 32),
	}
	services[0].Role = "entry"
	edges := []EdgeSpec{d6SyncEdge("svc-001", "svc-002")}
	chain := map[[2]string]bool{{"svc-001", "svc-002"}: true}

	_, _, err := enforceExecutionFeasibility(
		d6FeasibilityInput(), services, edges, nil, nil,
		[]string{"svc-001"}, chain, 0.5, "", false,
	)
	if !errors.Is(err, ErrWorldInfeasible) {
		t.Fatalf("mandatory-chain timeout violation returned %v, want ErrWorldInfeasible", err)
	}
}

func TestD6RC02GenerationIsDeterministic(t *testing.T) {
	for _, regime := range []string{"medium_mixed", "large_sparse"} {
		for seed := int64(1); seed <= 4; seed++ {
			input := GenerationInput{Seed: seed, Regime: regime, GeneratorSHA: "abc123", WorldSchemaVersion: "v1", GenerationConfigVersion: GenerationConfigVersion, LoadProfile: testLoadProfile}
			a, errA := Generate(input)
			b, errB := Generate(input)
			if (errA == nil) != (errB == nil) {
				t.Fatalf("%s/%d: generation outcome differs: %v vs %v", regime, seed, errA, errB)
			}
			if errA != nil {
				if errA.Error() != errB.Error() {
					t.Fatalf("%s/%d: failure differs: %v vs %v", regime, seed, errA, errB)
				}
				continue
			}
			if a.WorldBundleSHA256 != b.WorldBundleSHA256 {
				t.Fatalf("%s/%d: pruned world differs between runs", regime, seed)
			}
		}
	}
}
