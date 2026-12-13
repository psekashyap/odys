package factory

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/resourceusage"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// resourceTestNode is the one node every fixture pod runs on.
const resourceTestNode = "kind-worker"

// resourceWorkloadReading is what one workload's container reads at the
// i-th kubelet reading.
type resourceWorkloadReading struct {
	cpuSeconds func(i int) float64
	workingSet func(i int) float64
}

// steadyReading is a container using cores CPU and holding bytes of
// working set.
func steadyReading(cores, bytes float64) resourceWorkloadReading {
	return resourceWorkloadReading{
		cpuSeconds: func(i int) float64 { return 50 + cores*15*float64(i) },
		workingSet: func(int) float64 { return bytes },
	}
}

// resourceFixture builds sampler evidence for the episode's namespace: one
// pod per world workload on one node, readings every 15 s from before the
// window to after it, polled every 5 s; the traffic generator and OTel
// collector also report (infrastructure), and so does a pod of another
// namespace. Every container requests 100m CPU and 128Mi memory and
// declares no limit.
func resourceFixture(t *testing.T, episodeID string, world worldgen.WorldSpec, start, end time.Time, override map[string]resourceWorkloadReading) *resourceusage.Evidence {
	t.Helper()
	ns, err := materialize.EpisodeNamespace(episodeID)
	if err != nil {
		t.Fatal(err)
	}
	type podDef struct {
		workload, container string
		reading             resourceWorkloadReading
	}
	var pods []podDef
	for _, w := range expectedResourceWorkloads(world) {
		r, ok := override[w.name]
		if !ok {
			r = steadyReading(0.02, 40<<20)
		}
		pods = append(pods, podDef{w.name, "arena-node", r})
	}
	pods = append(pods, podDef{"arena-traffic", "arena-traffic", steadyReading(0.05, 20<<20)},
		podDef{"otel-collector", "otel-collector", steadyReading(0.01, 60<<20)})

	podName := func(w string) string { return w + "-5d8f7c9b4-x2k9q" }
	req, mem := int64(100), int64(128<<20)
	ev := &resourceusage.Evidence{
		Namespace: ns, PollInterval: 5 * time.Second, Started: start.Add(-30 * time.Second), Finished: end.Add(30 * time.Second),
		Nodes: []string{resourceTestNode}, Rounds: []resourceusage.Round{}, Pods: []resourceusage.Pod{},
	}
	for _, p := range pods {
		r, m := req, mem
		ev.Pods = append(ev.Pods, resourceusage.Pod{Name: podName(p.workload), Workload: p.workload, Node: resourceTestNode,
			Containers: []resourceusage.Container{{Name: p.container, CPURequestMilli: &r, MemoryRequestBytes: &m}}})
	}

	first := start.Add(-20 * time.Second)
	readingAt := func(i int) time.Time { return first.Add(time.Duration(i) * 15 * time.Second).Add(3 * time.Second) }
	last := 0
	for at := start.Add(-30 * time.Second); !at.After(end.Add(30 * time.Second)); at = at.Add(5 * time.Second) {
		fetch := resourceusage.NodeFetch{Node: resourceTestNode, Samples: []resourceusage.Sample{}}
		for ; !readingAt(last).After(at); last++ {
		}
		// The kubelet serves its latest reading of every container.
		if i := last - 1; i >= 0 {
			for _, p := range pods {
				fetch.Samples = append(fetch.Samples,
					resourceusage.Sample{Namespace: ns, Pod: podName(p.workload), Container: p.container, Metric: resourceusage.CPUMetric, Value: p.reading.cpuSeconds(i), At: readingAt(i)},
					resourceusage.Sample{Namespace: ns, Pod: podName(p.workload), Container: p.container, Metric: resourceusage.MemoryMetric, Value: p.reading.workingSet(i), At: readingAt(i)})
			}
			fetch.Samples = append(fetch.Samples, resourceusage.Sample{Namespace: "arena-ep-other", Pod: "svc-000-5d8f7c9b4-zzzzz",
				Container: "arena-node", Metric: resourceusage.CPUMetric, Value: 9, At: readingAt(i)})
		}
		ev.Rounds = append(ev.Rounds, resourceusage.Round{At: at, Fetches: []resourceusage.NodeFetch{fetch}})
	}

	return ev
}

// withoutWorkload drops every reading of a workload's pod.
func withoutWorkload(ev *resourceusage.Evidence, workload string) *resourceusage.Evidence {
	out := *ev
	out.Rounds = nil
	for _, r := range ev.Rounds {
		nr := resourceusage.Round{At: r.At}
		for _, f := range r.Fetches {
			nf := resourceusage.NodeFetch{Node: f.Node, Error: f.Error, Samples: []resourceusage.Sample{}}
			for _, s := range f.Samples {
				if resourceusage.WorkloadOfPodName(s.Pod) != workload || s.Namespace != ev.Namespace {
					nf.Samples = append(nf.Samples, s)
				}
			}
			nr.Fetches = append(nr.Fetches, nf)
		}
		out.Rounds = append(out.Rounds, nr)
	}

	return &out
}

// failingFetches makes the first n in-order rounds' reads fail.
func failingFetches(ev *resourceusage.Evidence, n int) *resourceusage.Evidence {
	out := *ev
	out.Rounds = nil
	for i, r := range ev.Rounds {
		nr := resourceusage.Round{At: r.At}
		for _, f := range r.Fetches {
			if i < n {
				f = resourceusage.NodeFetch{Node: f.Node, Error: "read: exit status 1: Error from server (ServiceUnavailable)", Samples: []resourceusage.Sample{}}
			}
			nr.Fetches = append(nr.Fetches, f)
		}
		out.Rounds = append(out.Rounds, nr)
	}

	return &out
}

func workloadUsage(t *testing.T, r *ResourceUsageRecord, workload string) WorkloadResourceUsage {
	t.Helper()
	if r == nil {
		t.Fatal("no resource usage record")
	}
	for _, w := range r.Workloads {
		if w.Workload == workload {
			return w
		}
	}
	t.Fatalf("no workload %s", workload)

	return WorkloadResourceUsage{}
}

// resourceSignalsAndRecord derives the resource signals and record of a
// fixture, for DQ inputs built outside the live producer.
func resourceSignalsAndRecord(t *testing.T, episodeID string, world worldgen.WorldSpec, start, end time.Time) ([]SignalExpectation, map[string]SignalCollection, ResourceUsageRecord) {
	t.Helper()
	d, err := deriveResources(episodeID, world, resourceFixture(t, episodeID, world, start, end, nil), start, end)
	if err != nil {
		t.Fatal(err)
	}

	return d.expectations, d.collections, d.record
}
