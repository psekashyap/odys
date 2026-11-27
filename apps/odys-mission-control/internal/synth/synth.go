// Package synth generates LABELED SYNTHETIC ODYS bundles for interaction,
// performance and leakage tests. Nothing it produces is scientific evidence:
// every bundle is kind SYNTHETIC_TEST, every episode origin is
// SYNTHETIC_FIXTURE, and the servers refuse it without --allow-synthetic.
//
// Output is fully deterministic for a given Options value (no map iteration,
// a seeded PCG source, fixed float formatting via encoding/json).
package synth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
)

// Options selects a synthetic bundle.
type Options struct {
	Seed uint64
	// Services is the number of backend services (svc-000 is added).
	Services int
	// TracesPerStep is how many sampled traces start in each capture step.
	TracesPerStep int
	// Canary plants unique evaluator-only tokens (see CanaryTokens).
	Canary bool
	Name   string
	// TimeQuantum (seconds, tests only) floors every log time and span start
	// to a multiple of it, so many records share one millisecond, including
	// across chunk boundaries (time-cursor tests).
	TimeQuantum float64
}

// Default is the interaction fixture: a small_sparse-shaped world.
var Default = Options{Seed: 0x0D75, Services: 20, TracesPerStep: 2, Name: "synthetic-v1"}

// LargeOptions is the performance fixture: a 200-service graph, above the
// largest Day 9 world (26 services). Labeled synthetic; never scientific.
var LargeOptions = Options{Seed: 0x1A26, Services: 199, TracesPerStep: 1, Name: "large-v1"}

// CanaryOptions is the leakage-test fixture.
var CanaryOptions = Options{Seed: 0xCA7A, Services: 20, TracesPerStep: 2, Canary: true, Name: "canary-v1"}

// Canary tokens: values that exist only in the evaluator partition of the
// canary bundle. Any of them in a Brain response, asset or DOM is a leak.
const (
	CanaryCaseID      = "canary-case-91d2"
	CanaryActuator    = "CANARY-ACT-7F3A"
	CanaryParamValue  = 7777.123
	CanaryWindowStart = "2001-02-03T04:05:06Z"
	CanaryWorldID     = "canary-world-5e1b"
)

// CanaryInstanceTokens are values that exist only in the canary bundle's
// evaluator partition: they may appear in no Brain response, DOM, storage
// entry or static asset.
func CanaryInstanceTokens() []string {
	return []string{CanaryCaseID, CanaryActuator, "7777.123", "2001-02-03T04:05:06", "981173106000", "981173106000000000",
		CanaryWorldID, "P000001", "P000002"}
}

// CanaryVocabularyTokens are evaluator vocabulary words. UI code may name
// them (the evaluator view ships in the same bundle), but no Brain response,
// DOM text or storage entry may contain them.
func CanaryVocabularyTokens() []string {
	return []string{"CONTROLLED_FAULT", "EXPERIMENT_RESTORATION", "FAULT_INJECTION_START", "HARNESS_RECOVERY_COMPLETE", "truth_seal", "fault_family"}
}

// CanaryTokens is every token: what Brain data must never contain.
func CanaryTokens() []string { return append(CanaryInstanceTokens(), CanaryVocabularyTokens()...) }

const (
	windowS = 720.0
	stepS   = 15.0
)

var latencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5}

type svc struct {
	name    string
	role    string
	layer   int
	calls   []int // indexes of callees (sync)
	weight  float64
	baseMS  float64
	ds      []dsUse
	produce int // queue index or -1
	consume int // queue index or -1
}

type dsUse struct {
	ds int
	op string
}

type world struct {
	services   []svc
	datastores []evalplane.WResource
	queues     []evalplane.WQueue
	target     int
}

func buildWorld(o Options, r *rand.Rand) world {
	n := o.Services + 1
	w := world{}
	w.datastores = []evalplane.WResource{{Name: "pg-main", Kind: "postgres"}, {Name: "cache-0", Kind: "redis"}, {Name: "blob-0", Kind: "minio"}}
	nEntry := max(2, n/7)
	nWorker := 2
	nMid := max(3, (n-1-nEntry-nWorker)/2)
	nLeaf := n - 1 - nEntry - nWorker - nMid
	idx := 0
	add := func(role string, layer int) int {
		w.services = append(w.services, svc{name: fmt.Sprintf("svc-%03d", idx), role: role, layer: layer, produce: -1, consume: -1,
			baseMS: 1.2 + r.Float64()*5})
		idx++

		return idx - 1
	}
	fd := add("front_door", 0)
	var entries, mids, leaves, workers []int
	for i := 0; i < nEntry; i++ {
		entries = append(entries, add("entry", 1))
	}
	for i := 0; i < nMid; i++ {
		mids = append(mids, add("mid", 2))
	}
	for i := 0; i < nLeaf; i++ {
		leaves = append(leaves, add("leaf", 3))
	}
	for i := 0; i < nWorker; i++ {
		workers = append(workers, add("worker", 4))
	}
	w.services[fd].calls = append([]int{}, entries...)
	for k, e := range entries {
		w.services[e].weight = 1 + float64(k%3)*0.6
		// each entry calls two or three mids, overlapping so mids share callers
		for j := 0; j < 2+k%2; j++ {
			w.services[e].calls = appendUnique(w.services[e].calls, mids[(k*2+j)%len(mids)])
		}
	}
	// every mid-tier service has at least one entry caller
	for k, m := range mids {
		called := false
		for _, e := range entries {
			for _, c := range w.services[e].calls {
				called = called || c == m
			}
		}
		if !called {
			e := entries[k%len(entries)]
			w.services[e].calls = appendUnique(w.services[e].calls, m)
		}
	}
	for k, m := range mids {
		w.services[m].calls = appendUnique(w.services[m].calls, leaves[k%len(leaves)])
		if k%2 == 0 {
			w.services[m].calls = appendUnique(w.services[m].calls, leaves[(k+3)%len(leaves)])
		}
		if k%3 == 1 {
			w.services[m].ds = append(w.services[m].ds, dsUse{ds: 1, op: "get"})
		}
	}
	// every leaf has at least one caller
	for k, l := range leaves {
		called := false
		for _, m := range mids {
			for _, c := range w.services[m].calls {
				called = called || c == l
			}
		}
		if !called {
			m := mids[(k*5+2)%len(mids)]
			w.services[m].calls = appendUnique(w.services[m].calls, l)
		}
	}
	for k, l := range leaves {
		switch k % 3 {
		case 0:
			w.services[l].ds = append(w.services[l].ds, dsUse{ds: 0, op: "query"})
		case 1:
			w.services[l].ds = append(w.services[l].ds, dsUse{ds: 1, op: "get"})
		default:
			w.services[l].ds = append(w.services[l].ds, dsUse{ds: 2, op: "get"})
		}
	}
	for q, wk := range workers {
		prod := mids[(q*3+1)%len(mids)]
		w.queues = append(w.queues, evalplane.WQueue{Name: fmt.Sprintf("q-%d", q), Producer: w.services[prod].name, Consumer: w.services[wk].name})
		w.services[prod].produce = q
		w.services[wk].consume = q
		w.services[wk].ds = append(w.services[wk].ds, dsUse{ds: 0, op: "insert"})
	}
	// target: the mid with the most callers (deterministic tie-break)
	best, bestN := mids[0], -1
	for _, m := range mids {
		c := 0
		for _, s := range w.services {
			for _, x := range s.calls {
				if x == m {
					c++
				}
			}
		}
		if c > bestN {
			best, bestN = m, c
		}
	}
	w.target = best

	return w
}

func appendUnique(s []int, v int) []int {
	for _, x := range s {
		if x == v {
			return s
		}
	}

	return append(s, v)
}

// fault describes the synthetic controlled fault on the target.
type fault struct {
	on            bool
	startS, endS  float64
	restoredS     float64
	addMS, errAdd float64
}

// intensity is the fault's effect strength at t (0..1), with a short
// exponential tail after removal until restoration completes.
func (f fault) intensity(t float64) float64 {
	if !f.on || t < f.startS {
		return 0
	}
	if t <= f.endS {
		return 1
	}
	if t >= f.restoredS {
		return 0
	}

	return math.Exp(-(t - f.endS) / 12)
}

type load struct {
	rps    []float64 // per service, per bin
	errR   []float64
	median []float64 // ms
}

// simulate computes per-bin request rate, error ratio and median latency of
// every service by walking the sync call graph from the front door.
func simulate(w world, f fault, r *rand.Rand, nb int) [][]load {
	out := make([][]load, nb)
	order := make([]int, len(w.services))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return w.services[order[a]].layer > w.services[order[b]].layer })
	for b := 0; b < nb; b++ {
		t := float64(b) * stepS
		in := make([]float64, len(w.services))
		in[0] = 36 * (1 + 0.06*math.Sin(t/97) + 0.03*(r.Float64()-0.5))
		// propagate rate top-down by layer
		for layer := 0; layer <= 4; layer++ {
			for i, s := range w.services {
				if s.layer != layer {
					continue
				}
				if s.role == "front_door" {
					tw := 0.0
					for _, c := range s.calls {
						tw += w.services[c].weight
					}
					for _, c := range s.calls {
						in[c] += in[i] * w.services[c].weight / tw
					}
					continue
				}
				for _, c := range s.calls {
					in[c] += in[i]
				}
				if s.produce >= 0 {
					for j, x := range w.services {
						if x.consume == s.produce {
							in[j] += in[i] * 0.5
						}
					}
				}
			}
		}
		// latency and errors bottom-up
		med := make([]float64, len(w.services))
		er := make([]float64, len(w.services))
		k := f.intensity(t)
		for _, i := range order {
			s := w.services[i]
			m := s.baseMS * (1 + 0.04*(r.Float64()-0.5))
			e := 0.0006
			for _, d := range s.ds {
				m += []float64{2.2, 0.6, 4.5}[d.ds]
			}
			if i == w.target {
				m += f.addMS * k
				e += f.errAdd * k
			}
			for _, c := range s.calls {
				m += med[c]
				// a required downstream error surfaces upstream ~70% of the time
				e += 0.7 * er[c]
			}
			if e > 0.95 {
				e = 0.95
			}
			med[i], er[i] = m, e
		}
		l := make([]load, len(w.services))
		for i := range w.services {
			l[i] = load{rps: []float64{in[i]}, errR: []float64{er[i]}, median: []float64{med[i]}}
		}
		out[b] = l
	}

	return out
}

func lognormCDF(x, median, sigma float64) float64 {
	if x <= 0 {
		return 0
	}

	return 0.5 * math.Erfc(-(math.Log(x)-math.Log(median))/(sigma*math.Sqrt2))
}

func round(v float64, places int) float64 {
	p := math.Pow(10, float64(places))

	return math.Round(v*p) / p
}

// Episode bundles the Brain and evaluator records of one synthetic episode.
type Episode struct {
	Brain brainplane.Episode
	Eval  evalplane.Episode
}

func episodeID(name, slot string) string {
	s := sha256.Sum256([]byte("odys-synthetic/" + name + "/" + slot))

	return "ep-" + hex.EncodeToString(s[:])[:20]
}

func hexID(r *rand.Rand, nbytes int) string {
	b := make([]byte, nbytes)
	for i := range b {
		b[i] = byte(r.UintN(256))
	}
	s := hex.EncodeToString(b)
	if s == "00000000000000000000000000000000"[:len(s)] {
		return hexID(r, nbytes)
	}

	return s
}

// Generate builds the two episodes (E1 healthy, E2 controlled fault) of one
// synthetic case.
func Generate(o Options) ([]Episode, evalplane.Manifest) {
	eps, man, _, _ := generate(o)
	if q := o.TimeQuantum; q > 0 {
		floor := func(t float64) float64 { return math.Floor(t/q) * q }
		for i := range eps {
			for j := range eps[i].Brain.Logs {
				eps[i].Brain.Logs[j].TS = floor(eps[i].Brain.Logs[j].TS)
			}
			for j := range eps[i].Brain.Spans {
				eps[i].Brain.Spans[j].StartS = floor(eps[i].Brain.Spans[j].StartS)
			}
		}
	}

	return eps, man
}

// generate is Generate, also returning the world and each episode's
// simulated load (for the streaming stress generator).
func generate(o Options) ([]Episode, evalplane.Manifest, world, [][][]load) {
	var sims [][][]load
	r := rand.New(rand.NewPCG(o.Seed, o.Seed^0x9E3779B97F4A7C15))
	w := buildWorld(o, r)
	caseID := "synthetic-case-01"
	actuator := "SYN-LATENCY-ERROR"
	worldID := "synthetic-world-" + strconv.FormatUint(o.Seed, 16)
	if o.Canary {
		caseID, actuator, worldID = CanaryCaseID, CanaryActuator, CanaryWorldID
	}
	man := evalplane.Manifest{Schema: evalplane.EvalManifestSchema, Synthetic: true}
	c := evalplane.Case{CaseID: caseID, FamilyCode: "SYN", ActuatorID: actuator, Release: "SYNTHETIC"}
	var eps []Episode
	for _, arm := range []string{evalplane.ArmHealthy, evalplane.ArmControlledFault} {
		slot := "P000001"
		f := fault{}
		if arm == evalplane.ArmControlledFault {
			slot = "P000002"
			f = fault{on: true, startS: 240, endS: 420, restoredS: 465, addMS: 380, errAdd: 0.32}
		}
		id := episodeID(o.Name, slot)
		er := rand.New(rand.NewPCG(o.Seed+uint64(len(eps))+1, 0xA5A5))
		be, sim := brainEpisode(id, w, f, er, o)
		sims = append(sims, sim)
		eps = append(eps, Episode{Brain: be, Eval: evalEpisode(id, caseID, slot, arm, actuator, worldID, w, f, o)})
		c.Episodes = append(c.Episodes, evalplane.CaseEpisode{EpisodeID: id, Slot: slot, Arm: arm})
	}
	man.Cases = []evalplane.Case{c}

	return eps, man, w, sims
}

func evalEpisode(id, caseID, slot, arm, actuator, worldID string, w world, f fault, o Options) evalplane.Episode {
	start := "2000-01-01T00:00:00Z"
	if o.Canary {
		start = CanaryWindowStart
	}
	tr := evalplane.Truth{RestorationRole: "EXPERIMENT_RESTORATION", BrainRemediationUnderTest: "NO",
		Lifecycle: []evalplane.Stage{{Stage: "BASELINE_START", TS: 0}, {Stage: "BASELINE_CAPTURED", TS: 120}}}
	if f.on {
		addMS := f.addMS
		if o.Canary {
			addMS = CanaryParamValue
		}
		tr.Experiment = &evalplane.Experiment{ActuatorID: actuator, FamilyCode: "SYN", TargetService: w.services[w.target].name,
			Params: []evalplane.Param{{Name: "added_latency_ms", Value: addMS}, {Name: "error_ratio", Value: f.errAdd}}, OffsetS: f.startS, TTLS: f.endS - f.startS}
		tr.Lifecycle = append(tr.Lifecycle,
			evalplane.Stage{Stage: "FAULT_INJECTION_START", TS: f.startS},
			evalplane.Stage{Stage: "FAULT_INJECTION_CONFIRMED", TS: f.startS + 1.5},
			evalplane.Stage{Stage: "FAULT_OBSERVATION_START", TS: f.startS + 2},
			evalplane.Stage{Stage: "FAULT_OBSERVATION_WINDOW_COMPLETE", TS: f.endS},
			evalplane.Stage{Stage: "EVALUATOR_TRUTH_RECORDED", TS: f.endS + 0.5},
			evalplane.Stage{Stage: "HARNESS_RECOVERY_START", TS: f.endS + 1},
			evalplane.Stage{Stage: "HARNESS_RECOVERY_COMPLETE", TS: f.restoredS})
	}
	wd := evalplane.World{WorldID: worldID, Regime: "small_sparse (synthetic shape)", Services: []evalplane.WService{},
		Datastores: w.datastores, Queues: w.queues, Bindings: []evalplane.Binding{}, SlotMap: []evalplane.SlotRef{}}
	actor := func(n string) evalplane.Ref { return evalplane.Ref{Kind: "actor", Name: n} }
	for _, s := range w.services {
		wd.Services = append(wd.Services, evalplane.WService{Name: s.name, Role: s.role, Layer: s.layer})
		for ci, c := range s.calls {
			kind := "calls"
			if s.role == "front_door" {
				kind = "routes_to"
			}
			wd.Bindings = append(wd.Bindings, evalplane.Binding{Kind: kind, Source: actor(s.name), Target: actor(w.services[c].name)})
			wd.SlotMap = append(wd.SlotMap, evalplane.SlotRef{Service: s.name, Slot: fmt.Sprintf("c%d", ci), Target: actor(w.services[c].name)})
		}
		for di, d := range s.ds {
			kind := "reads"
			if d.op == "insert" {
				kind = "writes"
			}
			res := evalplane.Ref{Kind: "resource", Name: w.datastores[d.ds].Name}
			wd.Bindings = append(wd.Bindings, evalplane.Binding{Kind: kind, Source: actor(s.name), Target: res})
			wd.SlotMap = append(wd.SlotMap, evalplane.SlotRef{Service: s.name, Slot: fmt.Sprintf("d%d", di), Target: res})
		}
		if s.produce >= 0 {
			q := evalplane.Ref{Kind: "logical_resource", Name: w.queues[s.produce].Name}
			wd.Bindings = append(wd.Bindings, evalplane.Binding{Kind: "produces", Source: actor(s.name), Target: q})
			wd.SlotMap = append(wd.SlotMap, evalplane.SlotRef{Service: s.name, Slot: "q0", Target: q})
		}
		if s.consume >= 0 {
			q := evalplane.Ref{Kind: "logical_resource", Name: w.queues[s.consume].Name}
			wd.Bindings = append(wd.Bindings, evalplane.Binding{Kind: "consumes", Source: actor(s.name), Target: q})
			wd.SlotMap = append(wd.SlotMap, evalplane.SlotRef{Service: s.name, Slot: "q0", Target: q})
		}
	}

	return evalplane.Episode{Schema: evalplane.EvalEpisodeSchema, EpisodeID: id, CaseID: caseID, Slot: slot, Arm: arm,
		OriginKind: "SYNTHETIC_FIXTURE", WindowStart: start, Truth: tr, World: wd}
}

func brainEpisode(id string, w world, f fault, r *rand.Rand, o Options) (brainplane.Episode, [][]load) {
	nb := int(windowS/stepS) + 1
	sim := simulate(w, f, r, nb)
	cover := &brainplane.Range{FromS: 0, ToS: windowS}
	full := brainplane.PlaneCompleteness{Status: brainplane.PlaneComplete, Covered: cover}
	ep := brainplane.Episode{Schema: brainplane.EpisodeSchema, EpisodeID: id,
		Window:       brainplane.Window{DurationS: windowS, StepS: stepS},
		Completeness: brainplane.Completeness{Logs: full, Metrics: full, Traces: full, Kubernetes: full},
		Metrics:      []brainplane.MetricSeries{}, Logs: []brainplane.LogRecord{}, Spans: []brainplane.Span{},
		Kubernetes: brainplane.KubernetesView{Pods: []brainplane.PodStatus{}, Deployments: []brainplane.DeploymentStatus{}, Events: []brainplane.KubernetesEvent{}}}

	ts := func(b int) float64 { return float64(b) * stepS }
	for i, s := range w.services {
		endpoint := "/api/" + s.role
		if s.role == "front_door" {
			endpoint = "/"
		}
		ok := brainplane.MetricSeries{Name: "http_requests_total", Service: s.name, Endpoint: endpoint, Status: "200"}
		fail := brainplane.MetricSeries{Name: "http_requests_total", Service: s.name, Endpoint: endpoint, Status: "503"}
		cnt := brainplane.MetricSeries{Name: "http_request_duration_seconds_count", Service: s.name, Endpoint: endpoint}
		sum := brainplane.MetricSeries{Name: "http_request_duration_seconds_sum", Service: s.name, Endpoint: endpoint}
		buckets := make([]brainplane.MetricSeries, len(latencyBuckets)+1)
		for k, le := range latencyBuckets {
			buckets[k] = brainplane.MetricSeries{Name: "http_request_duration_seconds_bucket", Service: s.name, Endpoint: endpoint, LE: strconv.FormatFloat(le, 'f', -1, 64)}
		}
		buckets[len(latencyBuckets)] = brainplane.MetricSeries{Name: "http_request_duration_seconds_bucket", Service: s.name, Endpoint: endpoint, LE: "+Inf"}
		inflight := brainplane.MetricSeries{Name: "inflight_requests", Service: s.name}
		base := 1000 + float64(i)*137
		cOK, cFail, cSum := base, base*0.0006, base*0.02
		cB := make([]float64, len(buckets))
		for k := range cB {
			cB[k] = base * lognormCDF(func() float64 {
				if k < len(latencyBuckets) {
					return latencyBuckets[k]
				}
				return math.Inf(1)
			}(), 0.02, 0.5)
		}
		calls := make([]brainplane.MetricSeries, 0, 2*len(s.calls))
		callCnt := make([]float64, 2*len(s.calls))
		for ci := range s.calls {
			slot := fmt.Sprintf("c%d", ci)
			calls = append(calls, brainplane.MetricSeries{Name: "downstream_calls_total", Service: s.name, CallSlot: slot, Outcome: "ok"},
				brainplane.MetricSeries{Name: "downstream_calls_total", Service: s.name, CallSlot: slot, Outcome: "error"})
		}
		var dsSeries []brainplane.MetricSeries
		var dsCnt []float64
		for di, d := range s.ds {
			dsSeries = append(dsSeries, brainplane.MetricSeries{Name: "datastore_ops_total", Service: s.name, DatastoreSlot: fmt.Sprintf("d%d", di),
				Kind: w.datastores[d.ds].Kind, Op: d.op, Outcome: "success"})
			dsCnt = append(dsCnt, base)
		}
		var qDepth *brainplane.MetricSeries
		if s.produce >= 0 || s.consume >= 0 {
			qDepth = &brainplane.MetricSeries{Name: "queue_depth", Service: s.name, QueueSlot: "q0"}
		}
		for b := 0; b < nb; b++ {
			l := sim[b][i]
			reqs := l.rps[0] * stepS
			if b > 0 {
				cOK += reqs * (1 - l.errR[0])
				cFail += reqs * l.errR[0]
				cSum += reqs * l.median[0] / 1000 * 1.13
				for k := range cB {
					le := math.Inf(1)
					if k < len(latencyBuckets) {
						le = latencyBuckets[k]
					}
					cB[k] += reqs * lognormCDF(le, l.median[0]/1000, 0.5)
				}
				for ci, c := range s.calls {
					cr := sim[b][c]
					callCnt[2*ci] += reqs * (1 - cr.errR[0])
					callCnt[2*ci+1] += reqs * cr.errR[0]
				}
				for di := range dsCnt {
					dsCnt[di] += reqs
				}
			}
			t := ts(b)
			ok.Samples = append(ok.Samples, brainplane.Sample{TS: t, V: math.Floor(cOK)})
			fail.Samples = append(fail.Samples, brainplane.Sample{TS: t, V: math.Floor(cFail)})
			cnt.Samples = append(cnt.Samples, brainplane.Sample{TS: t, V: math.Floor(cOK) + math.Floor(cFail)})
			sum.Samples = append(sum.Samples, brainplane.Sample{TS: t, V: round(cSum, 3)})
			for k := range buckets {
				buckets[k].Samples = append(buckets[k].Samples, brainplane.Sample{TS: t, V: math.Floor(cB[k])})
			}
			inflight.Samples = append(inflight.Samples, brainplane.Sample{TS: t, V: math.Round(l.rps[0] * l.median[0] / 1000)})
			for k := range calls {
				calls[k].Samples = append(calls[k].Samples, brainplane.Sample{TS: t, V: math.Floor(callCnt[k])})
			}
			for di := range dsSeries {
				dsSeries[di].Samples = append(dsSeries[di].Samples, brainplane.Sample{TS: t, V: math.Floor(dsCnt[di])})
			}
			if qDepth != nil {
				qDepth.Samples = append(qDepth.Samples, brainplane.Sample{TS: t, V: math.Round(3 + 2*math.Sin(t/40) + 2)})
			}
		}
		// keep the +Inf bucket equal to the count series, as Prometheus does
		for b := range buckets[len(latencyBuckets)].Samples {
			buckets[len(latencyBuckets)].Samples[b].V = cnt.Samples[b].V
			for k := len(latencyBuckets) - 1; k >= 0; k-- {
				if buckets[k].Samples[b].V > buckets[k+1].Samples[b].V {
					buckets[k].Samples[b].V = buckets[k+1].Samples[b].V
				}
			}
		}
		ep.Metrics = append(ep.Metrics, ok, fail, cnt, sum, inflight)
		ep.Metrics = append(ep.Metrics, buckets...)
		ep.Metrics = append(ep.Metrics, calls...)
		ep.Metrics = append(ep.Metrics, dsSeries...)
		if qDepth != nil {
			ep.Metrics = append(ep.Metrics, *qDepth)
		}

		ready := true
		for _, at := range []float64{0, 240, 480, 720} {
			ep.Kubernetes.Pods = append(ep.Kubernetes.Pods, brainplane.PodStatus{ObservedS: at, Workload: s.name, Pod: s.name + "-7c9d5b6f4-" + podSuffix(i),
				Phase: "Running", Ready: &ready, Containers: []brainplane.ContainerStatus{{Name: "arena-node", Ready: true, State: "running"}}})
			one := 1
			ep.Kubernetes.Deployments = append(ep.Kubernetes.Deployments, brainplane.DeploymentStatus{ObservedS: at, Workload: s.name, Revision: &one,
				DesiredReplicas: &one, ReadyReplicas: 1, AvailableReplicas: 1, UpdatedReplicas: 1, Available: "True", Progressing: "True",
				ProgressingReason: "NewReplicaSetAvailable"})
		}
	}

	genTraces(&ep, w, sim, r, o)
	sort.SliceStable(ep.Logs, func(a, b int) bool { return ep.Logs[a].TS < ep.Logs[b].TS })
	sort.SliceStable(ep.Spans, func(a, b int) bool { return ep.Spans[a].StartS < ep.Spans[b].StartS })

	return ep, sim
}

func podSuffix(i int) string {
	const alphabet = "bcdfghjklmnpqrstvwxz2456789"
	s := []byte{alphabet[i%27], alphabet[(i*7+3)%27], alphabet[(i*13+5)%27], alphabet[(i*17+11)%27], alphabet[(i*19+2)%27]}

	return string(s)
}

func genTraces(ep *brainplane.Episode, w world, sim [][]load, r *rand.Rand, o Options) {
	nb := len(sim)
	reqSeq := 0
	out := traceSink{span: func(s brainplane.Span) { ep.Spans = append(ep.Spans, s) },
		log: func(l brainplane.LogRecord) { ep.Logs = append(ep.Logs, l) }}
	for b := 0; b < nb-1; b++ {
		for k := 0; k < o.TracesPerStep; k++ {
			start := float64(b)*stepS + r.Float64()*(stepS-2)
			trace := hexID(r, 16)
			reqSeq++
			req := fmt.Sprintf("req-%x-%x", b+1, reqSeq)
			genTrace(w, sim, b, start, trace, req, r, out)
		}
	}
}

// traceSink receives the spans and log records of one generated trace.
type traceSink struct {
	span func(brainplane.Span)
	log  func(brainplane.LogRecord)
}

// genTrace generates one trace starting at start in capture step b: the
// front door, one entry service by weight, and the walk of its calls.
func genTrace(w world, sim [][]load, b int, start float64, trace, req string, r *rand.Rand, out traceSink) {
	// front door -> one entry by weight
	fd := w.services[0]
	tw := 0.0
	for _, c := range fd.calls {
		tw += w.services[c].weight
	}
	pick := r.Float64() * tw
	entry := fd.calls[0]
	for _, c := range fd.calls {
		if pick -= w.services[c].weight; pick <= 0 {
			entry = c
			break
		}
	}
	var walk func(svcIdx int, parent string, at float64, slot string, callerIdx int) (float64, bool)
	walk = func(i int, parent string, at float64, slot string, callerIdx int) (float64, bool) {
		s := w.services[i]
		l := sim[b][i]
		server := hexID(r, 8)
		cursor := at + 0.0005
		failed := false
		var children []int
		if i == 0 {
			children = []int{entry}
		} else {
			children = s.calls
		}
		for ci, c := range children {
			cslot := fmt.Sprintf("c%d", ci)
			if i == 0 {
				cslot = fmt.Sprintf("c%d", indexOf(fd.calls, entry))
			}
			client := hexID(r, 8)
			end, cerr := walk(c, client, cursor+0.0003, cslot, i)
			end += 0.0003
			status, outcome := "OK", "ok"
			if cerr {
				status, outcome = "ERROR", "error"
				if r.Float64() < 0.7 {
					failed = true
				}
			}
			out.span(brainplane.Span{TraceID: trace, SpanID: client, ParentSpanID: server, Service: s.name,
				Name: "http client", Kind: "CLIENT", StartS: round(cursor, 6), EndS: round(min(end, windowS), 6), Status: status, CallSlot: cslot})
			lat := round((end-cursor)*1000, 3)
			req := true
			att := 1
			out.log(brainplane.LogRecord{TS: round(min(end, windowS), 6), Event: "downstream_call", Service: s.name, Role: s.role,
				TraceID: trace, SpanID: client, Outcome: outcome, Required: &req, Attempt: &att, LatencyMS: &lat, CallSlot: cslot})
			cursor = end
		}
		if s.produce >= 0 && r.Float64() < 0.5 {
			prod := hexID(r, 8)
			q := w.queues[s.produce]
			pubEnd := cursor + 0.0008
			out.span(brainplane.Span{TraceID: trace, SpanID: prod, ParentSpanID: server, Service: s.name,
				Name: "queue publish", Kind: "PRODUCER", StartS: round(cursor, 6), EndS: round(min(pubEnd, windowS), 6), Status: "OK", QueueSlot: "q0"})
			out.log(brainplane.LogRecord{TS: round(min(pubEnd, windowS), 6), Event: "queue_publish", Service: s.name, Role: s.role,
				TraceID: trace, SpanID: prod, Outcome: "ok", QueueSlot: "q0"})
			for wi, wk := range w.services {
				if wk.name != q.Consumer {
					continue
				}
				cs := hexID(r, 8)
				cStart := pubEnd + 0.02 + 0.05*r.Float64()
				cDur := sim[b][wi].median[0] / 1000 * (0.8 + 0.4*r.Float64())
				att := 1
				out.span(brainplane.Span{TraceID: trace, SpanID: cs, ParentSpanID: prod, Service: wk.name,
					Name: "queue consume", Kind: "CONSUMER", StartS: round(min(cStart, windowS), 6), EndS: round(min(cStart+cDur, windowS), 6), Status: "OK",
					QueueSlot: "q0", ConsumerAttempt: &att})
				lat := round(cDur*1000, 3)
				out.log(brainplane.LogRecord{TS: round(min(cStart+cDur, windowS), 6), Event: "queue_consume", Service: wk.name, Role: wk.role,
					TraceID: trace, SpanID: cs, Outcome: "ok", QueueSlot: "q0", LatencyMS: &lat, Attempt: &att})
			}
			cursor = pubEnd
		}
		for di, d := range s.ds {
			dsp := hexID(r, 8)
			dur := []float64{0.0022, 0.0006, 0.0045}[d.ds] * (0.7 + 0.6*r.Float64())
			out.span(brainplane.Span{TraceID: trace, SpanID: dsp, ParentSpanID: server, Service: s.name,
				Name: "datastore " + d.op, Kind: "CLIENT", StartS: round(cursor, 6), EndS: round(min(cursor+dur, windowS), 6), Status: "OK",
				DBOperation: d.op, DatastoreSlot: fmt.Sprintf("d%d", di)})
			lat := round(dur*1000, 3)
			out.log(brainplane.LogRecord{TS: round(min(cursor+dur, windowS), 6), Event: "datastore_op", Service: s.name, Role: s.role,
				TraceID: trace, SpanID: dsp, Outcome: "success", LatencyMS: &lat, DatastoreSlot: fmt.Sprintf("d%d", di), Kind: w.datastores[d.ds].Kind, Op: d.op})
			cursor += dur
		}
		own := l.median[0] / 1000 * math.Exp(0.5*r.NormFloat64())
		for _, c := range children {
			own -= sim[b][c].median[0] / 1000
		}
		if own < 0.001 {
			own = 0.001 + 0.002*r.Float64()
		}
		end := cursor + own
		selfErr := r.Float64() < l.errR[0]*0.6 && i == w.target || r.Float64() < 0.0006
		if selfErr {
			failed = true
		}
		status, code, outcome := "OK", 200, "ok"
		if failed {
			status, code, outcome = "ERROR", 503, "error"
		}
		route := "/api/" + s.role
		if i == 0 {
			route = "/"
		}
		span := brainplane.Span{TraceID: trace, SpanID: server, ParentSpanID: parent, Service: s.name, Name: "http GET " + route, Kind: "SERVER",
			StartS: round(at, 6), EndS: round(min(end, windowS), 6), Status: status, HTTPMethod: "GET", HTTPRoute: route, HTTPStatusCode: &code}
		out.span(span)
		lat := round((end-at)*1000, 3)
		st := code
		out.log(brainplane.LogRecord{TS: round(min(end, windowS), 6), Event: "request_complete", Service: s.name, Role: s.role,
			RequestID: req, TraceID: trace, SpanID: server, Endpoint: route, Status: &st, Outcome: outcome, LatencyMS: &lat})

		return end, failed
	}

	walk(0, "", start, "", -1)
}

func indexOf(s []int, v int) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}

	return 0
}

// WriteBundle generates o and writes a sealed SYNTHETIC_TEST bundle to dir.
func WriteBundle(dir string, o Options) (string, error) {
	eps, man := Generate(o)
	bw, err := bundle.NewWriter(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Clean(dir)), 0o755); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(filepath.Clean(dir)), "."+filepath.Base(dir)+".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	ids := make([]string, 0, len(eps))
	for _, e := range eps {
		raw, err := marshal(e.Brain)
		if err != nil {
			return "", err
		}
		e.Brain.Origin = brainplane.Origin{Kind: "SYNTHETIC_FIXTURE", BrainViewSchema: brainplane.BrainViewSchema, BrainViewSHA256: bundle.SHA256Hex(raw)}
		if err := brainplane.Validate(e.Brain); err != nil {
			return "", fmt.Errorf("synth: generated episode fails the Brain allowlist: %w", err)
		}
		if err := addEpisode(bw, stage, e.Brain.EpisodeID, func(d string) ([]brainplane.WrittenFile, error) {
			return brainplane.WriteEpisode(d, e.Brain)
		}); err != nil {
			return "", err
		}
		if err := bw.AddJSON(bundle.PartitionEvaluator, "episodes/"+e.Eval.EpisodeID+".json", e.Eval); err != nil {
			return "", err
		}
		ids = append(ids, e.Brain.EpisodeID)
	}
	sort.Strings(ids)
	if err := bw.AddJSON(bundle.PartitionBrain, "BRAIN-MANIFEST.json", bundle.BrainManifest{Schema: bundle.BrainManifestSchema, Synthetic: true, Episodes: ids}); err != nil {
		return "", err
	}
	if err := bw.AddJSON(bundle.PartitionEvaluator, "EVAL-MANIFEST.json", man); err != nil {
		return "", err
	}

	return bw.Seal(bundle.KindSyntheticTest, "odys-synth "+o.Name)
}

// addEpisode writes one chunked episode into a fresh staging directory and
// stages its files under brain/episodes/<id>/.
func addEpisode(bw *bundle.Writer, stage, id string, write func(dir string) ([]brainplane.WrittenFile, error)) error {
	d, err := os.MkdirTemp(stage, "ep-")
	if err != nil {
		return err
	}
	files, err := write(d)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := bw.AddFile(bundle.PartitionBrain, "episodes/"+id+"/"+f.Name, f.Path, f.SHA256); err != nil {
			return err
		}
	}

	return nil
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}
